package main

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Cache policy for the built frontend (Vite output in STATIC_DIR):
// files under /assets/ carry a content hash in their name and never change,
// everything else (index.html, favicon, ...) must be revalidated so a deploy
// is picked up at once.
const (
	cacheImmutable  = "public, max-age=31536000, immutable"
	cacheRevalidate = "no-cache"
)

// contentSecurityPolicy for the app shell. Inline styles stay allowed: React,
// TipTap and the collaboration carets set style attributes. WebSockets go to
// the same origin, which 'self' covers.
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; font-src 'self'; connect-src 'self'; object-src 'none'; " +
	"base-uri 'self'; form-action 'self'; frame-ancestors 'none'"

// staticHandler serves the single-page app from dir: an existing file as is,
// any other path without a file extension as index.html (deep links such as
// /d/{id}), and a missing file with an extension as 404, so a stale asset URL
// never gets HTML back. Hidden files are never served. A precompressed
// "<file>.gz" sibling is sent when the client accepts gzip.
func staticHandler(dir string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		clean := path.Clean("/" + r.URL.Path)
		for _, seg := range strings.Split(clean, "/") {
			if strings.HasPrefix(seg, ".") {
				http.NotFound(w, r)
				return
			}
		}
		name := clean
		if name == "/" {
			name = "/index.html"
		}
		if !serveFile(w, r, dir, name) {
			if path.Ext(name) != "" {
				http.NotFound(w, r)
				return
			}
			if !serveFile(w, r, dir, "/index.html") {
				http.NotFound(w, r)
			}
		}
	})
}

// serveFile writes dir+name with its cache and security headers. It returns
// false, writing nothing, when there is no such regular file.
func serveFile(w http.ResponseWriter, r *http.Request, dir, name string) bool {
	full := filepath.Join(dir, filepath.FromSlash(name))
	f, err := os.Open(full)
	if err != nil {
		return false
	}
	defer f.Close() //nolint:errcheck // read-only file
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}

	h := w.Header()
	if strings.HasPrefix(name, "/assets/") {
		h.Set("Cache-Control", cacheImmutable)
	} else {
		h.Set("Cache-Control", cacheRevalidate)
	}
	h.Set("X-Content-Type-Options", "nosniff")
	if path.Ext(name) == ".html" {
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
	}

	// Explicit types: the runtime image has no system MIME table, and Go's
	// built-in one lacks some (woff2). Always from the original name, never ".gz".
	if ct := mimeByExt(name); ct != "" {
		h.Set("Content-Type", ct)
	}
	content, modTime := f, info.ModTime()
	h.Add("Vary", "Accept-Encoding")
	if acceptsGzip(r) {
		if gz, gzInfo, ok := openRegular(full + ".gz"); ok {
			defer gz.Close() //nolint:errcheck // read-only file
			h.Set("Content-Encoding", "gzip")
			content, modTime = gz, gzInfo.ModTime()
		}
	}
	http.ServeContent(w, r, name, modTime, content)
	return true
}

func openRegular(name string) (*os.File, fs.FileInfo, bool) {
	f, err := os.Open(name)
	if err != nil {
		return nil, nil, false
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close() //nolint:errcheck // read-only file, already failing
		return nil, nil, false
	}
	return f, info, true
}

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		enc, q, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(enc), "gzip") && strings.TrimSpace(q) != "q=0" {
			return true
		}
	}
	return false
}

var mimeTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".ico":         "image/x-icon",
	".json":        "application/json",
	".webmanifest": "application/manifest+json",
	".woff2":       "font/woff2",
	".woff":        "font/woff",
	".txt":         "text/plain; charset=utf-8",
}

func mimeByExt(name string) string { return mimeTypes[path.Ext(name)] }

// checkStaticDir fails early when STATIC_DIR is set but has no index.html.
func checkStaticDir(dir string) error {
	info, err := os.Stat(filepath.Join(dir, "index.html"))
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New(filepath.Join(dir, "index.html") + " is not a file")
	}
	return nil
}
