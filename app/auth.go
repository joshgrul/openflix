package app

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"strings"
	"time"
)

func (s *server) cookieName() string { return s.options.Edition + "_session" }

const sessionLife = 12 * time.Hour

func randomID() string {
	return hex.EncodeToString(randBytes(24))
}

func randBytes(size int) []byte {
	value := make([]byte, size)
	rand.Read(value)
	return value
}

func passwordHash(password string, salt []byte) []byte {
	hash, err := pbkdf2.Key(sha256.New, password, salt, 600000, 32)
	if err != nil {
		panic(err)
	}
	return hash
}

func (s *server) signedIn(r *http.Request) bool {
	cookie, err := r.Cookie(s.cookieName())
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Now().Before(s.sessions[cookie.Value])
}

func (s *server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.signedIn(r) {
			problem(w, http.StatusUnauthorized, "Sign in to continue.")
			return
		}
		next(w, r)
	}
}

func (s *server) session(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	initialized := len(s.config.Password) != 0
	s.mu.Unlock()
	respond(w, http.StatusOK, map[string]any{
		"edition": s.options.Edition, "version": s.options.Version,
		"initialized": initialized, "authenticated": s.signedIn(r),
		"local": localHost(hostname(r.Host)),
	})
}

func (s *server) setup(w http.ResponseWriter, r *http.Request) {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	if !localHost(hostname(r.Host)) || !net.ParseIP(ip).IsLoopback() {
		problem(w, http.StatusForbidden, "Set up the administrator on the computer running the app.")
		return
	}
	var input struct{ Password string }
	if !readJSON(w, r, &input) {
		return
	}
	if len(strings.TrimSpace(input.Password)) < 12 || len(input.Password) > 1024 {
		problem(w, http.StatusBadRequest, "Choose a password with at least 12 characters.")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.config.Password) != 0 {
		problem(w, http.StatusConflict, "The administrator is already set up.")
		return
	}
	next := s.config
	next.Salt = randBytes(16)
	next.Password = passwordHash(input.Password, next.Salt)
	if err := s.saveConfig(next); err != nil {
		problem(w, http.StatusInternalServerError, "Could not save administrator settings.")
		return
	}
	s.newSession(w, r)
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	var input struct{ Password string }
	if !readJSON(w, r, &input) {
		return
	}
	if len(input.Password) > 1024 {
		problem(w, http.StatusBadRequest, "Invalid password.")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.config.Password) == 0 {
		problem(w, http.StatusConflict, "Set up the administrator on the local computer first.")
		return
	}
	if time.Now().Before(s.failedUntil) {
		w.Header().Set("Retry-After", "30")
		problem(w, http.StatusTooManyRequests, "Wait 30 seconds before trying again.")
		return
	}
	hash := passwordHash(input.Password, s.config.Salt)
	if subtle.ConstantTimeCompare(hash, s.config.Password) != 1 {
		s.failures++
		if s.failures >= 5 {
			s.failedUntil = time.Now().Add(30 * time.Second)
			s.failures = 0
		}
		problem(w, http.StatusUnauthorized, "That password did not match.")
		return
	}
	s.failures = 0
	s.newSession(w, r)
}

func (s *server) newSession(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	var oldestKey string
	var oldest time.Time
	for key, expiry := range s.sessions {
		if !now.Before(expiry) {
			delete(s.sessions, key)
		} else if oldestKey == "" || expiry.Before(oldest) {
			oldestKey, oldest = key, expiry
		}
	}
	if len(s.sessions) >= 64 {
		delete(s.sessions, oldestKey)
	}
	if cookie, err := r.Cookie(s.cookieName()); err == nil {
		delete(s.sessions, cookie.Value)
	}
	id := randomID()
	s.sessions[id] = now.Add(sessionLife)
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName(), Value: id, Path: "/", HttpOnly: true,
		Secure: !localHost(hostname(r.Host)), SameSite: http.SameSiteStrictMode,
		MaxAge: int(sessionLife.Seconds()),
	})
	respond(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if cookie, err := r.Cookie(s.cookieName()); err == nil {
		delete(s.sessions, cookie.Value)
	}
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName(), Path: "/", HttpOnly: true, Secure: !localHost(hostname(r.Host)),
		SameSite: http.SameSiteStrictMode, MaxAge: -1,
	})
	respond(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *server) changePassword(w http.ResponseWriter, r *http.Request) {
	var input struct{ CurrentPassword, Password string }
	if !readJSON(w, r, &input) {
		return
	}
	if len(strings.TrimSpace(input.Password)) < 12 || len(input.Password) > 1024 || len(input.CurrentPassword) > 1024 {
		problem(w, http.StatusBadRequest, "Choose a password with at least 12 characters.")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if subtle.ConstantTimeCompare(passwordHash(input.CurrentPassword, s.config.Salt), s.config.Password) != 1 {
		problem(w, http.StatusUnauthorized, "The current password did not match.")
		return
	}
	next := s.config
	next.Salt = randBytes(16)
	next.Password = passwordHash(input.Password, next.Salt)
	if err := s.saveConfig(next); err != nil {
		problem(w, http.StatusInternalServerError, "Could not update the password.")
		return
	}
	clear(s.sessions)
	s.newSession(w, r)
}
