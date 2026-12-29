package replay

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/licensing"
)

// Owner runs SQL as the database owner, outside row-level security.
type Owner struct {
	Exec  func(sql string) error
	Texts func(sql string, args ...any) ([]string, error)
}

// Key is the synthetic key both engines sign the scenarios with.
func Key() (pem string, public ed25519.PublicKey) {
	seed := sha256.Sum256([]byte("sellright engine synthetic signing seed"))
	prefix, _ := hex.DecodeString("302e020100300506032b657004220420")
	return "-----BEGIN PRIVATE KEY-----\n" + base64.StdEncoding.EncodeToString(append(prefix, seed[:]...)) + "\n-----END PRIVATE KEY-----", ed25519.NewKeyFromSeed(seed[:]).Public().(ed25519.PublicKey)
}

type step struct {
	Method, Path, Peer string
	Body               *string
	Headers            map[string]string
	Keep               map[string]string
	Stripe             bool
	Tag, Text          string
	Status             int
	Out                map[string]string
}

type invocation struct {
	Fn   string
	In   json.RawMessage
	Keep map[string]string
}

type op struct {
	step
	Op, SQL, Name string
	On            bool
	Steps         []step
	Answers       []step
	Calls         []invocation
	Results       []json.RawMessage
	Mails         []map[string]string
	StripeCalls   []map[string]any
	Turnstile     []map[string]string
}

type scenario struct {
	Name, Store, Slug string
	Stores            []string
	Alike             []string // devices that compete for one seat: which of them wins is chance
	At                int64
	Seed              []string
	Ops               []op
	Rows              map[string][]any
}

// Test is one comparison run.
type Test struct {
	Path, Env string // the recorded file, and the variable that names another
	App       *App
	Owner     Owner
	Need      []string // tags the file must hold, so that a generator that stops covering something shows
	Public    ed25519.PublicKey
	Secret    string            // signs the Stripe events again: a recorded signature is too old
	Differs   map[string]string // scenarios this engine answers differently on purpose, and why. They must differ.
}

type run struct {
	*Test
	t      *testing.T
	s      scenario
	at     time.Time
	names  map[string]string // values this engine made up, by the scenario's names
	tokens [2]map[string]string
	bad    int
	quiet  int // differences of a scenario named in Differs
}

func (r *run) report(format string, args ...any) {
	if r.Differs[r.s.Name] != "" {
		r.quiet++
		return
	}
	if r.bad++; r.bad <= 12 {
		r.t.Errorf("%s: %s", r.s.Name, fmt.Sprintf(format, args...))
	}
}

// Run plays the file.
func (x Test) Run(t *testing.T) {
	t.Helper()
	path := x.Path
	if p := os.Getenv(x.Env); p != "" {
		path = p
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	var in io.Reader = file
	if strings.HasSuffix(path, ".gz") {
		if in, err = gzip.NewReader(file); err != nil {
			t.Fatal(err)
		}
	}
	lines := bufio.NewScanner(in)
	lines.Buffer(nil, 1<<27)
	seen := map[string]int{}
	r := &run{Test: &x, t: t}
	scenarios, requests, rows := 0, 0, 0
	for lines.Scan() {
		r.s, r.names = scenario{}, map[string]string{}
		d := json.NewDecoder(bytes.NewReader(lines.Bytes()))
		d.UseNumber()
		if err := d.Decode(&r.s); err != nil {
			t.Fatal(err)
		}
		scenarios++
		if err := x.Owner.Exec("TRUNCATE store, admin_user CASCADE"); err != nil {
			t.Fatal(err)
		}
		if err := x.App.reset(r.s.Store, r.s.Slug); err != nil {
			t.Fatal(err)
		}
		r.tokens = [2]map[string]string{{}, {}}
		r.at = time.Now()
		for _, sql := range r.s.Seed {
			if err := x.Owner.Exec(sql); err != nil {
				t.Fatalf("%s: %v\n%s", r.s.Name, err, sql)
			}
		}
		for i, o := range r.s.Ops {
			switch o.Op {
			case "sql":
				err = x.Owner.Exec(r.fill(o.SQL))
			case "rules":
				err = x.App.Rules(o.Name)
			case "failMail":
				x.App.failMail = o.On
				err = x.App.partner.tell(map[string]any{"op": "failMail", "on": o.On})
			case "http":
				requests++
				seen[o.Tag]++
				r.http(i, o)
			case "together":
				requests += len(o.Steps)
				for _, a := range o.Answers {
					seen["together "+a.Tag]++
				}
				r.together(i, o)
			case "call":
				requests += len(o.Calls)
				r.calls(i, o, seen)
			default:
				t.Fatalf("unknown step %q", o.Op)
			}
			if err != nil {
				t.Fatalf("%s, step %d: %v", r.s.Name, i, err)
			}
		}
		n, err := r.rows()
		if err != nil {
			t.Fatal(err)
		}
		rows += n
		if why := x.Differs[r.s.Name]; why != "" && r.quiet == 0 && path == x.Path {
			t.Errorf("%s no longer differs: %s", r.s.Name, why)
		}
		r.quiet = 0
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	for _, k := range x.Need {
		if seen[k] == 0 {
			t.Errorf("the corpus holds no %q", k)
		}
	}
	if p := x.App.partner; p != nil {
		t.Logf("%d of the steps were answered by the TypeScript engine on the same database", p.steps.Load())
	}
	t.Logf("%d scenarios, %d requests, %d rows compared, %d mismatches", scenarios, requests, rows, r.bad)
}

var placeholder = regexp.MustCompile(`\{\{([\w.]+)\}\}`)

func (r *run) fill(s string) string {
	return placeholder.ReplaceAllStringFunc(s, func(m string) string {
		if v, ok := r.names[m[2:len(m)-2]]; ok {
			return v
		}
		return "none"
	})
}

func (r *run) keep(from any, want map[string]string) {
	for name, path := range want {
		v := from
		for _, k := range strings.Split(path, ".") {
			m, _ := v.(map[string]any)
			v = m[k]
		}
		if s, ok := v.(string); ok {
			r.names[name] = s
		}
	}
}

func decode(text string) any {
	d := json.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return nil
	}
	return v
}

// token notes an activation token of one side, so that its hash in a row is known to be its hash.
func (r *run) token(side int, v any) {
	if m, ok := v.(map[string]any); ok {
		if s, ok := m["activationToken"].(string); ok {
			sum := sha256.Sum256([]byte(s))
			r.tokens[side][hex.EncodeToString(sum[:])] = "<the hash of a token it answered with>"
		}
	}
}

func (r *run) serve(s step, id string, alone bool) *httptest.ResponseRecorder {
	if r.App.partner.takes() {
		filled := s
		filled.Path, filled.Headers = r.fill(s.Path), map[string]string{}
		if s.Body != nil {
			body := r.fill(*s.Body)
			filled.Body = &body
		}
		for k, v := range s.Headers {
			filled.Headers[k] = r.fill(v)
		}
		w, err := r.App.partner.serve(r.App, filled, id, alone)
		if err != nil {
			panic(err)
		}
		return w
	}
	var in io.Reader
	body := ""
	if s.Body != nil {
		body = r.fill(*s.Body)
		in = strings.NewReader(body)
	}
	target := "http://shop.invalid" + strings.NewReplacer(`"`, "%22", "[", "%5B", "]", "%5D", "{", "%7B", "}", "%7D", " ", "%20", "%zz", "%25zz").Replace(r.fill(s.Path))
	q := httptest.NewRequest(s.Method, target, in)
	q.RemoteAddr = "127.0.0.1:1"
	if s.Peer != "" {
		q.RemoteAddr = s.Peer + ":1"
	}
	h := map[string]string{"x-store-slug": r.s.Slug, "x-request-id": id}
	if s.Body != nil {
		h["content-type"] = "application/json"
	}
	for k, v := range s.Headers {
		h[k] = r.fill(v)
	}
	for k, v := range h {
		if v == "-" {
			continue
		}
		wire := make([]byte, 0, len(v))
		for _, c := range v { // a header goes over the wire as Latin-1
			wire = append(wire, byte(c))
		}
		q.Header.Set(k, string(wire))
	}
	if s.Stripe {
		at := strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, []byte(r.Secret))
		mac.Write([]byte(at + "." + body))
		q.Header.Set("Stripe-Signature", "t="+at+",v1="+hex.EncodeToString(mac.Sum(nil)))
	}
	w := httptest.NewRecorder()
	r.App.handler.ServeHTTP(w, q)
	return w
}

func (r *run) sideEffects(i int, o op) {
	got, want := r.App.take(), effectsSeen{Mails: o.Mails, Stripe: o.StripeCalls, Turnstile: o.Turnstile}
	a, b := make([]string, 3), make([]string, 3)
	for k, v := range []any{got.Mails, got.Stripe, got.Turnstile} {
		a[k] = r.text(encode(v), r.at)
	}
	for k, v := range []any{want.Mails, want.Stripe, want.Turnstile} {
		b[k] = r.text(encode(v), time.UnixMilli(r.s.At))
	}
	for k, name := range []string{"mails", "Stripe calls", "Turnstile checks"} {
		if a[k] != b[k] && !(a[k] == "null" && b[k] == "[]") {
			g, w := excerpt(a[k], b[k])
			r.report("step %d, %s\n got: %s\nwant: %s", i, name, g, w)
		}
	}
}

var (
	keyShape = regexp.MustCompile(`SR-[A-Z]+-[0-9A-F]{32}`)
	wholeKey = regexp.MustCompile(`"licenseKey":"(?:[^"\\]|\\.)*",`)
	keyEnd   = regexp.MustCompile(`"licenseKeyEnd":"(?:[^"\\]|\\.)*",`)
)

func (r *run) http(i int, o op) {
	w := r.serve(o.step, fmt.Sprintf("r-%d", i), true)
	text := strings.ToValidUTF8(w.Body.String(), "\uFFFD") // as the recorder reads a body
	answer := decode(text)
	r.token(0, answer)
	r.token(1, decode(o.Text))
	from, _ := answer.(map[string]any)
	if from == nil {
		from = map[string]any{}
	}
	r.App.mu.Lock()
	if m := r.App.effects.Mails; len(m) > 0 {
		from["mail"] = map[string]any{"key": keyShape.FindString(m[0]["text"])}
	}
	r.App.mu.Unlock()
	r.keep(from, o.Keep)
	recorded := o.Text
	if o.Method == "GET" && strings.HasPrefix(o.Path, "/v1/admin/licenses") { // the TypeScript engine listed whole keys
		text, recorded = keyEnd.ReplaceAllString(text, ""), wholeKey.ReplaceAllString(recorded, "")
	}
	got, want := r.text(text, r.at), r.text(recorded, time.UnixMilli(r.s.At))
	if w.Code != o.Status || got != want {
		g, x := excerpt(got, want)
		r.report("step %d %s\n%.400s\n got: %d %s\nwant: %d %s", i, o.Tag, deref(o.Body), w.Code, g, o.Status, x)
	}
	for _, h := range []string{"content-type", "cache-control", "retry-after", "x-request-id", "location", "content-length", "content-disposition"} {
		g, x := w.Header().Get(h), o.Out[h]
		if h == "content-length" && o.Out["content-disposition"] == "" {
			continue // the server writes it; the recorder of neither engine does
		}
		if h == "retry-after" && g != "" && x != "" { // seconds that depend on when the run started
			continue
		}
		if g != x {
			r.report("step %d %s: %s %q, want %q", i, o.Tag, h, g, x)
		}
	}
	r.sideEffects(i, o)
}

func deref(s *string) string {
	if s == nil {
		return "(no body)"
	}
	return *s
}

func (r *run) together(i int, o op) {
	got, want := make([]string, len(o.Steps)), make([]string, len(o.Answers))
	var wg sync.WaitGroup
	texts := make([]string, len(o.Steps))
	for k, s := range o.Steps {
		wg.Go(func() {
			w := r.serve(s, "p", false)
			texts[k] = w.Body.String()
			got[k] = fmt.Sprintf("%d %s", w.Code, requestID.ReplaceAllString(r.text(texts[k], r.at), ""))
		})
	}
	wg.Wait()
	if p := r.App.partner; p != nil {
		var e sideEffects
		if err := p.ask(map[string]any{"op": "effects"}, &e); err != nil {
			panic(err)
		}
		r.App.add(e)
	}
	for k, a := range o.Answers {
		r.token(1, decode(a.Text))
		r.token(0, decode(texts[k]))
		want[k] = fmt.Sprintf("%d %s", a.Status, requestID.ReplaceAllString(r.text(a.Text, time.UnixMilli(r.s.At)), ""))
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		r.report("step %d, %d at once\n got: %s\nwant: %s", i, len(o.Steps), strings.Join(got, "\n      "), strings.Join(want, "\n      "))
	}
	r.sideEffects(i, o)
}

var requestID = regexp.MustCompile(`,"requestId":"p[^"]*"`)

func (r *run) calls(i int, o op, seen map[string]int) {
	got, want, raw := make([]string, len(o.Calls)), make([]string, len(o.Calls)), make([]string, len(o.Calls))
	var wg sync.WaitGroup
	for k, c := range o.Calls {
		in := json.RawMessage(r.fill(string(c.In)))
		wg.Go(func() {
			v, err := r.App.Call(r.s.Store, c.Fn, in)
			if err != nil {
				v = err.Error()
			}
			raw[k] = encode(v)
		})
	}
	wg.Wait()
	for k, c := range o.Calls {
		mine, theirs := decode(raw[k]), decode(string(o.Results[k]))
		r.token(0, mine)
		r.token(1, theirs)
		r.keep(mine, c.Keep)
		for side, v := range []any{mine, theirs} {
			m, _ := v.(map[string]any)
			if side == 1 {
				kind, _ := m["kind"].(string)
				seen["call "+c.Fn+" "+kind]++
			}
			if lease, ok := m["lease"].(map[string]any); ok {
				var l licensing.Lease
				if json.Unmarshal([]byte(encode(lease)), &l) != nil || !licensing.VerifyLease(l, r.Public) {
					r.report("step %d: the signature of a lease (side %d) does not verify", i, side)
				}
				lease["signature"] = "<verified>"
			}
		}
		got[k], want[k] = r.text(encode(mine), r.at), r.text(encode(theirs), time.UnixMilli(r.s.At))
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		r.report("step %d, call %s %s\n got: %s\nwant: %s", i, o.Calls[0].Fn, o.Calls[0].In, strings.Join(got, "\n      "), strings.Join(want, "\n      "))
	}
}

var (
	uuid      = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	seeded    = regexp.MustCompile(`-4000-8000-0`)
	timestamp = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)`)
	signed    = regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]{86}`)
	activated = regexp.MustCompile(`sr_act_[A-Za-z0-9_-]{43}`)
	signature = regexp.MustCompile(`sig=[A-Za-z0-9_-]{43}`)
	random    = regexp.MustCompile(`token=[A-Za-z0-9_-]{43}`)
	seconds   = regexp.MustCompile(`in \d+s`)
	epoch     = regexp.MustCompile(`\b\d{10}\b`)
	longDate  = regexp.MustCompile(`(?:January|February|March|April|May|June|July|August|September|October|November|December) \d{1,2}, \d{4}`)
)

// text replaces what a run makes up by itself: times near it become minutes from its start, signed tokens their verified
// contents, ids and secrets a word.
func (r *run) text(s string, start time.Time) string {
	s = signed.ReplaceAllStringFunc(s, func(m string) string {
		payload, ok := licensing.VerifyToken(m, r.Public)
		if !ok {
			return "<a token that does not verify>"
		}
		return "<token " + strings.ReplaceAll(string(payload), `"`, "'") + ">"
	})
	s = r.alike(clock(s, start))
	s = uuid.ReplaceAllStringFunc(s, func(u string) string {
		if seeded.MatchString(u) {
			return u
		}
		return "<id>"
	})
	s = activated.ReplaceAllString(s, "<activation token>")
	s = random.ReplaceAllString(s, "token=<secret>")
	s = signature.ReplaceAllString(s, "sig=<signature>")
	s = keyShape.ReplaceAllString(s, "<new key>")
	return seconds.ReplaceAllString(s, "in <n>s")
}

func (r *run) alike(s string) string {
	for _, d := range r.s.Alike {
		s = strings.ReplaceAll(s, d, "<one of the devices>")
	}
	return s
}

// clock turns times near the run into minutes from its start. Seeded times are all further away than that.
func clock(s string, start time.Time) string {
	near := func(t time.Time) (string, bool) {
		d := t.Sub(start)
		return fmt.Sprintf("<%+dm>", int64(math.Round(d.Minutes()))), d > -30*24*time.Hour && d < 800*24*time.Hour
	}
	s = timestamp.ReplaceAllStringFunc(s, func(m string) string {
		t, err := time.Parse(time.RFC3339, m)
		if err != nil {
			return m
		}
		if text, ok := near(t); ok {
			return text
		}
		return t.UTC().Format(time.RFC3339Nano)
	})
	s = epoch.ReplaceAllStringFunc(s, func(m string) string {
		n, _ := strconv.ParseInt(m, 10, 64)
		if text, ok := near(time.Unix(n, 0)); ok {
			return text
		}
		return m
	})
	return longDate.ReplaceAllStringFunc(s, func(m string) string {
		if t, err := time.Parse("January 2, 2006", m); err == nil && start.Sub(t).Abs() < 49*time.Hour {
			return "<today>"
		}
		return m
	})
}

// numbers writes numbers as JavaScript does.
func numbers(v any) any {
	switch v := v.(type) {
	case json.Number:
		if f, err := v.Float64(); err == nil {
			return json.Number(jsval.Number(f))
		}
	case []any:
		for i := range v {
			v[i] = numbers(v[i])
		}
	case map[string]any:
		for k := range v {
			v[k] = numbers(v[k])
		}
	}
	return v
}

func encode(v any) string {
	v = numbers(v)
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		panic(err)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// rows compares everything that is stored under the scenario's stores.
func (r *run) rows() (int, error) {
	stored := map[string][]any{}
	names, err := r.Owner.Texts(`SELECT c.table_name::text FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
		WHERE c.table_schema = 'public' AND c.column_name = 'store_id' AND t.table_type = 'BASE TABLE' ORDER BY 1`)
	if err != nil {
		return 0, err
	}
	for _, table := range names {
		rows, err := r.Owner.Texts(`SELECT to_jsonb(x)::text FROM "`+table+`" x WHERE store_id::text = ANY($1)`, r.s.Stores)
		if err != nil {
			return 0, err
		}
		for _, x := range rows {
			stored[table] = append(stored[table], decode(x))
		}
	}
	want, got := r.normalize(1, r.s.Rows, time.UnixMilli(r.s.At)), r.normalize(0, stored, r.at)
	n := 0
	for _, table := range names {
		w, g := want[table], got[table]
		n += len(w)
		if slices.Equal(w, g) {
			continue
		}
		extra, missing := only(g, w), only(w, g)
		if len(extra) > 0 && len(missing) > 0 {
			extra[0], missing[0] = excerpt(extra[0], missing[0])
			extra, missing = extra[:1], missing[:1]
		}
		r.report("table %s (%d rows, want %d)\n got: %.1200s\nwant: %.1200s", table, len(g), len(w), strings.Join(extra, "\n      "), strings.Join(missing, "\n      "))
	}
	return n, nil
}

// normalize gives every id a run made up a name derived from its row's content, following references a few rounds, so
// that the rows of two runs compare as text.
func (r *run) normalize(side int, all map[string][]any, start time.Time) map[string][]string {
	plain := map[string][]string{}
	ids := map[string][]string{}
	for table, rows := range all {
		for _, x := range rows {
			m, _ := x.(map[string]any)
			if h, ok := m["activation_token_hash"].(string); ok && len(h) == 64 {
				if m["activation_token_hash"] = r.tokens[side][h]; m["activation_token_hash"] == "" {
					m["activation_token_hash"] = "<the hash of an unknown token>"
				}
			}
			if h, ok := m["token_hash"].(string); ok && len(h) == 64 && table != "session" {
				m["token_hash"] = "<random>"
			}
			for _, k := range []string{"claim_token", "error"} {
				if s, ok := m[k].(string); ok && k == "claim_token" && s != "" {
					m[k] = "<random>"
				}
			}
			if p, ok := m["payload"].(map[string]any); ok && table == "email_outbox" && m["kind"] == "points_earned" {
				clear(p) // its renderer is not ported
			} else if table == "email_outbox" && m["kind"] == "points_earned" {
				m["payload"] = map[string]any{}
			}
			id, _ := m["id"].(string)
			if seeded.MatchString(id) || !uuid.MatchString(id) {
				id = ""
			}
			s := r.alike(clock(encode(m), start))
			s = keyShape.ReplaceAllString(random.ReplaceAllString(s, "token=<secret>"), "<new key>")
			plain[table], ids[table] = append(plain[table], s), append(ids[table], id)
		}
	}
	names := map[string]string{}
	rename := func(s, self string) string {
		return uuid.ReplaceAllStringFunc(s, func(u string) string {
			switch {
			case seeded.MatchString(u):
				return u
			case u == self:
				return "<self>"
			case names[u] != "":
				return names[u]
			}
			return "<id>"
		})
	}
	for range 4 {
		next := map[string]string{}
		for table, rows := range plain {
			for i, s := range rows {
				if id := ids[table][i]; id != "" {
					next[id] = fmt.Sprintf("<%s %x>", table, sha256.Sum256([]byte(rename(s, id))))[:len(table)+12] + ">"
				}
			}
		}
		names = next
	}
	out := map[string][]string{}
	for table, rows := range plain {
		for i, s := range rows {
			out[table] = append(out[table], rename(s, ids[table][i]))
		}
		slices.Sort(out[table])
	}
	return out
}

func only(a, b []string) []string {
	return slices.DeleteFunc(slices.Clone(a), func(s string) bool { return slices.Contains(b, s) })
}

// excerpt cuts two texts down to the part around their first difference.
func excerpt(a, b string) (string, string) {
	at := 0
	for at < len(a) && at < len(b) && a[at] == b[at] {
		at++
	}
	cut := func(s string) string { return s[max(0, at-160):min(len(s), at+260)] }
	return cut(a), cut(b)
}
