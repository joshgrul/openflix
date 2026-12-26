package app

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

type fixture struct {
	t       *testing.T
	handler http.Handler
	cookie  *http.Cookie
}

func (f *fixture) do(method, route string, input any, status int) *httptest.ResponseRecorder {
	f.t.Helper()
	var body io.Reader
	switch value := input.(type) {
	case nil:
	case []byte:
		body = bytes.NewReader(value)
	default:
		raw, err := json.Marshal(value)
		if err != nil {
			f.t.Fatal(err)
		}
		body = bytes.NewReader(raw)
	}
	r := httptest.NewRequest(method, "http://127.0.0.1:8096"+route, body)
	r.RemoteAddr = "127.0.0.1:2222"
	r.Header.Set("Origin", "http://127.0.0.1:8096")
	if f.cookie != nil {
		r.AddCookie(f.cookie)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	if w.Code != status {
		f.t.Fatalf("%s %s returned %d, want %d: %s", method, route, w.Code, status, w.Body)
	}
	return w
}

func fixtureServer(t *testing.T, dir string) *fixture {
	t.Helper()
	_, handler, err := newServer(Options{Edition: "openflix", Version: "test"}, dir, "media.example.com")
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, handler: handler}
}

func (f *fixture) upload(name string, data []byte) []byte {
	f.t.Helper()
	r := f.do("POST", "/api/upload/start", map[string]any{"path": name, "size": len(data)}, 201)
	var result struct{ ID string }
	if err := json.Unmarshal(r.Body.Bytes(), &result); err != nil || result.ID == "" {
		f.t.Fatalf("bad upload ticket %s", r.Body)
	}
	route := "/api/upload/" + result.ID
	for offset := 0; offset < len(data); offset += chunkSize {
		end := min(offset+chunkSize, len(data))
		f.do("PUT", route+"?offset="+strconv.Itoa(offset), data[offset:end], 200)
	}
	return f.do("POST", route, nil, 201).Body.Bytes()
}

func TestLibraryUploadAndPrivacy(t *testing.T) {
	settings, library := t.TempDir(), t.TempDir()
	f := fixtureServer(t, settings)
	f.do("GET", "/api/library", nil, 401)
	password := map[string]string{"password": "synthetic local fixture"}
	f.cookie = f.do("POST", "/api/setup", password, 200).Result().Cookies()[0]
	f.do("POST", "/api/settings", map[string]string{"directory": library, "domain": "media.example.com"}, 200)
	f.do("POST", "/api/upload/start", map[string]any{"path": "../escape.mp4", "size": 10}, 400)
	data := bytes.Repeat([]byte("synthetic byte fixture"), (chunkSize/20)+7)
	f.upload("Movies/Series/Example.mp4", data)
	f.upload("Movies/Series/Example.vtt", []byte("WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nSample\n"))
	got, err := os.ReadFile(filepath.Join(library, "Movies", "Series", "Example.mp4"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal("saved bytes did not match")
	}
	reply := f.do("POST", "/api/upload/start", map[string]any{"path": "Movies/Series/Example.mp4", "size": len(data)}, 200)
	if !bytes.Contains(reply.Body.Bytes(), []byte(`"reason":"exists"`)) {
		t.Fatalf("unexpected same-name response %s", reply.Body)
	}
	ticket := f.do("POST", "/api/upload/start", map[string]any{"path": "Movies/Renamed.mp4", "size": len(data)}, 201)
	var upload struct{ ID string }
	_ = json.Unmarshal(ticket.Body.Bytes(), &upload)
	route := "/api/upload/" + upload.ID
	f.do("PUT", route+"?offset=1", data[:chunkSize], 409)
	f.do("POST", route, nil, 409)
	f.do("PUT", route+"?offset=0", data[:chunkSize], 200)
	f.do("PUT", route+"?offset="+strconv.Itoa(chunkSize), data[chunkSize:], 200)
	result := f.do("POST", route, nil, 200)
	if !bytes.Contains(result.Body.Bytes(), []byte(`"reason":"identical"`)) {
		t.Fatalf("unexpected renamed response %s", result.Body)
	}
	if _, err := os.Stat(filepath.Join(library, "Movies", "Renamed.mp4")); !os.IsNotExist(err) {
		t.Fatal("duplicate was created")
	}
	var catalog struct{ Items []mediaItem }
	_ = json.Unmarshal(f.do("GET", "/api/library", nil, 200).Body.Bytes(), &catalog)
	if len(catalog.Items) != 1 || !catalog.Items[0].Captions || catalog.Items[0].Folder != "Series" {
		t.Fatalf("unexpected library %+v", catalog.Items)
	}
	id := catalog.Items[0].ID
	r := httptest.NewRequest("GET", "http://127.0.0.1:8096/api/media/"+id, nil)
	r.AddCookie(f.cookie)
	r.Header.Set("Range", "bytes=1-8")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	if w.Code != 206 || !bytes.Equal(w.Body.Bytes(), data[1:9]) {
		t.Fatalf("range returned %d", w.Code)
	}
	f.do("GET", "/api/captions/"+id, nil, 200)
	f.do("POST", "/api/password", map[string]string{"currentPassword": password["password"], "password": "new synthetic password"}, 200)
	f.do("GET", "/api/library", nil, 401)
	f = fixtureServer(t, settings)
	f.cookie = f.do("POST", "/api/login", map[string]string{"password": "new synthetic password"}, 200).Result().Cookies()[0]
	f.do("GET", "/api/status", nil, 200)
	if err := os.Remove(filepath.Join(library, volumeMarker)); err != nil {
		t.Fatal(err)
	}
	f.do("POST", "/api/upload/start", map[string]any{"path": "Movies/Unsafe.mp4", "size": 10}, 503)
}

func TestDomainAndRequestOrigin(t *testing.T) {
	f := fixtureServer(t, t.TempDir())
	for _, test := range []struct {
		method, url, route, remote, origin, proto string
		status                                    int
	}{
		{"GET", "http://unconfigured.example.com", "/api/session", "127.0.0.1:1234", "", "https", 421},
		{"GET", "http://media.example.com", "/api/session", "127.0.0.1:1234", "", "", 403},
		{"GET", "http://media.example.com", "/api/session", "192.0.2.20:1234", "", "https", 403},
		{"GET", "http://media.example.com", "/api/session", "127.0.0.1:1234", "", "https", 200},
		{"POST", "http://media.example.com", "/api/setup", "127.0.0.1:1234", "https://media.example.com", "https", 403},
		{"POST", "http://127.0.0.1:8096", "/api/setup", "127.0.0.1:1234", "https://unrelated.example", "", 403},
	} {
		r := httptest.NewRequest(test.method, test.url+test.route, nil)
		r.RemoteAddr = test.remote
		r.Header.Set("Origin", test.origin)
		r.Header.Set("X-Forwarded-Proto", test.proto)
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		if w.Code != test.status {
			t.Errorf("%s%s returned %d, want %d", test.url, test.route, w.Code, test.status)
		}
	}
}
