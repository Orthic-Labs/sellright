// Package replay runs requests the TypeScript engine answered (scripts/oracle/catalog-lib.vec.ts) through Go handlers and
// compares status, headers and body bytes. Only tests use it.
package replay

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/Orthic-Labs/sellright/engine/internal/contract"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
)

// Step is one line item of a scenario: SQL to seed, a request with its recorded answer, or another recorded operation.
type Step struct {
	SQL    []string          `json:"sql"`
	Method string            `json:"m"`
	Path   string            `json:"p"`
	Send   map[string]string `json:"h"`
	Status int               `json:"s"`
	Header map[string]string `json:"rh"`
	Body   string            `json:"b"`
	Raw    json.RawMessage   `json:"-"`
}

// Lines calls fn with the steps of every scenario in testdata/file, or in the file env names.
func Lines(t *testing.T, file, env string, fn func(steps []Step)) {
	t.Helper()
	path := os.Getenv(env)
	if path == "" {
		path = "testdata/" + file
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var in io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		if in, err = gzip.NewReader(f); err != nil {
			t.Fatal(err)
		}
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, 1<<28)
	for sc.Scan() {
		var line struct{ Steps []json.RawMessage }
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		steps := make([]Step, len(line.Steps))
		for i, raw := range line.Steps {
			if err := json.Unmarshal(raw, &steps[i]); err != nil {
				t.Fatal(err)
			}
			steps[i].Raw = raw
		}
		fn(steps)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
}

// Routes maps a path pattern to the handler of its GET.
type Routes map[string]func(http.ResponseWriter, *http.Request) error

// Stack serves routes behind the engine's own outer middleware, in the server's order, with gate around the shop routes.
func Stack(routes Routes, gate func(http.Handler) http.Handler) http.Handler {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	mux := chi.NewRouter()
	mux.Use(httpx.RecordRoute, middleware.GetHead)
	notFound := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("404 Not Found"))
	}
	mux.NotFound(notFound)
	mux.MethodNotAllowed(notFound)
	for pattern, handle := range routes {
		mux.HandleFunc("GET "+pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := handle(w, r); err != nil {
				httpx.Fail(w, r, quiet, false, err)
			}
		})
	}
	var h http.Handler = mux
	if gate != nil {
		h = gate(h)
	}
	h = httpx.Recover(quiet)(h)
	h = httpx.CORS(func(*http.Request, string) bool { return false })(h)
	return contract.Checked(httpx.CachePolicy(httpx.RequestIDs(h)), "tags[] is null") // rows no admin route can write
}

// Check sends the recorded request and describes the first difference, or returns "". known reports whether a body that
// differs does so only by a defect of the TypeScript engine that is on record; nil knows none.
func Check(h http.Handler, s *Step, known func(s *Step, got []byte) bool) string {
	path, _, _ := strings.Cut(s.Path, "#") // a client never sends the fragment
	r := httptest.NewRequest(s.Method, strings.ReplaceAll(path, " ", "%20"), nil)
	r.RemoteAddr = "127.0.0.1:1"
	for k, v := range s.Send {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != s.Status {
		return "status " + http.StatusText(w.Code) + ", want " + http.StatusText(s.Status) + "\n got: " + clip(w.Body.String()) + "\nwant: " + clip(s.Body)
	}
	got := map[string]string{}
	for k, v := range w.Header() {
		got[strings.ToLower(k)] = strings.Join(v, ", ")
	}
	if n, err := strconv.Atoi(got["retry-after"]); s.Status == http.StatusTooManyRequests && err == nil && n >= 50 && n <= 60 && s.Header["retry-after"] != "" {
		got["retry-after"] = s.Header["retry-after"]
	}
	// The TypeScript engine let shared caches keep what a preview of an unpublished store showed.
	if got["cache-control"] == httpx.NoStore && strings.HasPrefix(s.Header["cache-control"], "public") && r.URL.Query().Has("preview_token") {
		got["cache-control"] = s.Header["cache-control"]
	}
	for k := range got {
		if got[k] != s.Header[k] {
			return "header " + k + ": got " + got[k] + ", want " + s.Header[k]
		}
	}
	for k := range s.Header {
		if got[k] != s.Header[k] {
			return "header " + k + ": got " + got[k] + ", want " + s.Header[k]
		}
	}
	body := w.Body.Bytes()
	if s.Status == http.StatusTooManyRequests { // the seconds left in the window depend on how fast each engine was asked
		body, s.Body = seconds.ReplaceAll(body, []byte(" ns")), seconds.ReplaceAllString(s.Body, " ns")
	}
	if s.Method == http.MethodHead {
		body = nil // the HTTP server drops it
	}
	if !bytes.Equal(body, []byte(s.Body)) && (known == nil || !known(s, body)) {
		n := 0
		for n < len(body) && n < len(s.Body) && body[n] == s.Body[n] {
			n++
		}
		from := max(0, n-60)
		return "body\n got: …" + clip(string(body[from:])) + "\nwant: …" + clip(s.Body[from:])
	}
	return ""
}

var seconds = regexp.MustCompile(` \d+s`)

func clip(s string) string { return s[:min(len(s), 400)] }

// Run seeds each scenario with exec and checks every request of it.
func Run(t *testing.T, file, env string, exec func(sql string) error, h http.Handler, known func(s *Step, got []byte) bool) {
	t.Helper()
	scenarios, requests, bad := 0, 0, 0
	statuses := map[int]int{}
	Lines(t, file, env, func(steps []Step) {
		scenarios++
		for i := range steps {
			s := &steps[i]
			if s.SQL != nil {
				for _, sql := range s.SQL {
					if err := exec(sql); err != nil {
						t.Fatalf("%v\n%s", err, sql)
					}
				}
				continue
			}
			requests++
			statuses[s.Status]++
			if msg := Check(h, s, known); msg != "" {
				if bad++; bad <= 12 {
					t.Errorf("scenario %d: %s %s %v: %s", scenarios, s.Method, s.Path, s.Send, msg)
				}
			}
		}
	})
	if requests < 100 {
		t.Errorf("only %d requests recorded", requests)
	}
	t.Logf("%d scenarios, %d requests %v, %d mismatches", scenarios, requests, statuses, bad)
}

// SameUnordered reports whether two bodies differ only in the order of the list under key. The TypeScript engine reads some
// lists without ORDER BY, so their order is the database's choice and can differ between two databases with the same rows.
func SameUnordered(got, want []byte, key string) bool {
	split := func(b []byte) (map[string]json.RawMessage, []string) {
		var o map[string]json.RawMessage
		var list []json.RawMessage
		if json.Unmarshal(b, &o) != nil || json.Unmarshal(o[key], &list) != nil {
			return nil, nil
		}
		items := make([]string, len(list))
		for i, x := range list {
			items[i] = string(x)
		}
		slices.Sort(items)
		delete(o, key)
		return o, items
	}
	a, x := split(got)
	b, y := split(want)
	return a != nil && len(got) == len(want) && slices.Equal(x, y) && maps.EqualFunc(a, b, func(p, q json.RawMessage) bool { return bytes.Equal(p, q) })
}
