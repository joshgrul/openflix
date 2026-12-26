package app

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web
var assets embed.FS

type Options struct {
	Edition, Name, Version string
	Port                   int
	Extra                  func(configDir string) (http.Handler, error)
}

type config struct {
	Salt, Password            []byte
	Directory, Marker, Domain string
}

type server struct {
	options     Options
	data        string
	domain      string
	started     time.Time
	mu          sync.Mutex
	config      config
	sessions    map[string]time.Time
	failedUntil time.Time
	failures    int
	uploadMu    sync.Mutex
	uploads     map[string]*upload
	receiving   chan struct{}
	shutdown    func()
}

func Run(options Options) error {
	base, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	port := flag.Int("port", options.Port, "Loopback HTTP port")
	domain := flag.String("domain", "", "HTTPS domain handled by your local reverse proxy")
	data := flag.String("data-dir", filepath.Join(base, options.Name), "Local application settings directory")
	noOpen := flag.Bool("no-open", false, "Run without opening the system browser")
	version := flag.Bool("version", false, "Print the version and exit")
	flag.Parse()
	if *version {
		fmt.Printf("%s %s\n", options.Name, options.Version)
		return nil
	}
	if *port < 1 || *port > 65535 {
		return errors.New("port must be between 1 and 65535")
	}
	s, handler, err := newServer(options, *data, *domain)
	if err != nil {
		return err
	}
	if err := s.warmStorage(); err != nil {
		fmt.Fprintln(os.Stderr, "Storage:", err)
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(*port))
	listener, err := net.Listen("tcp4", addr)
	if err != nil {
		return err
	}
	httpServer := &http.Server{
		Handler: handler, ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	s.shutdown = stop
	go func() {
		<-ctx.Done()
		deadline, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(deadline); err != nil {
			_ = httpServer.Close()
		}
	}()
	go s.expireUploads(ctx)
	localURL := "http://" + addr + "/"
	fmt.Printf("%s %s\nOpen %s\n", options.Name, options.Version, localURL)
	if !*noOpen {
		openBrowser(localURL)
	}
	err = httpServer.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

var dnsName = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

func validDomain(domain string) bool {
	return domain == "" || (len(domain) <= 253 && dnsName.MatchString(domain) && net.ParseIP(domain) == nil)
}

func newServer(options Options, data, domain string) (*server, http.Handler, error) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	if !validDomain(domain) {
		return nil, nil, errors.New("use a bare DNS name for the HTTPS domain")
	}
	absolute, err := filepath.Abs(data)
	if err != nil {
		return nil, nil, err
	}
	if err := os.MkdirAll(absolute, 0700); err != nil {
		return nil, nil, err
	}
	absolute, err = filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, nil, err
	}
	s := &server{
		options: options, data: absolute, domain: domain, started: time.Now(),
		sessions: make(map[string]time.Time), uploads: make(map[string]*upload), receiving: make(chan struct{}, 4),
	}
	raw, err := os.ReadFile(filepath.Join(absolute, "settings.json"))
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &s.config); err != nil {
			return nil, nil, fmt.Errorf("read settings: %w", err)
		}
		if len(s.config.Password) != 32 || len(s.config.Salt) != 16 {
			return nil, nil, errors.New("settings file has an invalid administrator record")
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, nil, err
	}
	web, err := fs.Sub(assets, "web")
	if err != nil {
		return nil, nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/session", s.session)
	mux.HandleFunc("POST /api/setup", s.setup)
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)
	mux.HandleFunc("POST /api/password", s.auth(s.changePassword))
	mux.HandleFunc("POST /api/stop", s.auth(s.stop))
	mux.HandleFunc("GET /api/status", s.auth(s.status))
	mux.HandleFunc("POST /api/settings", s.auth(s.settings))
	mux.HandleFunc("GET /api/library", s.auth(s.library))
	mux.HandleFunc("GET /api/media/{id}", s.auth(s.media))
	mux.HandleFunc("GET /api/captions/{id}", s.auth(s.captions))
	mux.HandleFunc("GET /api/poster/{id}", s.auth(s.poster))
	mux.HandleFunc("POST /api/upload/start", s.auth(s.startUpload))
	mux.HandleFunc("PUT /api/upload/{id}", s.auth(s.writeUpload))
	mux.HandleFunc("POST /api/upload/{id}", s.auth(s.finishUpload))
	mux.HandleFunc("DELETE /api/upload/{id}", s.auth(s.cancelUpload))
	if options.Extra != nil {
		extra, err := options.Extra(s.data)
		if err != nil {
			return nil, nil, err
		}
		for _, endpoint := range []string{"/api/ai", "/api/agents", "/api/ai/chat", "/api/agents/"} {
			mux.HandleFunc(endpoint, s.auth(extra.ServeHTTP))
		}
	}
	for _, filename := range []string{"index.html", "style.css", "app.js", "logo.svg"} {
		pattern := "GET /" + filename
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			http.ServeFileFS(w, r, web, filename)
		})
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, web, "index.html")
	})
	return s, s.protect(mux), nil
}

func localHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func hostname(host string) string {
	if name, _, err := net.SplitHostPort(host); err == nil {
		return strings.ToLower(name)
	}
	return strings.ToLower(host)
}

func (s *server) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; img-src 'self' data:; style-src 'self'; media-src 'self'")
		host := hostname(r.Host)
		if !localHost(host) && host != s.domain {
			problem(w, http.StatusMisdirectedRequest, "This address has not been configured.")
			return
		}
		if !localHost(host) {
			remote, _, err := net.SplitHostPort(r.RemoteAddr)
			if err != nil || !net.ParseIP(remote).IsLoopback() || r.Header.Get("X-Forwarded-Proto") != "https" {
				problem(w, http.StatusForbidden, "Use the configured HTTPS reverse proxy.")
				return
			}
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			scheme := "http"
			if !localHost(host) {
				scheme = "https"
			}
			if r.Header.Get("Origin") != scheme+"://"+r.Host {
				problem(w, http.StatusForbidden, "Open the app directly before making changes.")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func respond(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func problem(w http.ResponseWriter, status int, message string) {
	respond(w, status, map[string]string{"error": message})
}

func readJSON(w http.ResponseWriter, r *http.Request, destination any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil || decoder.Decode(new(any)) != io.EOF {
		problem(w, http.StatusBadRequest, "Invalid request.")
		return false
	}
	return true
}

func (s *server) saveConfig(next config) error {
	f, err := os.CreateTemp(s.data, ".settings-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(next)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(f.Name(), filepath.Join(s.data, "settings.json")); err != nil {
		return err
	}
	s.config = next
	return nil
}

func (s *server) stop(w http.ResponseWriter, r *http.Request) {
	if !localHost(hostname(r.Host)) || s.shutdown == nil {
		problem(w, http.StatusForbidden, "Stop the app on the computer running it.")
		return
	}
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	s.cleanUploads()
	if len(s.uploads) != 0 {
		problem(w, http.StatusConflict, "Finish or cancel the uploads before stopping the server.")
		return
	}
	respond(w, http.StatusOK, map[string]bool{"ok": true})
	s.shutdown()
}

func openBrowser(url string) {
	var command *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		command = exec.Command("open", url)
	case "windows":
		command = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", url)
	default:
		command = exec.Command("xdg-open", url)
	}
	if err := command.Start(); err == nil {
		go func() { _ = command.Wait() }()
	}
}
