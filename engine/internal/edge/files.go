package edge

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/pictures"
)

// adminCSP is CSP_PROD of packages/admin/src/lib/csp.ts; a test compares them.
const adminCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: https:; font-src 'self' data:; connect-src 'self' https:; frame-ancestors 'none'; base-uri 'self'; form-action 'self'; object-src 'none'"

var types = map[string]string{".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".css": "text/css; charset=utf-8", ".json": "application/json",
	".webmanifest": "application/manifest+json", ".svg": "image/svg+xml", ".png": "image/png", ".ico": "image/x-icon", ".webp": "image/webp", ".avif": "image/avif",
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".woff2": "font/woff2", ".txt": "text/plain; charset=utf-8", ".mp4": "video/mp4", ".pdf": "application/pdf"}

func typeOf(name string) string {
	if t := types[strings.ToLower(path.Ext(name))]; t != "" {
		return t
	}
	return "application/octet-stream"
}

type page struct {
	raw, zipped []byte
	kind, tag   string
}

type adminPages map[string]page

// newAdmin reads the built admin into memory: it is about two megabytes.
func newAdmin(files fs.FS) (http.Handler, error) {
	if files == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "This build of the engine has no admin pages. Use a released build, or serve packages/admin yourself.", http.StatusNotFound)
		}), nil
	}
	pages := adminPages{}
	err := fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			return err
		}
		raw, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		p := page{raw: raw, kind: typeOf(name), tag: `"` + hex.EncodeToString(sum[:12]) + `"`}
		if compressible(p.kind) {
			var b bytes.Buffer
			z, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
			_, _ = z.Write(raw)
			if err := z.Close(); err != nil {
				return err
			}
			p.zipped = b.Bytes()
		}
		pages["/"+name] = p
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading the admin pages: %w", err)
	}
	return pages, nil
}

// IsAdmin reports whether an answer with these headers is one of the admin's pages.
func IsAdmin(h http.Header) bool { return h.Get("Content-Security-Policy") == adminCSP }

func (a adminPages) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", adminCSP)
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	h.Set("X-Frame-Options", "DENY")
	p, found := a[r.URL.Path]
	static := strings.HasPrefix(r.URL.Path, "/admin-static/")
	switch {
	case found && static:
		h.Set("Cache-Control", "public, max-age=31536000, immutable") // the build names these files by their content
	case static:
		http.Error(w, "Not found", http.StatusNotFound)
		return
	case !found:
		p = a["/index.html"] // a page of the single-page app
		fallthrough
	default:
		h.Set("Cache-Control", "no-cache")
	}
	h.Set("Content-Type", p.kind)
	h.Set("ETag", p.tag)
	h.Add("Vary", "Accept-Encoding")
	if match := r.Header.Get("If-None-Match"); match != "" && strings.Contains(match, strings.Trim(p.tag, `"`)) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	body := p.raw
	if p.zipped != nil && acceptsGzip(r) {
		h.Set("Content-Encoding", "gzip")
		body = p.zipped
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(body)
	}
}

// assets serves the uploaded pictures below dir, smaller ones for ?preset=. Every upload gets a new name, so they never change.
func assets(dir string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		missing := func() { http.Error(w, "Not found", http.StatusNotFound) }
		if dir == "" || r.Method != http.MethodGet && r.Method != http.MethodHead {
			missing()
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/assets/")
		if !fs.ValidPath(name) || name == "." || strings.Contains("/"+name, "/.") {
			missing()
			return
		}
		root, err := os.OpenRoot(dir) // neither .. nor a link leaves the folder
		if err != nil {
			missing()
			return
		}
		defer root.Close()
		name = pictures.Choose(name, r.URL.Query().Get("preset"), func(file string) bool {
			_, err := root.Stat(file)
			return err == nil
		})
		f, err := root.Open(name)
		if err != nil {
			missing()
			return
		}
		defer f.Close()
		stat, err := f.Stat()
		if err != nil || !stat.Mode().IsRegular() {
			missing()
			return
		}
		h := w.Header()
		h.Set("Content-Type", typeOf(name))
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
		// An uploaded file opened on its own must not run anything on the shop's or the admin's origin.
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; sandbox")
		http.ServeContent(w, r, "", stat.ModTime().Truncate(time.Second), f)
	})
}
