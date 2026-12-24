package edge

import (
	"compress/gzip"
	"net/http"
	"strings"
	"sync"
)

func compressible(kind string) bool {
	kind, _, _ = strings.Cut(kind, ";")
	switch strings.TrimSpace(kind) {
	case "application/json", "application/manifest+json", "application/xml", "image/svg+xml", "application/rss+xml", "application/javascript":
		return true
	}
	return strings.HasPrefix(kind, "text/") && kind != "text/event-stream"
}

func acceptsGzip(r *http.Request) bool {
	for part := range strings.SplitSeq(r.Header.Get("Accept-Encoding"), ",") {
		name, q, _ := strings.Cut(strings.TrimSpace(part), ";")
		if (name == "gzip" || name == "*") && strings.TrimRight(strings.ReplaceAll(q, " ", ""), "0.") != "q=" {
			return true
		}
	}
	return false
}

var writers = sync.Pool{New: func() any { z, _ := gzip.NewWriterLevel(nil, 5); return z }}

// compress gzips text answers nobody compressed yet. A streamed page stays streamed: a flush goes through.
func compress(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !acceptsGzip(r) || r.Method == http.MethodHead || r.Header.Get("Upgrade") != "" || r.Header.Get("Range") != "" {
			next.ServeHTTP(w, r)
			return
		}
		z := &zipped{ResponseWriter: w}
		defer z.end()
		next.ServeHTTP(z, r)
	})
}

type zipped struct {
	http.ResponseWriter
	z       *gzip.Writer
	decided bool
}

func (z *zipped) WriteHeader(status int) {
	if status >= 100 && status < 200 {
		z.ResponseWriter.WriteHeader(status)
		return
	}
	if !z.decided {
		z.decided = true
		h := z.Header()
		if compressible(h.Get("Content-Type")) {
			if !strings.Contains(strings.ToLower(strings.Join(h.Values("Vary"), ",")), "accept-encoding") {
				h.Add("Vary", "Accept-Encoding")
			}
			length := h.Get("Content-Length")
			small := length != "" && len(length) < 4 // under 1000 bytes: not worth it
			if h.Get("Content-Encoding") == "" && !small && status != http.StatusNoContent && status != http.StatusNotModified && status != http.StatusPartialContent {
				h.Set("Content-Encoding", "gzip")
				h.Del("Content-Length")
				if tag := h.Get("ETag"); tag != "" && !strings.HasPrefix(tag, "W/") {
					h.Set("ETag", "W/"+tag)
				}
				z.z = writers.Get().(*gzip.Writer)
				z.z.Reset(z.ResponseWriter)
			}
		}
	}
	z.ResponseWriter.WriteHeader(status)
}

func (z *zipped) Write(b []byte) (int, error) {
	if !z.decided {
		if z.Header().Get("Content-Type") == "" {
			z.Header().Set("Content-Type", http.DetectContentType(b))
		}
		z.WriteHeader(http.StatusOK)
	}
	if z.z != nil {
		return z.z.Write(b)
	}
	return z.ResponseWriter.Write(b)
}

func (z *zipped) FlushError() error {
	if !z.decided {
		z.WriteHeader(http.StatusOK)
	}
	if z.z != nil {
		if err := z.z.Flush(); err != nil {
			return err
		}
	}
	return http.NewResponseController(z.ResponseWriter).Flush()
}

func (z *zipped) Flush() { _ = z.FlushError() }

func (z *zipped) Unwrap() http.ResponseWriter { return z.ResponseWriter }

func (z *zipped) end() {
	if z.z != nil {
		_ = z.z.Close()
		writers.Put(z.z)
		z.z = nil
	}
}
