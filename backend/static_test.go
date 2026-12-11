package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// webDir builds a small Vite-like output directory.
func webDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	// A file next to the web root that must never be reachable.
	if err := os.WriteFile(filepath.Join(root, "outside.txt"), []byte("SECRET-OUTSIDE"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "web")
	files := map[string]string{
		"index.html":              "<!doctype html><title>app</title>",
		"favicon.svg":             "<svg/>",
		"assets/index-abc123.js":  "console.log('app')",
		"assets/index-abc123.css": "body{}",
		"assets/font-xyz.woff2":   "woff2",
		".env":                    "SECRET=1",
		"assets/.hidden.js":       "hidden",
	}
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A precompressed sibling, as the Dockerfile produces.
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(files["assets/index-abc123.js"])); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets/index-abc123.js.gz"), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func get(h http.Handler, method, target string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestStaticServing(t *testing.T) {
	t.Parallel()
	s := &Server{StaticDir: webDir(t)}
	h := s.Handler()
	tests := []struct {
		name, method, path string
		code               int
		body               string // substring
		cache, ctype       string
	}{
		{"root is the app", "GET", "/", 200, "<title>app</title>", cacheRevalidate, "text/html; charset=utf-8"},
		{"index.html", "GET", "/index.html", 200, "<title>app</title>", cacheRevalidate, "text/html; charset=utf-8"},
		{"deep link", "GET", "/d/0b2f3c4d-0000-4000-8000-000000000000", 200, "<title>app</title>", cacheRevalidate, "text/html; charset=utf-8"},
		{"nested deep link", "GET", "/login", 200, "<title>app</title>", cacheRevalidate, "text/html; charset=utf-8"},
		{"hashed script", "GET", "/assets/index-abc123.js", 200, "console.log", cacheImmutable, "text/javascript; charset=utf-8"},
		{"hashed style", "GET", "/assets/index-abc123.css", 200, "body{}", cacheImmutable, "text/css; charset=utf-8"},
		{"font", "GET", "/assets/font-xyz.woff2", 200, "woff2", cacheImmutable, "font/woff2"},
		{"unhashed file", "GET", "/favicon.svg", 200, "<svg/>", cacheRevalidate, "image/svg+xml"},
		{"HEAD", "HEAD", "/", 200, "", cacheRevalidate, "text/html; charset=utf-8"},
		{"missing asset is 404, not HTML", "GET", "/assets/index-old999.js", 404, "", "", ""},
		{"missing file with extension", "GET", "/robots.txt", 404, "", "", ""},
		{"dotfile", "GET", "/.env", 404, "", "", ""},
		{"hidden asset", "GET", "/assets/.hidden.js", 404, "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := get(h, tt.method, tt.path)
			if rec.Code != tt.code {
				t.Fatalf("%s %s = %d, want %d (%q)", tt.method, tt.path, rec.Code, tt.code, rec.Body.String())
			}
			if tt.code != 200 {
				if strings.Contains(rec.Body.String(), "<title>app") || strings.Contains(rec.Body.String(), "SECRET") {
					t.Fatalf("error response leaked content: %q", rec.Body.String())
				}
				return
			}
			if !strings.Contains(rec.Body.String(), tt.body) {
				t.Errorf("body %q lacks %q", rec.Body.String(), tt.body)
			}
			if got := rec.Header().Get("Cache-Control"); got != tt.cache {
				t.Errorf("Cache-Control = %q, want %q", got, tt.cache)
			}
			if got := rec.Header().Get("Content-Type"); got != tt.ctype {
				t.Errorf("Content-Type = %q, want %q", got, tt.ctype)
			}
			if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options = %q", got)
			}
		})
	}
}

func TestStaticTraversal(t *testing.T) {
	t.Parallel()
	h := (&Server{StaticDir: webDir(t)}).Handler()
	for _, p := range []string{"/../outside.txt", "/%2e%2e/outside.txt", "/assets/../../outside.txt", "/..%2foutside.txt", "/%2e%2e%2foutside.txt"} {
		rec := get(h, "GET", p)
		if strings.Contains(rec.Body.String(), "SECRET-OUTSIDE") {
			t.Errorf("GET %s served a file outside the web root", p)
		}
	}
}

func TestStaticHTMLSecurityHeaders(t *testing.T) {
	t.Parallel()
	h := (&Server{StaticDir: webDir(t)}).Handler()
	rec := get(h, "GET", "/d/x")
	for k, want := range map[string]string{
		"Content-Security-Policy": contentSecurityPolicy,
		"X-Frame-Options":         "DENY",
		"Referrer-Policy":         "same-origin",
	} {
		if got := rec.Header().Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if !strings.Contains(contentSecurityPolicy, "frame-ancestors 'none'") || strings.Contains(contentSecurityPolicy, "script-src 'self' 'unsafe") {
		t.Errorf("CSP too loose: %s", contentSecurityPolicy)
	}
}

func TestStaticGzip(t *testing.T) {
	t.Parallel()
	h := (&Server{StaticDir: webDir(t)}).Handler()

	rec := get(h, "GET", "/assets/index-abc123.js", "Accept-Encoding", "br, gzip")
	if rec.Header().Get("Content-Encoding") != "gzip" || rec.Header().Get("Content-Type") != "text/javascript; charset=utf-8" {
		t.Fatalf("headers %v, want gzip with the original Content-Type", rec.Header())
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(zr)
	if string(plain) != "console.log('app')" {
		t.Fatalf("gunzipped %q", plain)
	}
	if !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") {
		t.Errorf("Vary = %q", rec.Header().Get("Vary"))
	}

	for _, ae := range []string{"", "br", "gzip;q=0"} {
		rec = get(h, "GET", "/assets/index-abc123.js", "Accept-Encoding", ae)
		if rec.Header().Get("Content-Encoding") != "" || rec.Body.String() != "console.log('app')" {
			t.Fatalf("Accept-Encoding %q: got encoding %q body %q", ae, rec.Header().Get("Content-Encoding"), rec.Body.String())
		}
	}
	// No .gz sibling: plain.
	rec = get(h, "GET", "/assets/index-abc123.css", "Accept-Encoding", "gzip")
	if rec.Header().Get("Content-Encoding") != "" || rec.Body.String() != "body{}" {
		t.Fatalf("css without .gz: %v %q", rec.Header(), rec.Body.String())
	}
}

func TestStaticDoesNotShadowAPI(t *testing.T) {
	t.Parallel()
	s := &Server{StaticDir: webDir(t)}
	h := s.Handler()
	rec := get(h, "GET", "/api/nope")
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), `"error"`) {
		t.Fatalf("GET /api/nope = %d %q, want the JSON 404", rec.Code, rec.Body.String())
	}
	if rec := get(h, "POST", "/d/x"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST on an app path = %d, want 405", rec.Code)
	}
}

func TestNoStaticDirServesNothing(t *testing.T) {
	t.Parallel()
	h := (&Server{}).Handler()
	if rec := get(h, "GET", "/"); rec.Code != 404 {
		t.Fatalf("GET / without STATIC_DIR = %d, want 404", rec.Code)
	}
}

func TestCheckStaticDir(t *testing.T) {
	t.Parallel()
	if err := checkStaticDir(webDir(t)); err != nil {
		t.Fatalf("valid dir: %v", err)
	}
	if err := checkStaticDir(t.TempDir()); err == nil {
		t.Fatal("dir without index.html accepted")
	}
}

func TestHealthcheckCommand(t *testing.T) {
	t.Parallel()
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer ok.Close()
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }))
	defer down.Close()
	if err := healthcheck(ok.URL); err != nil {
		t.Fatalf("200: %v", err)
	}
	if err := healthcheck(down.URL); err == nil {
		t.Fatal("503 counted as healthy")
	}
	if err := healthcheck("http://127.0.0.1:1/healthz"); err == nil {
		t.Fatal("refused connection counted as healthy")
	}
}
