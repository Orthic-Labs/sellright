package paytest

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Two runs differ in what the database and the clock make up. normalize gives each made-up id a name derived from its
// row's content, and turns each time near the run into minutes from its start; everything else must be equal.
type normalize struct {
	start  time.Time
	pauses []pause
	names  map[string]string
	rows   map[string][]string
}

// pause is time that passed only because an engine was starting.
type pause struct {
	end  time.Time
	took time.Duration
}

var (
	uuid      = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	seeded    = regexp.MustCompile(`-4000-8000-0000`)
	timestamp = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)`)
	epoch     = regexp.MustCompile(`\b\d{10}\b`)
	longDate  = regexp.MustCompile(`(?:January|February|March|April|May|June|July|August|September|October|November|December) \d{1,2}, \d{4}`)
	rowName   = regexp.MustCompile(`"id":"<[a-z_]+ [0-9a-f]+>",`)
	secret    = regexp.MustCompile(`SR-([A-Z]+)-[0-9A-F]{32}|token=[A-Za-z0-9_-]{43}|"token_hash":"[0-9a-f]{64}"`)
)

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

func encode(v any) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		panic(err)
	}
	return strings.TrimSpace(b.String())
}

func normalizer(tables map[string][]any, start time.Time, pauses []pause) *normalize {
	n := &normalize{start: start, pauses: pauses, names: map[string]string{}, rows: map[string][]string{}}
	for table, rows := range tables {
		for _, r := range rows {
			row, _ := r.(map[string]any)
			for _, key := range []string{"claim_token", "token"} { // identifies nothing
				if v, ok := row[key].(string); ok && uuid.MatchString(v) {
					row[key] = "<random>"
				}
			}
			if m, ok := row["payload"].(map[string]any); ok && table == "email_outbox" {
				if row["kind"] != "order-refund-confirmation" { // that one lists the lines in the order of the saved prices
					sortItems(m)
				}
			}
			id, _ := row["id"].(string)
			if id == "" || seeded.MatchString(id) {
				continue
			}
			shape := uuid.ReplaceAllStringFunc(n.clock(encode(row)), func(u string) string {
				if seeded.MatchString(u) {
					return u
				}
				return "<id>"
			})
			n.names[id] = fmt.Sprintf("<%s %x>", table, sha256.Sum256([]byte(shape)))[:len(table)+10] + ">"
		}
	}
	for table, rows := range tables {
		for _, r := range rows {
			n.rows[table] = append(n.rows[table], n.text(r))
		}
		slices.Sort(n.rows[table])
	}
	return n
}

var itemRow = regexp.MustCompile(`(?s)<tr>\n<td style="padding:14px 12px 14px 0.*?</tr>`)

// sortItems puts an order e-mail's items in one order. Neither engine asks the database for one, so they come as the
// rows lie on disk, which can differ between two runs of the same engine.
func sortItems(m map[string]any) {
	html, _ := m["html"].(string)
	items := itemRow.FindAllString(html, -1)
	if len(items) < 2 {
		return
	}
	slices.Sort(items)
	m["html"] = itemRow.ReplaceAllStringFunc(html, func(string) string {
		next := items[0]
		items = items[1:]
		return next
	})
	text, _ := m["text"].(string)
	lines := strings.Split(text, "\n")
	sortMail(lines)
	m["text"] = strings.Join(lines, "\n")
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

func (n *normalize) text(v any) string { return n.plainText(encode(v)) }

func (n *normalize) plainText(s string) string {
	return uuid.ReplaceAllStringFunc(n.clock(s), func(u string) string {
		if seeded.MatchString(u) {
			return u
		}
		if name := n.names[u]; name != "" {
			return name
		}
		return "<gone>"
	})
}

func (n *normalize) clock(s string) string {
	near := func(t time.Time, text string) string {
		d := t.Sub(n.start)
		if d < -400*24*time.Hour || d > 800*24*time.Hour {
			return text
		}
		for _, p := range n.pauses {
			if !t.Before(p.end) {
				d -= p.took
			}
		}
		return fmt.Sprintf("<%+dm>", int64(math.Round(d.Minutes())))
	}
	s = timestamp.ReplaceAllStringFunc(s, func(m string) string {
		t, err := time.Parse(time.RFC3339, m)
		if err != nil {
			return m
		}
		if text := near(t, ""); text != "" {
			return text
		}
		return t.UTC().Format(time.RFC3339Nano)
	})
	s = epoch.ReplaceAllStringFunc(s, func(m string) string {
		sec, _ := strconv.ParseInt(m, 10, 64)
		return near(time.Unix(sec, 0), m)
	})
	s = longDate.ReplaceAllStringFunc(s, func(m string) string {
		if t, err := time.Parse("January 2, 2006", m); err == nil && n.start.Sub(t).Abs() < 49*time.Hour {
			return "<today>"
		}
		return m
	})
	return secret.ReplaceAllString(s, "<secret $1>")
}

func union(a, b map[string][]string) []string {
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

// only returns the rows of a that b lacks.
func only(a, b []string) []string {
	return slices.DeleteFunc(slices.Clone(a), func(s string) bool { return slices.Contains(b, s) })
}
