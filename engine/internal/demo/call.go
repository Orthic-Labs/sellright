package demo

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
)

// answer records what the engine's handler wrote.
type answer struct {
	header http.Header
	sent   http.Header // as it was when the status was written
	status int
	body   bytes.Buffer
}

func (a *answer) Header() http.Header { return a.header }

func (a *answer) WriteHeader(status int) {
	if a.status == 0 && status >= 200 {
		a.status, a.sent = status, a.header.Clone()
	}
}

func (a *answer) Write(b []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	return a.body.Write(b)
}

func (a *answer) Flush() {}

func (a *answer) ok() bool { return a.status >= 200 && a.status < 300 }

// call asks the engine's handler in process, as the visitor's store. There is no socket: the handler sees no peer, so
// its rate limits go by X-Real-IP, which is the visitor. body is nil for a request without one.
func (d *Demo) call(ctx context.Context, v *visitor, target, method string, body any, extra map[string]string) *answer {
	var raw []byte
	if body != nil {
		raw = stringify(body)
	}
	u, err := url.ParseRequestURI(target)
	a := &answer{header: http.Header{}}
	if err != nil {
		a.WriteHeader(http.StatusNotFound)
		return a
	}
	u.Scheme, u.Host = "http", "localhost"
	// The work is finished even when the visitor goes away, as app.request does.
	r := (&http.Request{Method: method, URL: u, RequestURI: target, Host: u.Host, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{}, Body: http.NoBody}).WithContext(context.WithoutCancel(ctx))
	if raw != nil {
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(raw)), int64(len(raw))
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Store-Slug", v.slug)
	r.Header.Set("X-Real-Ip", v.id)
	for k, x := range extra {
		r.Header.Set(k, x)
	}
	d.api.ServeHTTP(a, r)
	a.WriteHeader(http.StatusOK)
	return a
}
