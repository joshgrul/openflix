package app

import (
	"encoding/base64"
	"errors"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
)

var audioFormats = map[string]string{
	".mp3": "audio/mpeg", ".flac": "audio/flac", ".m4a": "audio/mp4",
	".ogg": "audio/ogg", ".opus": "audio/ogg", ".wav": "audio/wav", ".aac": "audio/aac",
}
var videoFormats = map[string]string{
	".mp4": "video/mp4", ".m4v": "video/mp4", ".webm": "video/webm", ".ogv": "video/ogg",
	".mov": "video/quicktime", ".mkv": "video/x-matroska", ".avi": "video/x-msvideo",
}
var imageFormats = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".webp": "image/webp",
}
var forbiddenWindows = regexp.MustCompile(`^(?i:CON|PRN|AUX|NUL|COM[0-9¹²³]|LPT[0-9¹²³])(?:\.|$)`)

func safePath(name string) bool {
	if name == "." || !fs.ValidPath(name) || len(name) > 2048 {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if len(part) > 240 || strings.HasPrefix(part, ".") || strings.TrimSpace(part) != part ||
			strings.HasSuffix(part, ".") || strings.ContainsAny(part, `\:*?"<>|`) || forbiddenWindows.MatchString(part) {
			return false
		}
		for _, char := range part {
			if char < 32 || char == 127 {
				return false
			}
		}
	}
	return true
}

func kind(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if audioFormats[ext] != "" {
		return "music"
	}
	if videoFormats[ext] != "" {
		first, _, _ := strings.Cut(name, "/")
		if strings.EqualFold(first, "shows") {
			return "show"
		}
		return "movie"
	}
	return ""
}

type mediaItem struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	Folder   string    `json:"folder"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
	Kind     string    `json:"kind"`
	Captions bool      `json:"captions"`
	Poster   bool      `json:"poster"`
}

func (s *server) library(w http.ResponseWriter, r *http.Request) {
	items := make([]mediaItem, 0)
	root, err := s.drive()
	if err != nil {
		respond(w, http.StatusOK, map[string]any{"items": items, "driveError": err.Error()})
		return
	}
	defer root.Close()
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, readErr error) error {
		if r.Context().Err() != nil {
			return r.Context().Err()
		}
		if readErr != nil {
			return readErr
		}
		if name != "." && !safePath(name) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		category := kind(name)
		if entry.IsDir() || !entry.Type().IsRegular() || category == "" {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		base := strings.TrimSuffix(name, path.Ext(name))
		folder := strings.Trim(path.Dir(name), ".")
		first, remainder, _ := strings.Cut(folder, "/")
		if strings.EqualFold(first, "movies") || strings.EqualFold(first, "shows") || strings.EqualFold(first, "music") {
			folder = remainder
		}
		items = append(items, mediaItem{
			ID:   base64.RawURLEncoding.EncodeToString([]byte(name)),
			Name: strings.TrimSuffix(path.Base(name), path.Ext(name)),
			Path: name, Folder: folder, Size: info.Size(), Modified: info.ModTime(), Kind: category,
			Captions: regular(root, base+".vtt"), Poster: posterPath(root, base) != "",
		})
		return nil
	})
	if err != nil {
		problem(w, http.StatusServiceUnavailable, "The library could not be read. Check the dedicated drive.")
		return
	}
	sort.Slice(items, func(i, j int) bool {
		return strings.ToLower(items[i].Path) < strings.ToLower(items[j].Path)
	})
	respond(w, http.StatusOK, map[string]any{"items": items})
}

func regular(root *os.Root, name string) bool {
	info, err := root.Lstat(name)
	return err == nil && info.Mode().IsRegular()
}

func posterPath(root *os.Root, base string) string {
	for _, ext := range []string{".jpg", ".jpeg", ".png", ".webp"} {
		if regular(root, base+ext) {
			return base + ext
		}
	}
	return ""
}

func mediaName(r *http.Request) string {
	value, err := base64.RawURLEncoding.DecodeString(r.PathValue("id"))
	name := string(value)
	if err != nil || !safePath(name) || kind(name) == "" {
		return ""
	}
	return name
}

func (s *server) media(w http.ResponseWriter, r *http.Request) {
	s.serveMedia(w, r, "media")
}

func (s *server) captions(w http.ResponseWriter, r *http.Request) {
	s.serveMedia(w, r, "captions")
}

func (s *server) poster(w http.ResponseWriter, r *http.Request) {
	s.serveMedia(w, r, "poster")
}

func (s *server) serveMedia(w http.ResponseWriter, r *http.Request, resource string) {
	name := mediaName(r)
	if name == "" {
		http.NotFound(w, r)
		return
	}
	root, err := s.drive()
	if err != nil {
		problem(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	defer root.Close()
	if !regular(root, name) {
		http.NotFound(w, r)
		return
	}
	base := strings.TrimSuffix(name, path.Ext(name))
	ext := strings.ToLower(path.Ext(name))
	contentType := videoFormats[ext]
	if contentType == "" {
		contentType = audioFormats[ext]
	}
	switch resource {
	case "captions":
		name, contentType = base+".vtt", "text/vtt; charset=utf-8"
	case "poster":
		name = posterPath(root, base)
		contentType = imageFormats[strings.ToLower(path.Ext(name))]
	}
	file, stat, err := openRegular(root, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	w.Header().Set("Content-Type", contentType)
	if resource == "media" && r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(name)}))
	}
	http.ServeContent(w, r, path.Base(name), stat.ModTime(), file)
}

func openRegular(root *os.Root, name string) (*os.File, fs.FileInfo, error) {
	if name == "" {
		return nil, nil, fs.ErrNotExist
	}
	before, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, nil, errors.New("expected a regular file")
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, nil, err
	}
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() || !os.SameFile(before, stat) {
		f.Close()
		return nil, nil, errors.New("file changed")
	}
	return f, stat, nil
}
