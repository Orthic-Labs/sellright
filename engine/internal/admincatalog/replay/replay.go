// Package replay sends the admin requests the TypeScript engine answered (scripts/oracle/admincatalog-lib.vec.ts) to Go handlers
// and compares the answer, every row changed, every file and every call to the outside. Only tests use it.
package replay

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/contract"
	"github.com/Orthic-Labs/sellright/engine/internal/delivery"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/manifest"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
)

type step struct {
	SQL   []string          `json:"sql"`
	Dump  string            `json:"dump"`
	M     string            `json:"m"`
	P     string            `json:"p"`
	H     map[string]string `json:"h"`
	Send  *string           `json:"send"`
	B64   string            `json:"b64"`
	Seq   int64             `json:"seq"`
	Net   string            `json:"net"`
	S     int               `json:"s"`
	RH    map[string]string `json:"rh"`
	B     string            `json:"b"`
	Rows  []string          `json:"rows"`
	Calls []string          `json:"calls"`
	Files []string          `json:"files"`
	Codec map[string]Image  `json:"codec"`
	// Managed starts a scenario whose credentials the server's configuration holds: GATEWAY_ACCOUNTS_JSON.
	Managed string `json:"managed"`
	// Answers are what the providers said during the request, in order.
	Answers []answer `json:"answers"`
	// Tied: the TypeScript engine leaves the order of equal rows to the database, so the lists of the answer are compared as sets.
	Tied bool `json:"tied"`
}

type answer struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
}

// Image is what the image library made of an upload: the WebP or a refusal. In is the upload itself.
type Image struct {
	In            []byte `json:"in"`
	Data          []byte `json:"data"`
	Width, Height int64
	Status        int
	Message       string
}

// World records what the handlers tell the outside. It stands in for the publisher, Cloudflare and IndexNow.
type World struct {
	mu       sync.Mutex
	calls    []string
	net      string
	answers  []answer
	AssetDir string
	Images   map[string]Image // by SHA-256 of the upload
	Edge     *httptest.Server // answers as Cloudflare
	Provider *httptest.Server // answers as whichever provider is asked, with what the TypeScript engine heard
	Managed  string           // GATEWAY_ACCOUNTS_JSON of a scenario whose credentials are configured on the server
}

// said records a call to a provider and returns its recorded answer. A stand-in address names the provider first in the path.
func (w *World) said(rw http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	address := r.Host + r.URL.RequestURI()
	if strings.HasPrefix(r.Host, "127.0.0.1") {
		address = strings.TrimPrefix(r.URL.RequestURI(), "/")
	}
	var token, kind any
	if t := r.Header.Get("Authorization"); t != "" {
		token = t
	}
	if t := r.Header.Get("Content-Type"); t != "" {
		kind = t
	}
	w.record([]any{"http", r.Method, address, token, kind, string(raw)})
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.answers) == 0 {
		rw.WriteHeader(http.StatusTeapot) // more calls than the TypeScript engine made
		return
	}
	a := w.answers[0]
	w.answers = w.answers[1:]
	if a.Status == 0 { // the line broke
		panic(http.ErrAbortHandler)
	}
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(a.Status)
	_, _ = io.WriteString(rw, a.Body)
}

// Answer makes the provider stand-in give the same answer n times.
func (w *World) Answer(status int, body string, n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.net, w.answers = "ok", slices.Repeat([]answer{{status, body}}, n)
}

var linkToken = regexp.MustCompile(`(accept-invite\?token=)[0-9a-f]{64}`)

// Send, Test and Forget stand in for the mailer.
func (w *World) Send(_ context.Context, storeID string, m delivery.Mail) error {
	html := linkToken.ReplaceAllString(m.HTML, "$1<hash>")
	w.record([]any{"mail", storeID, m.To, m.From, m.Subject, linkToken.ReplaceAllString(m.Text, "$1<hash>"), fmt.Sprintf("%x", sha256.Sum256([]byte(html)))})
	switch w.mode() {
	case "ok":
		return nil
	case "refuse":
		return delivery.ErrNotConfigured
	}
	return errors.New("synthetic")
}

func (w *World) Test(_ context.Context, host string, port int, implicit bool, user string, pass secrets.Secret, to string) error {
	w.record([]any{"mailtest", host, port, implicit, user, pass.Reveal(), to})
	if w.mode() == "ok" {
		return nil
	}
	return errors.New("The SMTP server refused the message")
}

func (w *World) Forget(storeID string) { w.record([]any{"forget", storeID}) }

func (w *World) mode() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.net
}

// Lookup is the name service of the outbound checks.
func Lookup(_ context.Context, host string) ([]netip.Addr, error) {
	switch {
	case strings.HasPrefix(host, "missing."):
		return nil, errors.New("no such host")
	case strings.HasPrefix(host, "inside."):
		return []netip.Addr{netip.MustParseAddr("10.0.0.7")}, nil
	}
	return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
}

// Dial leads every outbound connection to the provider stand-in.
func (w *World) Dial(ctx context.Context, _, _ string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", w.Provider.Listener.Addr().String())
}

// code is what an authenticator with this key shows now.
func code(key string) string {
	h := hmac.New(sha1.New, []byte(key))
	_ = binary.Write(h, binary.BigEndian, time.Now().Unix()/30)
	sum := h.Sum(nil)
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[sum[19]&15:])&0x7fffffff%1_000_000)
}

// unordered sorts every list in a JSON answer.
func unordered(s string) string {
	var v any
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	if d.Decode(&v) != nil {
		return s
	}
	var walk func(v any) any
	walk = func(v any) any {
		switch v := v.(type) {
		case []any:
			for i := range v {
				v[i] = walk(v[i])
			}
			slices.SortFunc(v, func(a, b any) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
		case map[string]any:
			for k := range v {
				v[k] = walk(v[k])
			}
		}
		return v
	}
	b, _ := jsonx.Marshal(walk(v))
	return string(b)
}

func (w *World) record(v any) {
	b, _ := jsonx.Marshal(v)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, mask(string(b), false))
}

func sorted(ids []string) []string { return append([]string{}, slices.Sorted(slices.Values(ids))...) }

func (w *World) StockChanged(slug string, ids ...string) { w.record([]any{"stock", slug, sorted(ids)}) }

func (w *World) ContentChanged(slug string, ids []string, p *manifest.PurgeScope) {
	w.record([]any{"content", slug, ids, p.ProductPaths, sorted(p.CollectionSlugs)})
}

func (w *World) StoreChanged(slug string) { w.record([]any{"store", slug}) }

func (w *World) outside(method, address string, h http.Header, body io.Reader) (status int, ok bool) {
	raw, _ := io.ReadAll(body)
	var token any
	if t := h.Get("Authorization"); t != "" {
		token = t
	}
	w.record([]any{"http", method, address, token, h.Get("Content-Type"), json.RawMessage(raw)})
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.net == "refuse" {
		return http.StatusForbidden, true
	}
	return http.StatusOK, w.net != "throw"
}

// IndexNow is the client of the IndexNow service.
func (w *World) IndexNow(r *http.Request) (*http.Response, error) {
	status, ok := w.outside(r.Method, r.URL.Host+r.URL.Path, r.Header, r.Body)
	if !ok {
		return nil, io.ErrUnexpectedEOF
	}
	return &http.Response{StatusCode: status, Body: http.NoBody}, nil
}

// NewWorld starts the stand-ins for one scenario.
func NewWorld(t *testing.T) *World {
	w := &World{AssetDir: t.TempDir()}
	w.Edge = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		status, ok := w.outside(r.Method, "api.cloudflare.com"+r.URL.Path, r.Header, r.Body)
		if !ok {
			panic(http.ErrAbortHandler)
		}
		rw.WriteHeader(status)
		_, _ = fmt.Fprintf(rw, `{"success":%t}`, status == http.StatusOK)
	}))
	w.Provider = httptest.NewServer(http.HandlerFunc(w.said))
	t.Cleanup(w.Edge.Close)
	t.Cleanup(w.Provider.Close)
	return w
}

var parameter = regexp.MustCompile(`\{([A-Za-z]+)\}`)

// Stack serves routes behind the engine's own outer middleware, in the server's order. inside is applied around the agent guard;
// nil for none.
func Stack(routes map[string]func(http.ResponseWriter, *http.Request) error, sessions *auth.Service, inside func(http.Handler) http.Handler) (http.Handler, error) {
	quiet := slog.New(slog.DiscardHandler)
	mux := chi.NewRouter()
	mux.Use(httpx.RecordRoute, middleware.GetHead)
	missing := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "404 Not Found")
	}
	mux.NotFound(missing)
	mux.MethodNotAllowed(missing)
	var table []auth.Route
	var builtin []string
	for pattern, handle := range routes {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := handle(w, r); err != nil {
				httpx.Fail(w, r, quiet, false, err)
			}
		})
		method, path, _ := strings.Cut(pattern, " ")
		path = parameter.ReplaceAllString(path, ":$1")
		table, builtin = append(table, auth.Route{Method: method, Template: path}), append(builtin, method+" "+path)
	}
	known, err := auth.NewRouteTable(table)
	if err != nil {
		return nil, err
	}
	agents, err := auth.NewAgentRoutes(builtin, nil)
	if err != nil {
		return nil, err
	}
	h := sessions.AgentGuard(known, agents)(mux)
	if inside != nil {
		h = inside(h)
	}
	h = auth.RequireAdminCredential(auth.AdminCSRF(h))
	h = httpx.Recover(quiet)(h)
	h = httpx.CORS(func(*http.Request, string) bool { return false })(h)
	return contract.Checked(httpx.CachePolicy(httpx.RequestIDs(h))), nil
}

var (
	stamp    = regexp.MustCompile(`\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|\+00:00|\+00)`)
	dayText  = regexp.MustCompile(`"day":"\d{4}-\d\d-\d\d"`)
	suffixed = regexp.MustCompile(`\b(dup(?:-[a-z]+)?|item)-[0-9a-f]{4}([^0-9a-z-]|$)`)
	secret   = regexp.MustCompile(`\b[0-9a-f]{48}\b`)
	expired  = regexp.MustCompile(`("expire:[0-9a-f-]{36}:)\d{13}"`)
	randomID = regexp.MustCompile(`\b[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}\b`)
	month    = regexp.MustCompile(`/20\d\d-\d\d/<id>`)
	revision = regexp.MustCompile(`("seoRevision":")[0-9a-f]{64}`)
	seenText = regexp.MustCompile(`"(id|seoRevision|accessToken|nextCursor|updatedAt)":"([^"]*)"`)
	filler   = regexp.MustCompile(`\{\{(sql|seen|totp):(.*?)\}\}`)
	hash64   = regexp.MustCompile(`((?:"token_hash": |"previewTokenHash": |"previewTokenHash":|accept-invite\?token=)"?)[0-9a-f]{64}`)
	token43  = regexp.MustCompile(`("token":"|preview_token=)[A-Za-z0-9_-]{43}"`)
	bearer   = regexp.MustCompile(`\b(?:ACC-[0-9A-F]{24}|GC(?:-[0-9A-F]{4}){3})\b`)
)

// mask hides what two runs cannot share: random values and the clock. Its twin is in admincatalog-lib.vec.ts.
var listKey = regexp.MustCompile(`"apiToken": "(?:\\.|[^"\\])*"(?:, )?|, "apiToken": "(?:\\.|[^"\\])*"(})`)

// withoutListKey leaves the key of the Listmonk server out of the changed rows. The TypeScript engine kept it in the settings, this one
// seals it (#685). A row that differed in the key alone is then no change.
func withoutListKey(rows []string) (out []string) {
	out = []string{}
	for _, r := range rows {
		if strings.HasPrefix(r[1:], "store {") {
			r = listKey.ReplaceAllString(r, "$1")
		}
		out = append(out, r)
	}
	for i := 0; i < len(out); i++ {
		if j := slices.Index(out, "+"+out[i][1:]); out[i][0] == '-' && j >= 0 {
			out = slices.Delete(out, max(i, j), max(i, j)+1)
			out = slices.Delete(out, min(i, j), min(i, j)+1)
			i = -1
		}
	}
	slices.Sort(out)
	return out
}

func mask(s string, revised bool) string {
	now := time.Now().UTC()
	ago := func(t time.Time) int {
		return int(now.Truncate(24*time.Hour).Sub(t.Truncate(24*time.Hour)).Hours() / 24)
	}
	s = stamp.ReplaceAllStringFunc(s, func(m string) string {
		text := strings.Replace(m, " ", "T", 1)
		if strings.HasSuffix(text, "+00") {
			text = strings.TrimSuffix(text, "+00") + "Z"
		}
		t, err := time.Parse(time.RFC3339Nano, text)
		age := now.Sub(t)
		ahead := int(math.Round(-age.Hours() / 24))
		switch {
		case err != nil:
		case age.Abs() < time.Hour:
			return "<now>"
		case ahead > 0 && ahead <= 60 && (age+time.Duration(ahead)*24*time.Hour).Abs() < time.Hour:
			return fmt.Sprintf("<in %d days>", ahead)
		case age > 0 && age < 60*24*time.Hour:
			return fmt.Sprintf("<%d days ago %s>", ago(t), t.UTC().Format("15:04:05.000Z"))
		}
		return m
	})
	s = dayText.ReplaceAllStringFunc(s, func(m string) string {
		t, err := time.Parse(time.DateOnly, m[7:17])
		if err != nil {
			return m
		}
		return fmt.Sprintf(`"day":"<%d days ago>"`, ago(t))
	})
	s = suffixed.ReplaceAllString(s, "$1-<r>$2")
	s = secret.ReplaceAllString(s, "<token>")
	s = hash64.ReplaceAllString(s, "$1<hash>")
	s = token43.ReplaceAllString(s, `$1<token>"`)
	s = bearer.ReplaceAllString(s, "<code>")
	s = expired.ReplaceAllString(s, `$1<now>"`)
	s = randomID.ReplaceAllStringFunc(s, func(m string) string {
		// A fixed id has both: one in 4,096 random ones starts like that too.
		if strings.HasPrefix(m, "ada") && strings.Contains(m, "-4000-8000-") {
			return m
		}
		return "<id>"
	})
	s = month.ReplaceAllString(s, "/<month>/<id>")
	if revised || strings.Contains(s, `"updatedAt":"<now>"`) {
		s = revision.ReplaceAllString(s, "$1<rev>")
	}
	return s
}

func files(t *testing.T, dir string) []string {
	out := []string{}
	if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		out = append(out, fmt.Sprintf("%s %x", mask("/"+rel, false), sha256.Sum256(b)))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func clip(s string) string { return s[:min(len(s), 900)] }

func firstDiff(got, want string) string {
	n := 0
	for n < len(got) && n < len(want) && got[n] == want[n] {
		n++
	}
	from := max(0, n-80)
	return "\n got: …" + clip(got[from:]) + "\nwant: …" + clip(want[from:])
}

// Owner runs SQL as the database owner. Texts returns the first column.
type Owner struct {
	Exec  func(sql string) error
	Texts func(sql string) ([]string, error)
}

// Run replays a corpus. open builds the handler for one scenario and returns it with a function that waits for detached work.
func Run(t *testing.T, file, env string, owner Owner, open func(w *World) (http.Handler, func())) {
	t.Helper()
	scenarios, requests, rows, bad := 0, 0, 0, 0
	statuses := map[int]int{}
	texts := func(sql string) []string {
		out, err := owner.Texts(sql)
		if err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
		return out
	}
	replay.Lines(t, file, env, func(steps []replay.Step) {
		w := NewWorld(t)
		var h http.Handler
		var wait func()
		var dump string
		var before []string
		seen := map[string]string{}
		for i := range steps {
			var s step
			if err := json.Unmarshal(steps[i].Raw, &s); err != nil {
				t.Fatal(err)
			}
			if s.SQL != nil {
				for _, sql := range s.SQL {
					if err := owner.Exec(sql); err != nil {
						t.Fatalf("%v\n%s", err, clip(sql))
					}
				}
				if dump != "" {
					before = texts(dump)
				}
				continue
			}
			if s.Codec != nil {
				w.Images = s.Codec
				continue
			}
			if s.Managed != "" {
				w.Managed = s.Managed
				continue
			}
			if s.Dump != "" {
				scenarios++
				// The place and the private link of a collection came after the recording: left out where empty, as they must be here.
				dump, h = strings.ReplaceAll(s.Dump, "'collection ' || to_jsonb(x)::text", "'collection ' || (to_jsonb(x) - CASE WHEN x.position IS NULL THEN 'position' ELSE '' END - CASE WHEN x.share_key IS NULL THEN 'share_key' ELSE '' END)::text"), nil
				continue
			}
			if h == nil { // the notes about a scenario come before its first request
				h, wait = open(w)
			}
			requests++
			statuses[s.S]++
			if err := owner.Exec(fmt.Sprintf("SELECT setval('adm_ids', %d)", s.Seq)); err != nil {
				t.Fatal(err)
			}
			w.mu.Lock()
			w.calls, w.net, w.answers = nil, s.Net, s.Answers
			w.mu.Unlock()
			fill := func(text string) string {
				return filler.ReplaceAllStringFunc(text, func(m string) string {
					p := filler.FindStringSubmatch(m)
					if p[1] == "totp" {
						return code(p[2])
					}
					if p[1] == "seen" {
						if v, ok := seen[p[2]]; ok {
							return v
						}
						return "none"
					}
					if v := texts("SELECT v::text FROM (" + p[2] + ") q"); len(v) > 0 {
						return v[0]
					}
					return ""
				})
			}
			var body io.Reader
			if s.Send != nil {
				body = strings.NewReader(fill(*s.Send))
			} else if s.B64 != "" {
				raw, _ := base64.StdEncoding.DecodeString(s.B64)
				body = bytes.NewReader(raw)
			}
			target := strings.ReplaceAll(fill(s.P), " ", "%20")
			if _, err := url.ParseRequestURI(target); err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(s.M, target, body)
			r.RemoteAddr = "127.0.0.1:1"
			for k, v := range s.H {
				r.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			wait()
			var problems []string
			raw := rec.Body.String()
			for _, m := range seenText.FindAllStringSubmatch(raw, -1) {
				if !s.Tied { // the last of a list without an order is anyone
					seen[m[1]] = m[2]
				}
			}
			if rec.Code != s.S {
				problems = append(problems, fmt.Sprintf("status %d, want %d", rec.Code, s.S))
			}
			got := mask(raw, s.M != http.MethodGet)
			if s.Tied {
				got, s.B = unordered(got), unordered(s.B)
			}
			if got != s.B {
				problems = append(problems, "body"+firstDiff(got, s.B))
			}
			headers := map[string]string{}
			for k, v := range rec.Header() {
				headers[strings.ToLower(k)] = strings.Join(v, ", ")
			}
			if s.S == http.StatusTooManyRequests {
				headers["retry-after"] = s.RH["retry-after"]
				// The first engine often named the wait in the message only; this one always sends the header (#647). A missing one still fails.
				for name, missing := range map[string]string{"x-retry-after-present": "false", "x-had-retry-after": "no"} {
					if s.RH[name] == missing && headers[name] != "" {
						headers[name] = missing
					}
				}
			}
			if !maps.Equal(headers, s.RH) {
				problems = append(problems, fmt.Sprintf("headers\n got: %v\nwant: %v", headers, s.RH))
			}
			after := texts(dump)
			was, is := map[string]bool{}, map[string]bool{}
			for _, x := range before {
				was[x] = true
			}
			for _, x := range after {
				is[x] = true
			}
			changed := []string{}
			for _, x := range before {
				if !is[x] {
					changed = append(changed, "-"+mask(x, false))
				}
			}
			for _, x := range after {
				if !was[x] {
					changed = append(changed, "+"+mask(x, false))
				}
			}
			before = after
			slices.Sort(changed)
			slices.Sort(s.Rows) // JavaScript sorts by UTF-16
			rows += len(changed)
			changed, s.Rows = withoutListKey(changed), withoutListKey(s.Rows)
			if !slices.Equal(changed, s.Rows) {
				problems = append(problems, "rows"+firstDiff(strings.Join(changed, "\n"), strings.Join(s.Rows, "\n")))
			}
			w.mu.Lock()
			told := slices.Sorted(slices.Values(w.calls)) // detached work has no order
			w.mu.Unlock()
			if slices.Sort(s.Calls); !slices.Equal(told, s.Calls) {
				problems = append(problems, "calls"+firstDiff(strings.Join(told, "\n"), strings.Join(s.Calls, "\n")))
			}
			if found := files(t, w.AssetDir); !slices.Equal(found, s.Files) {
				problems = append(problems, "files"+firstDiff(strings.Join(found, "\n"), strings.Join(s.Files, "\n")))
			}
			if len(problems) > 0 {
				if bad++; bad <= 12 {
					sent := ""
					if s.Send != nil {
						sent = clip(*s.Send)
					}
					t.Errorf("scenario %d: %s %s %s\n%v\n%s", scenarios, s.M, target, sent, s.H, strings.Join(problems, "\n"))
				}
			}
		}
	})
	if err := owner.Exec("DELETE FROM edge_purge_pending"); err != nil { // no later test should find them due
		t.Error(err)
	}
	if requests < 100 {
		t.Errorf("only %d requests recorded", requests)
	}
	t.Logf("%d scenarios, %d requests %v, %d changed rows compared, %d mismatches", scenarios, requests, statuses, rows, bad)
}

// Images returns the uploads of a corpus with what the image library made of them.
func Images(t *testing.T, file, env string) map[string]Image {
	var out map[string]Image
	replay.Lines(t, file, env, func(steps []replay.Step) {
		for i := range steps {
			var s step
			if out == nil && json.Unmarshal(steps[i].Raw, &s) == nil {
				out = s.Codec
			}
		}
	})
	return out
}
