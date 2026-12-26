package app

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const volumeMarker = ".openflix-volume"
const partialPrefix = ".openflix-upload-"

type capacity struct {
	Total   uint64 `json:"total"`
	Free    uint64 `json:"free"`
	Present bool   `json:"present"`
}

func openDrive(c config) (*os.Root, error) {
	if c.Directory == "" || c.Marker == "" {
		return nil, errors.New("dedicate a library folder in Settings")
	}
	root, err := os.OpenRoot(c.Directory)
	if err != nil {
		return nil, errors.New("the dedicated drive is unavailable")
	}
	marker, err := root.Lstat(volumeMarker)
	if err == nil && marker.Mode().IsRegular() && marker.Size() == int64(len(c.Marker)) {
		value, readErr := root.ReadFile(volumeMarker)
		if readErr == nil && string(value) == c.Marker {
			return root, nil
		}
	}
	root.Close()
	return nil, errors.New("the dedicated drive could not be verified")
}

func (s *server) drive() (*os.Root, error) {
	s.mu.Lock()
	c := s.config
	s.mu.Unlock()
	return openDrive(c)
}

func (s *server) status(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	c := s.config
	s.mu.Unlock()
	var disk capacity
	var driveError string
	if root, err := openDrive(c); err == nil {
		disk = diskCapacity(root.Name())
		root.Close()
	} else {
		driveError = err.Error()
	}
	respond(w, http.StatusOK, map[string]any{
		"edition": s.options.Edition, "version": s.options.Version,
		"directory": c.Directory, "domain": c.Domain, "domainActive": s.domain,
		"uptimeSeconds": int64(time.Since(s.started).Seconds()), "online": true,
		"drive": disk, "driveError": driveError,
	})
}

func (s *server) settings(w http.ResponseWriter, r *http.Request) {
	if !localHost(hostname(r.Host)) {
		problem(w, http.StatusForbidden, "Change storage and domain settings on the computer running the app.")
		return
	}
	var input struct{ Directory, Domain string }
	if !readJSON(w, r, &input) {
		return
	}
	domain := strings.ToLower(strings.TrimSpace(input.Domain))
	if !validDomain(domain) {
		problem(w, http.StatusBadRequest, "Use a bare DNS name such as media.example.com.")
		return
	}
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.config
	next.Domain = domain
	directory := input.Directory
	if directory == s.config.Directory {
		if err := s.saveConfig(next); err != nil {
			problem(w, http.StatusInternalServerError, "Could not save the settings.")
			return
		}
		respond(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	if len(s.uploads) != 0 {
		problem(w, http.StatusConflict, "Finish or cancel the current uploads before changing storage.")
		return
	}
	if !filepath.IsAbs(directory) {
		problem(w, http.StatusBadRequest, "Enter the absolute path of an existing folder.")
		return
	}
	directory, err := filepath.EvalSymlinks(filepath.Clean(directory))
	if err != nil || containsPath(directory, s.data) || containsPath(s.data, directory) {
		problem(w, http.StatusBadRequest, "Choose an existing library folder outside the application settings folder.")
		return
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		problem(w, http.StatusBadRequest, "Could not open that folder.")
		return
	}
	defer root.Close()
	marker, err := dedicate(root)
	if err != nil {
		problem(w, http.StatusBadRequest, "Choose a writable library folder that supports hard links, such as on NTFS, APFS or ext4.")
		return
	}
	next.Directory, next.Marker = directory, marker
	if err := s.saveConfig(next); err != nil {
		problem(w, http.StatusInternalServerError, "Could not save the settings.")
		return
	}
	respond(w, http.StatusOK, map[string]bool{"ok": true})
}

func containsPath(parent, path string) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		parent, path = strings.ToLower(parent), strings.ToLower(path)
	}
	follow, err := filepath.Rel(parent, path)
	return err == nil && follow != ".." && !strings.HasPrefix(follow, ".."+string(filepath.Separator))
}

func dedicate(root *os.Root) (string, error) {
	probe := partialPrefix + randomID()
	file, err := root.OpenFile(probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	defer root.Remove(probe)
	if err := file.Close(); err != nil {
		return "", err
	}
	if err := root.Link(probe, probe+"-link"); err != nil {
		return "", err
	}
	if err := root.Remove(probe + "-link"); err != nil {
		return "", err
	}
	info, err := root.Lstat(volumeMarker)
	if err == nil {
		if !info.Mode().IsRegular() || info.Size() != 48 {
			return "", errors.New("invalid storage marker")
		}
		value, err := root.ReadFile(volumeMarker)
		if err != nil || !validTicket(string(value)) {
			return "", errors.New("invalid storage marker")
		}
		return string(value), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	marker := randomID()
	f, err := root.OpenFile(volumeMarker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(marker); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return "", err
	}
	return marker, f.Close()
}

// Old partials came from an interrupted process. A second instance may be
// running, so only remove staging files older than a day.
func (s *server) warmStorage() error {
	if s.config.Directory == "" {
		return nil
	}
	root, err := s.drive()
	if err != nil {
		return err
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, partialPrefix) || !validTicket(strings.TrimPrefix(name, partialPrefix)) {
			continue
		}
		info, err := entry.Info()
		if err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) > 24*time.Hour {
			_ = root.Remove(name)
		}
	}
	return nil
}
