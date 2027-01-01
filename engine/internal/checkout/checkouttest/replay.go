package checkouttest

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Owner runs SQL as the database owner, outside row-level security.
type Owner struct {
	Exec  func(sql string) error
	Texts func(sql string, args ...any) ([]string, error)
}

type op struct {
	Op, SQL, Tag, Method, Path, Peer, Text string
	Body                                   *string
	Headers                                map[string]string
	Out                                    json.RawMessage // the headers of an answer, or the value of a facts step
	Policies                               []Script
	Status                                 int
	Published, Reconciled                  []string
}

type scenario struct {
	Name, Store string
	At          int64
	Seed        []string
	Ops         []op
	Rows        map[string][]any
}

// Replay sends every recorded request to an App and compares the status, the headers, the body and, at the end of each
// scenario, every row of every table. need lists the tags ("POST checkout 200 ") the file must hold, so that a
// generator that stops covering something shows. facts answers the steps that call a function instead of a route.
func Replay(t *testing.T, path, env string, app *App, owner Owner, need []string, facts func(store string) (any, error)) {
	t.Helper()
	if p := os.Getenv(env); p != "" {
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
	scenarios, requests, rows, bad := 0, 0, 0, 0
	report := func(format string, args ...any) {
		if bad++; bad <= 8 {
			t.Errorf(format, args...)
		}
	}
	for lines.Scan() {
		var s scenario
		d := json.NewDecoder(bytes.NewReader(lines.Bytes()))
		d.UseNumber()
		if err := d.Decode(&s); err != nil {
			t.Fatal(err)
		}
		scenarios++
		if err := app.Use(); err != nil {
			t.Fatal(err)
		}
		at := time.Now()
		for _, sql := range s.Seed {
			if err := owner.Exec(sql); err != nil {
				t.Fatalf("%s: %v\n%s", s.Name, err, sql)
			}
		}
		var made [][2]string
		for i, o := range s.Ops {
			switch o.Op {
			case "sql":
				if err := owner.Exec(o.SQL); err != nil {
					t.Fatalf("%s: %v\n%s", s.Name, err, o.SQL)
				}
				continue
			case "facts":
				seen[o.Op]++
				v, err := facts(s.Store)
				if err != nil {
					t.Fatalf("%s: %v", s.Name, err)
				}
				var want any
				d := json.NewDecoder(bytes.NewReader(o.Out))
				d.UseNumber()
				if err := d.Decode(&want); err != nil {
					t.Fatal(err)
				}
				if g, w := encode(plain(v)), encode(want); g != w {
					g, w = excerpt(g, w)
					report("%s, step %d facts\n got: %s\nwant: %s", s.Name, i, g, w)
				}
				continue
			case "policies":
				if err := app.Use(o.Policies...); err != nil {
					t.Fatal(err)
				}
				continue
			}
			requests++
			seen[o.Tag]++
			app.Published, app.Reconciled = []string{}, []string{}
			w := app.Serve(Request{Method: o.Method, Path: fill(o.Path, made), Peer: o.Peer, Body: o.Body, Headers: o.Headers})
			text := w.Body.String()
			var order struct{ Code, ReceiptToken string }
			if o.Method == "POST" && w.Code == 200 && json.Unmarshal([]byte(text), &order) == nil && !slices.ContainsFunc(made, func(m [2]string) bool { return m[0] == order.Code }) {
				made = append(made, [2]string{order.Code, order.ReceiptToken})
			}
			got, want := answer(sortLines(text), at), answer(sortLines(o.Text), time.UnixMilli(s.At))
			switch {
			case w.Code != o.Status || got != want:
				a, b := excerpt(got, want)
				report("%s, step %d %s\n%.500s\n got: %d %s\nwant: %d %s", s.Name, i, o.Tag, deref(o.Body), w.Code, a, o.Status, b)
			case !slices.Equal(app.Published, o.Published):
				report("%s, step %d %s: announced %q, want %q", s.Name, i, o.Tag, app.Published, o.Published)
			case len(app.Reconciled) != len(o.Reconciled):
				report("%s, step %d %s: %d orders reconciled, want %d", s.Name, i, o.Tag, len(app.Reconciled), len(o.Reconciled))
			}
			var headers map[string]string
			if err := json.Unmarshal(o.Out, &headers); err != nil {
				t.Fatal(err)
			}
			if w.Code == http.StatusTooManyRequests { // the first engine named the wait in the message only (#647)
				if w.Header().Get("Retry-After") == "" {
					report("%s, step %d %s: no Retry-After", s.Name, i, o.Tag)
				}
				w.Header().Del("Retry-After")
			}
			for _, h := range []string{"content-type", "cache-control", "retry-after", "x-request-id"} {
				if w.Header().Get(h) != headers[h] {
					report("%s, step %d %s: %s %q, want %q", s.Name, i, o.Tag, h, w.Header().Get(h), headers[h])
				}
			}
		}
		stored, err := dump(owner, s.Store)
		if err != nil {
			t.Fatal(err)
		}
		want, got := normalize(s.Rows, time.UnixMilli(s.At)), normalize(stored, at)
		for _, table := range tables(want, got) {
			w, g := want[table], got[table]
			rows += len(w)
			if slices.Equal(w, g) {
				continue
			}
			extra, missing := only(g, w), only(w, g)
			if len(extra) > 0 && len(missing) > 0 {
				extra[0], missing[0] = excerpt(extra[0], missing[0])
				extra, missing = extra[:1], missing[:1]
			}
			report("%s, table %s (%d rows, want %d)\n got: %.1500s\nwant: %.1500s", s.Name, table, len(g), len(w), strings.Join(extra, "\n      "), strings.Join(missing, "\n      "))
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	for _, k := range need {
		if seen[k] == 0 {
			t.Errorf("the corpus holds no %q", k)
		}
	}
	t.Logf("%d scenarios, %d requests, %d rows compared, %d mismatches", scenarios, requests, rows, bad)
}

// plain is v as decoded JSON.
func plain(v any) (out any) {
	b, err := json.Marshal(v)
	if err == nil {
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		err = d.Decode(&out)
	}
	if err != nil {
		panic(err)
	}
	return out
}

func deref(s *string) string {
	if s == nil {
		return "(no body)"
	}
	return *s
}

var placeholder = regexp.MustCompile(`\{(code|rt):(\d+)\}`)

func fill(path string, made [][2]string) string {
	return placeholder.ReplaceAllStringFunc(path, func(s string) string {
		m := placeholder.FindStringSubmatch(s)
		i, _ := strconv.Atoi(m[2])
		switch {
		case i >= len(made):
			return "none"
		case m[1] == "code":
			return made[i][0]
		}
		return made[i][1]
	})
}

var (
	uuid      = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	seeded    = regexp.MustCompile(`-4000-8000-0000`)
	timestamp = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)`)
	random    = regexp.MustCompile(`(^|[^A-Za-z0-9_-])[A-Za-z0-9_-]{43}($|[^A-Za-z0-9_-])`)
	licence   = regexp.MustCompile(`SR-([A-Z]+)-[0-9A-F]{32}`)
	seconds   = regexp.MustCompile(`in \d+s"`)
	longDate  = regexp.MustCompile(`(?:January|February|March|April|May|June|July|August|September|October|November|December) \d{1,2}, \d{4}`)
	epoch     = regexp.MustCompile(`\b\d{10}\b`)
	row       = regexp.MustCompile(`(?s)<tr>\n<td style="padding:14px 12px 14px 0.*?</tr>`)
)

// clock replaces what a run makes up by itself: times near it become minutes from its start, and secrets a word.
func clock(s string, start time.Time) string {
	near := func(t time.Time) (string, bool) {
		d := t.Sub(start)
		return fmt.Sprintf("<%+dm>", int64(math.Round(d.Minutes()))), d > -48*time.Hour && d < 800*24*time.Hour
	}
	s = timestamp.ReplaceAllStringFunc(s, func(m string) string {
		t, err := time.Parse(time.RFC3339, m)
		if err != nil {
			return m
		}
		if text, ok := near(t); ok && !t.Equal(t.Truncate(24*time.Hour)) { // midnight is a seeded date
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
	s = longDate.ReplaceAllStringFunc(s, func(m string) string {
		if t, err := time.Parse("January 2, 2006", m); err == nil && start.Sub(t).Abs() < 49*time.Hour {
			return "<today>"
		}
		return m
	})
	return licence.ReplaceAllString(random.ReplaceAllString(s, "$1<secret>$2"), "SR-$1-<key>")
}

// sortLines puts an order's lines in one order. Neither engine asks for one, so they come as the rows lie on disk, which
// differs between two runs of the same engine.
func sortLines(text string) string {
	var o struct {
		ContactEmail json.RawMessage // only an order read has it
		Lines        json.RawMessage
	}
	var lines []json.RawMessage
	if json.Unmarshal([]byte(text), &o) != nil || o.ContactEmail == nil || json.Unmarshal(o.Lines, &lines) != nil {
		return text
	}
	slices.SortFunc(lines, func(a, b json.RawMessage) int { return bytes.Compare(a, b) })
	return strings.Replace(text, string(o.Lines), "["+string(bytes.Join(raw(lines), []byte(",")))+"]", 1)
}

func raw(in []json.RawMessage) (out [][]byte) {
	for _, r := range in {
		out = append(out, r)
	}
	return out
}

func answer(text string, start time.Time) string {
	// A JSON body's strings are compared byte by byte: only the made-up parts change.
	return seconds.ReplaceAllString(clock(text, start), `in Ns"`)
}

func encode(v any) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		panic(err)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// rename applies f to every string of v. An object keyed by ids becomes a sorted list of pairs: before the ids have
// names of their own, two keys can read the same.
func rename(v any, f func(string) string) any {
	switch v := v.(type) {
	case string:
		return f(v)
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = rename(x, f)
		}
		return out
	case map[string]any:
		out, pairs, keyed := make(map[string]any, len(v)), []any{}, false
		for k, x := range v {
			key, value := f(k), rename(x, f)
			out[key], keyed = value, keyed || uuid.MatchString(k)
			pairs = append(pairs, []any{key, value})
		}
		if keyed {
			slices.SortFunc(pairs, func(a, b any) int { return strings.Compare(encode(a), encode(b)) })
			return pairs
		}
		return out
	}
	return v
}

func clocked(v any, start time.Time) any {
	switch v := v.(type) {
	case string:
		return clock(v, start)
	case json.Number: // jsonb keeps the digits that were written, the recorded rows went through JavaScript
		if f, err := v.Float64(); err == nil && len(v) > 15 {
			return f
		}
	case []any:
		for i := range v {
			v[i] = clocked(v[i], start)
		}
	case map[string]any:
		for k := range v {
			v[k] = clocked(v[k], start)
		}
	}
	return v
}

// normalize gives every id a run made up a name derived from its row's content, following references a few rounds, so
// that the rows of two runs compare as text.
func normalize(all map[string][]any, start time.Time) map[string][]string {
	names := map[string]string{}
	for table, rows := range all {
		for i, r := range rows {
			m, _ := r.(map[string]any)
			prepare(table, m)
			rows[i] = clocked(m, start)
		}
	}
	apply := func(v any, self string) string {
		return encode(rename(v, func(s string) string {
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
		}))
	}
	for range 4 {
		next := map[string]string{}
		for table, rows := range all {
			for _, r := range rows {
				id, _ := r.(map[string]any)["id"].(string)
				if id != "" && !seeded.MatchString(id) {
					next[id] = fmt.Sprintf("<%s %x>", table, sha256.Sum256([]byte(apply(r, id))))[:len(table)+12] + ">"
				}
			}
		}
		names = next
	}
	out := map[string][]string{}
	for table, rows := range all {
		for _, r := range rows {
			id, _ := r.(map[string]any)["id"].(string)
			if seeded.MatchString(id) {
				id = ""
			}
			out[table] = append(out[table], apply(r, id))
		}
		slices.Sort(out[table])
	}
	return out
}

// sortMail puts a mail's lines in one order. The recordings were made in December: a line that is a date sorts as it did then, in every month.
func sortMail(lines []string) {
	key := func(l string) string {
		if l != "" && longDate.FindString(l) == l {
			return "December"
		}
		return l
	}
	slices.SortStableFunc(lines, func(a, b string) int { return strings.Compare(key(a), key(b)) })
}

// prepare drops what identifies nothing and what neither engine fixes.
func prepare(table string, m map[string]any) {
	for _, k := range []string{"claim_token", "token_hash"} {
		if s, ok := m[k].(string); ok && (uuid.MatchString(s) || table != "session") {
			m[k] = "<random>"
		}
	}
	if s, ok := m["allocation"].(string); ok && table == "account_credit_transaction" {
		// The text lists the lines by id, and the ids are random: the names have to be compared without that order.
		var units map[string]any
		_ = json.Unmarshal([]byte(s), &units)
		ids := uuid.FindAllString(s, -1)
		m["allocation"] = map[string]any{"units": units, "by id": slices.IsSorted(ids)}
	}
	if table != "email_outbox" {
		return
	}
	if m["kind"] == "points_earned" { // its renderer is not ported
		m["payload"] = nil
		return
	}
	// Neither engine asks for an order of the items in a mail.
	p, _ := m["payload"].(map[string]any)
	html, _ := p["html"].(string)
	items := row.FindAllString(html, -1)
	slices.Sort(items)
	p["html"] = row.ReplaceAllStringFunc(html, func(string) string { next := items[0]; items = items[1:]; return next })
	text, _ := p["text"].(string)
	lines := strings.Split(text, "\n")
	sortMail(lines)
	p["text"] = strings.Join(lines, "\n")
}

func dump(owner Owner, store string) (map[string][]any, error) {
	names, err := owner.Texts(`SELECT c.table_name::text FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
		WHERE c.table_schema = 'public' AND c.column_name = 'store_id' AND t.table_type = 'BASE TABLE' ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	out := map[string][]any{}
	for _, table := range names {
		rows, err := owner.Texts(`SELECT to_jsonb(x)::text FROM "`+table+`" x WHERE store_id = $1`, store)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			d := json.NewDecoder(strings.NewReader(r))
			d.UseNumber()
			var v any
			if err := d.Decode(&v); err != nil {
				return nil, err
			}
			out[table] = append(out[table], v)
		}
	}
	return out, nil
}

func tables(a, b map[string][]string) []string {
	var out []string
	for k := range a {
		out = append(out, k)
	}
	for k := range b {
		if _, both := a[k]; !both {
			out = append(out, k)
		}
	}
	slices.Sort(out)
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
