package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func get(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func TestHandlerServesTheBuild(t *testing.T) {
	h := handler(fstest.MapFS{
		"index.html":       {Data: []byte("<!doctype html><title>Gauntlet</title>")},
		"assets/app-1.js":  {Data: []byte("console.log(1)")},
		".keep":            {Data: nil},
		"assets/atlas.png": {Data: []byte("\x89PNG")},
	})
	if r := get(t, h, "GET", "/"); r.Code != 200 || !strings.Contains(r.Body.String(), "Gauntlet") || r.Header().Get("Content-Security-Policy") == "" {
		t.Errorf("index: %d %q", r.Code, r.Body.String())
	}
	if r := get(t, h, "GET", "/assets/app-1.js"); r.Code != 200 || !strings.Contains(r.Header().Get("Content-Type"), "javascript") {
		t.Errorf("asset: %d %s", r.Code, r.Header().Get("Content-Type"))
	}
	if r := get(t, h, "GET", "/some/route"); r.Code != 200 || !strings.Contains(r.Body.String(), "Gauntlet") {
		t.Errorf("client route: %d", r.Code)
	}
	for _, p := range []string{"/assets/missing.js", "/../../etc/passwd.txt", "/assets/../../embed.go"} {
		if r := get(t, h, "GET", p); r.Code != 404 {
			t.Errorf("%s: %d, want 404", p, r.Code)
		}
	}
	if r := get(t, h, "GET", "/.keep"); strings.Contains(r.Body.String(), "keep") || r.Code != 200 {
		t.Errorf("dotfiles must not be served: %d", r.Code)
	}
	if r := get(t, h, "POST", "/"); r.Code != 405 {
		t.Errorf("POST: %d", r.Code)
	}
}

func TestHandlerWithoutABuild(t *testing.T) {
	h := handler(fstest.MapFS{".keep": {Data: nil}})
	if r := get(t, h, "GET", "/"); r.Code != 503 || !strings.Contains(r.Body.String(), "npm run build") {
		t.Errorf("unbuilt: %d %q", r.Code, r.Body.String())
	}
}

func TestEmbeddedHandler(t *testing.T) {
	if r := get(t, Handler(), "GET", "/"); r.Code != 200 && r.Code != 503 {
		t.Errorf("embedded UI: %d", r.Code)
	}
}
