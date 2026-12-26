package demo

// Everything that is not the API: the storefront process, the admin SPA and the seeded pictures.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/pictures"
)

var mimeTypes = map[string]string{".html": "text/html; charset=utf-8", ".js": "text/javascript", ".css": "text/css", ".png": "image/png", ".svg": "image/svg+xml",
	".woff2": "font/woff2", ".webp": "image/webp", ".avif": "image/avif", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif"}

func mimeOf(file string) string {
	if t, ok := mimeTypes[extname(file)]; ok {
		return t
	}
	return "application/octet-stream"
}

// extname is Node's: a name that is only an extension has none.
func extname(p string) string {
	base := strings.TrimRight(p, "/")
	base = base[strings.LastIndexByte(base, '/')+1:]
	i := strings.LastIndexByte(base, '.')
	if i <= 0 || base == ".." {
		return ""
	}
	return base[i:]
}

// resolvePath is path.resolve(root, relative) for an absolute root.
func resolvePath(root, relative string) string {
	if filepath.IsAbs(relative) {
		return filepath.Clean(relative)
	}
	return filepath.Join(root, relative)
}

func inside(root, file string) bool { return strings.HasPrefix(file, root+string(os.PathSeparator)) }

func sendFile(w http.ResponseWriter, contentType string, payload []byte) error {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	w.WriteHeader(200)
	_, _ = w.Write(payload)
	return nil
}

// asset serves the pictures of ASSET_DIR, which nginx serves itself in a real shop.
func (d *Demo) asset(w http.ResponseWriter, r *http.Request, path string) error {
	relative := strings.TrimPrefix(path, "/assets/")
	file := resolvePath(d.assetDir, relative)
	if relative == "" || !inside(d.assetDir, file) {
		return fail(w, 400, "Invalid asset path")
	}
	name, err := filepath.Rel(d.assetDir, file)
	if err != nil {
		return fail(w, 400, "Invalid asset path")
	}
	file = filepath.Join(d.assetDir, pictures.Choose(filepath.ToSlash(name), r.URL.Query().Get("preset"), func(name string) bool {
		_, err := os.Stat(filepath.Join(d.assetDir, name))
		return err == nil
	}))
	payload, err := os.ReadFile(file)
	if err != nil {
		return fail(w, 404, "Not found")
	}
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	return sendFile(w, mimeOf(file), payload)
}

// static serves the admin SPA, which holds no store data before sign-in, and the one demo script it is given.
func (d *Demo) static(w http.ResponseWriter, r *http.Request, path string) error {
	admin := demoRouteTarget(path) == "admin"
	root, relative := d.demoDir, path[1:]
	if admin {
		root, relative = d.adminRoot, strings.TrimLeft(strings.TrimPrefix(path, "/admin"), "/")
	}
	name := relative
	if name == "" {
		name = "index.html"
	}
	file := resolvePath(root, name)
	if !admin && relative != "demo-admin.js" {
		return fail(w, 404, "Not found")
	}
	if !inside(root, file) && file != root {
		return fail(w, 403, "Invalid path")
	}
	payload, err := os.ReadFile(file)
	if err != nil {
		if extname(path) != "" {
			return fail(w, 404, "Not found")
		}
		file = filepath.Join(root, "index.html")
		if payload, err = os.ReadFile(file); err != nil {
			return err
		}
	}
	if admin && extname(file) == ".html" {
		payload = []byte(strings.Replace(string(payload), "</head>", `<script src="/demo-admin.js" defer></script></head>`, 1))
	}
	return sendFile(w, mimeOf(file), payload)
}

const probePage = `<!doctype html><meta charset="utf-8"><meta name="robots" content="noindex"><title>SellRight demo</title><p>SellRight demo. Open this page in a web browser to start a demo session.</p>`

var (
	cartCookie    = re(`^[a-f0-9-]{36}$`)
	countryCookie = re(`^[A-Z]{2}$`)
)

// visitorCookie is what the storefront is told. A returning visitor's CSRF token is not known to the server, and the
// original writes the word "undefined" there.
func visitorCookie(v *visitor) string {
	csrf := v.csrf
	if csrf == "" {
		csrf = "undefined"
	}
	return "sr_demo=" + v.token + "; sr_admin=" + v.token + "; sr_csrf=" + csrf
}

// notStarted says only what the demo itself has to say; anything else could carry the database's words.
func (d *Demo) notStarted(w http.ResponseWriter, err error) error {
	message := "Could not start a demo session"
	if errors.Is(err, errCapacity) || errors.Is(err, errSample) {
		message = err.Error()
	} else {
		d.log.Error("demo: provisioning failed", "err", err)
	}
	return fail(w, 503, message)
}

// document sends a page or asset request to the storefront. A first page load makes the sandbox before it is proxied,
// because the storefront's server rendering already needs it.
func (d *Demo) document(ctx context.Context, w http.ResponseWriter, r *http.Request, u target, h headers, v *visitor, own map[string]string) error {
	if v == nil && extname(u.path) == "" && probeRequest(r.Method, h) {
		return sendFile(w, "text/html; charset=utf-8", []byte(probePage))
	}
	if v == nil && extname(u.path) == "" {
		var err error
		if v, err = d.become(ctx, w, u.hostname, siteFor(own), nil, own); err != nil {
			return d.notStarted(w, err)
		}
	}
	cookie := ""
	if v != nil {
		cookie = visitorCookie(v)
		if c := own["sr_cart"]; cartCookie.MatchString(c) {
			cookie += "; sr_cart=" + c
		}
		if c := own["countryCode"]; countryCookie.MatchString(c) {
			cookie += "; countryCode=" + c
		}
	}
	return d.forward(w, r, cookie, nil)
}

var hopByHop = []string{"Connection", "Keep-Alive", "Proxy-Connection", "Transfer-Encoding", "Upgrade", "Te", "Trailer"}

// forward streams the request to the storefront process with the visitor's cookies in place of the browser's. body
// replaces the request's when it has been read already.
func (d *Demo) forward(w http.ResponseWriter, r *http.Request, cookie string, body []byte) error {
	out := r.Clone(r.Context())
	out.RequestURI = ""
	out.URL.Scheme, out.URL.Host, out.Host = "http", d.storefront, d.storefront
	out.Close = false
	for _, name := range hopByHop {
		out.Header.Del(name)
	}
	if _, ok := out.Header["User-Agent"]; !ok {
		out.Header.Set("User-Agent", "") // none came, none is added
	}
	out.Header.Del("Cookie")
	if cookie != "" {
		out.Header.Set("Cookie", cookie)
	}
	if body != nil {
		out.Body = io.NopCloser(strings.NewReader(string(body)))
		out.ContentLength, out.TransferEncoding = int64(len(body)), nil
		out.Header.Set("Content-Length", strconv.Itoa(len(body)))
	} else if r.ContentLength == 0 {
		out.Body = nil
	}
	res, err := d.proxy.RoundTrip(out)
	if err != nil {
		d.log.Error("Storefront proxy failed", "err", err)
		return fail(w, 502, "Storefront is unavailable. Please retry shortly.")
	}
	defer res.Body.Close()
	for name, values := range res.Header {
		w.Header()[name] = values
	}
	for _, name := range hopByHop {
		w.Header().Del(name)
	}
	if _, ok := res.Header["Content-Type"]; !ok {
		w.Header()["Content-Type"] = nil
	}
	w.WriteHeader(res.StatusCode)
	flush := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	for {
		n, err := res.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return nil // the visitor went away
			}
			_ = flush.Flush()
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			panic(http.ErrAbortHandler) // cut the answer off rather than end it as if it were whole
		}
	}
}
