package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
)

const chunkSize = 4 << 20
const maxFileSize = 256 << 30
const uploadLife = time.Hour

type upload struct {
	root          *os.Root
	name, stage   string
	total, offset int64
	lastSeen      time.Time
}

func validTicket(id string) bool {
	if len(id) != 48 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (s *server) startUpload(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Path string
		Size int64
	}
	if !readJSON(w, r, &input) {
		return
	}
	ext := strings.ToLower(path.Ext(input.Path))
	if !safePath(input.Path) || (kind(input.Path) == "" && imageFormats[ext] == "" && ext != ".vtt") {
		problem(w, http.StatusBadRequest, "Choose a video, audio file, poster or WebVTT captions with a valid filename.")
		return
	}
	if input.Size < 1 || input.Size > maxFileSize {
		problem(w, http.StatusBadRequest, "Choose a nonempty file up to 256 GiB.")
		return
	}
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	s.cleanUploads()
	if len(s.uploads) >= 8 {
		problem(w, http.StatusTooManyRequests, "Finish or cancel an upload before starting another.")
		return
	}
	root, err := s.drive()
	if err != nil {
		problem(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	keep := false
	defer func() {
		if !keep {
			root.Close()
		}
	}()
	switch info, err := root.Lstat(input.Path); {
	case err == nil:
		if info.Mode().IsRegular() && info.Size() == input.Size {
			respond(w, http.StatusOK, map[string]any{"duplicate": true, "reason": "exists"})
		} else {
			problem(w, http.StatusConflict, "This destination already exists. Change the name or folder to keep both.")
		}
		return
	case !errors.Is(err, fs.ErrNotExist):
		problem(w, http.StatusBadRequest, "Could not use that destination path.")
		return
	}
	disk := diskCapacity(root.Name())
	if disk.Total > 0 && uint64(input.Size) > disk.Free {
		problem(w, http.StatusInsufficientStorage, "The dedicated drive has less free space than this file needs.")
		return
	}
	// Do not create folders until the file is ready to publish.
	id := randomID()
	stage := partialPrefix + id
	f, err := root.OpenFile(stage, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		problem(w, http.StatusInternalServerError, "Could not start a temporary file on the drive.")
		return
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(stage)
		problem(w, http.StatusInternalServerError, "Could not start a temporary file on the drive.")
		return
	}
	s.uploads[id] = &upload{root: root, name: input.Path, stage: stage, total: input.Size, lastSeen: time.Now()}
	keep = true
	respond(w, http.StatusCreated, map[string]any{"id": id, "offset": 0})
}

func (s *server) lookupUpload(w http.ResponseWriter, r *http.Request) *upload {
	id := r.PathValue("id")
	job := s.uploads[id]
	if job == nil || time.Since(job.lastSeen) > uploadLife {
		problem(w, http.StatusNotFound, "This upload expired. Select the file again.")
		return nil
	}
	current, err := s.drive()
	if err != nil {
		problem(w, http.StatusServiceUnavailable, err.Error())
		return nil
	}
	defer current.Close()
	old, oldErr := job.root.Stat(".")
	now, nowErr := current.Stat(".")
	if oldErr != nil || nowErr != nil || !os.SameFile(old, now) {
		problem(w, http.StatusServiceUnavailable, "The drive changed. Select the original drive before continuing.")
		return nil
	}
	job.lastSeen = time.Now()
	return job
}

func (s *server) writeUpload(w http.ResponseWriter, r *http.Request) {
	offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil || offset < 0 || r.ContentLength < 1 || r.ContentLength > chunkSize {
		problem(w, http.StatusBadRequest, "Send a valid file offset and a piece no larger than 4 MiB.")
		return
	}
	select {
	case s.receiving <- struct{}{}:
		defer func() { <-s.receiving }()
	default:
		problem(w, http.StatusTooManyRequests, "The server is receiving other pieces. Try again shortly.")
		return
	}
	// Read at most one piece before taking the upload lock so a lost
	// connection cannot hold up settings, deletion or other uploads.
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(45 * time.Second))
	defer controller.SetReadDeadline(time.Time{})
	r.Body = http.MaxBytesReader(w, r.Body, chunkSize)
	body, err := io.ReadAll(r.Body)
	if err != nil || int64(len(body)) != r.ContentLength {
		problem(w, http.StatusBadRequest, "The piece did not arrive completely.")
		return
	}
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	job := s.lookupUpload(w, r)
	if job == nil {
		return
	}
	if offset != job.offset || int64(len(body)) > job.total-offset {
		respond(w, http.StatusConflict, map[string]any{"offset": job.offset, "error": "The server expected a different file offset."})
		return
	}
	f, err := job.root.OpenFile(job.stage, os.O_WRONLY, 0600)
	if err != nil {
		problem(w, http.StatusInternalServerError, "Could not write to the drive.")
		return
	}
	n, err := f.WriteAt(body, offset)
	if err != nil || n != len(body) {
		_ = f.Truncate(offset)
		_ = f.Close()
		problem(w, http.StatusInsufficientStorage, "The drive could not save the whole piece.")
		return
	}
	if err := f.Close(); err != nil {
		problem(w, http.StatusInternalServerError, "The drive could not finish writing the piece.")
		return
	}
	job.offset += int64(n)
	respond(w, http.StatusOK, map[string]int64{"offset": job.offset})
}

func (s *server) finishUpload(w http.ResponseWriter, r *http.Request) {
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	job := s.lookupUpload(w, r)
	if job == nil {
		return
	}
	if job.offset != job.total {
		problem(w, http.StatusConflict, "This file is still incomplete.")
		return
	}
	f, err := job.root.OpenFile(job.stage, os.O_RDWR, 0600)
	if err != nil {
		problem(w, http.StatusInternalServerError, "The temporary file could not be verified.")
		return
	}
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() || stat.Size() != job.total {
		f.Close()
		problem(w, http.StatusInternalServerError, "The temporary file could not be verified.")
		return
	}
	err = f.Sync()
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		problem(w, http.StatusInternalServerError, "The drive could not finalize the file.")
		return
	}
	id := r.PathValue("id")
	if kind(job.name) != "" {
		duplicate, err := identicalMedia(r.Context(), job)
		if err != nil {
			problem(w, http.StatusServiceUnavailable, "Could not check the library for duplicates. The temporary file is still available.")
			return
		}
		if duplicate {
			s.dropUpload(id)
			respond(w, http.StatusOK, map[string]any{"duplicate": true, "reason": "identical"})
			return
		}
	}
	if err := job.root.MkdirAll(path.Dir(job.name), 0700); err != nil {
		problem(w, http.StatusInternalServerError, "Could not create the destination folder.")
		return
	}
	// Publish atomically without replacing an existing file, including a
	// file created by another app after this upload started.
	if err := job.root.Link(job.stage, job.name); err != nil {
		if errors.Is(err, fs.ErrExist) {
			s.dropUpload(id)
			problem(w, http.StatusConflict, "A file already exists at this destination. It was kept.")
			return
		}
		problem(w, http.StatusInternalServerError, "The drive could not publish the file.")
		return
	}
	s.dropUpload(id)
	respond(w, http.StatusCreated, map[string]bool{"duplicate": false})
}

func identicalMedia(ctx context.Context, job *upload) (bool, error) {
	found := errors.New("identical")
	var uploaded []byte
	err := fs.WalkDir(job.root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, fs.ErrNotExist) && name != "." {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.IsDir() && name != "." && !safePath(name) {
			return fs.SkipDir
		}
		if !entry.Type().IsRegular() || !safePath(name) || kind(name) == "" {
			return nil
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || info.Size() != job.total {
			return err
		}
		if uploaded == nil {
			uploaded, err = fileDigest(ctx, job.root, job.stage)
			if err != nil {
				return err
			}
		}
		digest, err := fileDigest(ctx, job.root, name)
		if err == nil && string(digest) == string(uploaded) {
			return found
		}
		return nil
	})
	if errors.Is(err, found) {
		return true, nil
	}
	return false, err
}

func fileDigest(ctx context.Context, root *os.Root, name string) ([]byte, error) {
	f, stat, err := openRegular(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	hash := sha256.New()
	buffer := make([]byte, 256<<10)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, err := f.Read(buffer)
		if n > 0 {
			_, _ = hash.Write(buffer[:n])
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	after, err := root.Lstat(name)
	if err != nil || !os.SameFile(stat, after) || stat.Size() != after.Size() || !stat.ModTime().Equal(after.ModTime()) {
		return nil, errors.New("file changed during duplicate check")
	}
	return hash.Sum(nil), nil
}

func (s *server) dropUpload(id string) {
	job := s.uploads[id]
	_ = job.root.Remove(job.stage)
	_ = job.root.Close()
	delete(s.uploads, id)
}

func (s *server) cleanUploads() {
	for id, job := range s.uploads {
		if time.Since(job.lastSeen) > uploadLife {
			s.dropUpload(id)
		}
	}
}

func (s *server) cancelUpload(w http.ResponseWriter, r *http.Request) {
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	if id := r.PathValue("id"); s.uploads[id] != nil {
		s.dropUpload(id)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) expireUploads(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.uploadMu.Lock()
			s.cleanUploads()
			s.uploadMu.Unlock()
		}
	}
}
