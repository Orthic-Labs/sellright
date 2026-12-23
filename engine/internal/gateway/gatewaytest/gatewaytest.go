// Package gatewaytest replays the provider scripts recorded from the TypeScript clients: a loopback provider that
// gives the scripted replies, faults included, and records what was sent. Only tests import it.
package gatewaytest

import (
	"bufio"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
)

// Reply bodies hold one character per byte, so a corpus can carry invalid UTF-8.
type Reply struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
	Pad     []any             `json:"pad"`
	Fault   string            `json:"fault"` // drop, stall, partial or stallbody
}

// Patience is the deadline a client under test needs for these replies: short when one of them never finishes, because that
// row waits for it, and long otherwise, so a busy machine cannot turn an answer into a timeout.
func Patience(replies []Reply) time.Duration {
	for _, r := range replies {
		if strings.HasPrefix(r.Fault, "stall") {
			return 500 * time.Millisecond
		}
	}
	return 30 * time.Second
}

type Request struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

type Row struct {
	Kind     string          `json:"kind"`
	In       json.RawMessage `json:"in"`
	Out      json.RawMessage `json:"out"`
	Error    *string         `json:"error"`
	Replies  []Reply         `json:"replies"`
	Requests []Request       `json:"requests"`
	Event    []*string       `json:"event"`
	Shape    string          `json:"shape"`
	// NotConfigured is whether a failed account lookup was the source's typed "not configured" error.
	NotConfigured bool `json:"notConfigured"`
}

// Rows reads testdata/<file>, or the same file under ENGINE_GATEWAY_CORPUS for a larger generated run.
func Rows(t *testing.T, file string) []Row {
	t.Helper()
	dir := os.Getenv("ENGINE_GATEWAY_CORPUS")
	if dir == "" {
		dir = "testdata"
	}
	f, err := os.Open(dir + "/" + file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<24)
	var out []Row
	for sc.Scan() {
		var r Row
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if sc.Err() != nil || len(out) == 0 {
		t.Fatalf("reading %s: %v, %d rows", file, sc.Err(), len(out))
	}
	return out
}

// Bytes turns a one-character-per-byte string into bytes.
func Bytes(s string) []byte {
	b := make([]byte, 0, len(s))
	for _, r := range s {
		b = append(b, byte(r))
	}
	return b
}

func latin1(b []byte) string {
	r := make([]rune, len(b))
	for i, c := range b {
		r[i] = rune(c)
	}
	return string(r)
}

type Server struct {
	http *httptest.Server
	mu   sync.Mutex
	todo []Reply
	seen []Request
}

func NewServer(t *testing.T) *Server {
	s := &Server{}
	s.http = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(func() { s.http.CloseClientConnections(); s.http.Close() })
	return s
}

func (s *Server) Endpoint() gateway.TestEndpoint {
	return gateway.TestEndpoint{Env: "test", BaseURL: s.http.URL}
}

// Script sets the replies for the next calls and forgets earlier requests.
func (s *Server) Script(replies []Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.todo, s.seen = slices.Clone(replies), nil
}

func (s *Server) Seen() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seen
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	h := map[string]string{}
	for k, v := range r.Header {
		h[strings.ToLower(k)] = strings.Join(v, ", ")
	}
	if r.Method == http.MethodPost {
		h["content-length"] = strconv.FormatInt(r.ContentLength, 10)
	}
	if len(r.TransferEncoding) > 0 {
		h["transfer-encoding"] = strings.Join(r.TransferEncoding, ", ")
	}
	s.mu.Lock()
	s.seen = append(s.seen, Request{r.Method, r.RequestURI, h, latin1(body)})
	reply := Reply{Status: 599, Body: "unscripted"}
	if len(s.todo) > 0 {
		reply, s.todo = s.todo[0], s.todo[1:]
	}
	s.mu.Unlock()
	out := Bytes(reply.Body)
	if len(reply.Pad) == 2 {
		out = append(out, strings.Repeat(reply.Pad[0].(string), int(reply.Pad[1].(float64)))...)
	}
	switch reply.Fault {
	case "drop":
		panic(http.ErrAbortHandler)
	case "stall":
		<-r.Context().Done()
		return
	}
	for k, v := range reply.Headers {
		w.Header().Set(k, v)
	}
	if reply.Status == 0 {
		reply.Status = 200
	}
	n := len(out)
	if reply.Fault != "" {
		n += 50
	}
	if reply.Status != 204 {
		w.Header().Set("Content-Length", strconv.Itoa(n))
	}
	w.WriteHeader(reply.Status)
	_, _ = w.Write(out)
	if reply.Fault != "" {
		_ = http.NewResponseController(w).Flush()
		if reply.Fault == "stallbody" {
			<-r.Context().Done()
		} else {
			time.Sleep(20 * time.Millisecond)
		}
		panic(http.ErrAbortHandler)
	}
}

// Report counts rows and prints the first mismatches.
type Report struct {
	T    *testing.T
	Rows map[string]int
	Bad  int
}

func NewReport(t *testing.T) *Report { return &Report{T: t, Rows: map[string]int{}} }

func (r *Report) Mismatch(row Row, got string) {
	if r.Bad++; r.Bad <= 10 {
		in := string(row.In)
		replies, _ := json.Marshal(row.Replies)
		want := string(row.Out)
		if row.Error != nil {
			want = "error " + *row.Error
		}
		r.T.Errorf("%s\n in:      %.700s\n replies: %.1500s\n want:    %.700s\n got:     %.1200s", row.Kind, in, replies, want, got)
	}
}

// Done fails when a kind the test is meant to cover is missing.
func (r *Report) Done(kinds ...string) {
	for _, k := range kinds {
		if r.Rows[k] == 0 {
			r.T.Errorf("the corpus holds no %s row", k)
		}
	}
	r.T.Logf("%v, %d mismatches", r.Rows, r.Bad)
}

// Flat is an outcome as the oracle writes it: metadata as its exact JSON text.
type Flat struct {
	State        gateway.State `json:"state"`
	ProviderRef  *string       `json:"providerRef"`
	ErrorMessage *string       `json:"errorMessage"`
	Metadata     *string       `json:"metadata"`
	Observed     *string       `json:"observed,omitempty"`
}

func Flatten(r gateway.PaymentResult) Flat {
	f := Flat{State: r.State, ProviderRef: r.ProviderRef, ErrorMessage: r.ErrorMessage}
	if r.Metadata != nil {
		f.Metadata = gateway.Ptr(string(r.Metadata))
	}
	return f
}

func FlattenRefund(r gateway.RefundResult) Flat {
	return Flat{State: r.State, ProviderRef: r.ProviderRef, ErrorMessage: r.ErrorMessage}
}

// JSON is v as text, for comparison and messages.
func JSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// SameJSON compares two JSON texts by value.
func SameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	norm := func(s string) string {
		var v any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			t.Fatalf("%v in %s", err, s)
		}
		return JSON(t, v)
	}
	return norm(a) == norm(b)
}

// DiffRequests compares what was sent with what the source sent. ignore names headers that differ on purpose.
func DiffRequests(want, got []Request, normalize func(string) string, ignore ...string) string {
	if len(want) != len(got) {
		return "sent " + strconv.Itoa(len(got)) + " requests, want " + strconv.Itoa(len(want))
	}
	for i := range want {
		w, g := want[i], got[i]
		if w.Method != g.Method || w.URL != g.URL || w.Body != g.Body {
			return "request line or body differs\n got  " + g.Method + " " + g.URL + " " + g.Body + "\n want " + w.Method + " " + w.URL + " " + w.Body
		}
		keys := map[string]bool{}
		for k := range w.Headers {
			keys[k] = true
		}
		for k := range g.Headers {
			keys[k] = true
		}
		for _, k := range slices.Sorted(maps.Keys(keys)) {
			if slices.Contains(ignore, k) || k == "accept-encoding" || k == "connection" {
				continue
			}
			wv, wok := w.Headers[k]
			gv, gok := g.Headers[k]
			if normalize != nil {
				wv, gv = normalize(wv), normalize(gv)
			}
			if wok != gok || wv != gv {
				return "header " + k + ": got " + gv + ", want " + wv
			}
		}
	}
	return ""
}
