package orderedit_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/payments/paytest"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

type rows map[string][]json.RawMessage

type step struct {
	Label  string          `json:"label"`
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

type transcript struct {
	Steps   []step              `json:"steps"`
	Rows    map[string][]string `json:"rows"`
	Effects []string            `json:"effects"`
}

// A side is a database, a payment provider and the engines that take turns on them.
type side struct {
	name    string
	db      paytest.Owner
	fake    *paytest.Fake
	engines []*paytest.Engine
	tables  []string
}

func texts(t *testing.T, o paytest.Owner, sql string, args ...any) []string {
	t.Helper()
	out, err := o.Texts(sql, args...)
	if err != nil {
		t.Fatalf("%s: %v", sql[:min(len(sql), 300)], err)
	}
	return out
}

func exec(t *testing.T, o paytest.Owner, sql string) {
	t.Helper()
	if err := o.Exec(sql); err != nil {
		t.Fatalf("%s: %v", sql[:min(len(sql), 400)], err)
	}
}

func connect(t *testing.T, raw string) paytest.Owner {
	was := os.Getenv("ENGINE_TEST_OWNER_DATABASE_URL")
	t.Setenv("ENGINE_TEST_OWNER_DATABASE_URL", raw)
	c := testdb.Owner(t)
	t.Setenv("ENGINE_TEST_OWNER_DATABASE_URL", was)
	return paytest.Owner{
		// The cleanup drops databases after the test's own context has ended.
		Exec: func(sql string) error { _, err := c.Exec(context.WithoutCancel(t.Context()), sql); return err },
		Texts: func(sql string, args ...any) (out []string, err error) {
			rows, err := c.Query(t.Context(), sql, args...)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			for rows.Next() {
				var s string
				if err := rows.Scan(&s); err != nil {
					return nil, err
				}
				out = append(out, s)
			}
			return out, rows.Err()
		},
	}
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func onDatabase(raw, db string) string {
	u, _ := url.Parse(raw)
	u.Path = "/" + db
	return u.String()
}

func newSide(t *testing.T, name string, kinds ...string) *side {
	app, owner := testdb.Env(t)
	u, err := url.Parse(owner)
	if err != nil {
		t.Fatal(err)
	}
	// Two runs at once each have a test database of their own, so its name keeps theirs apart here too.
	db := strings.TrimSuffix(strings.TrimPrefix(u.Path, "/"), "_test") + "_edit_" + name + "_test"
	admin := connect(t, owner)
	drop := func() { _ = admin.Exec("DROP DATABASE IF EXISTS " + db + " WITH (FORCE)") }
	drop()
	exec(t, admin, "CREATE DATABASE "+db+" TEMPLATE sr_template_test OWNER sellright")
	exec(t, admin, "GRANT CONNECT ON DATABASE "+db+" TO sellright_app")
	exec(t, admin, "ALTER ROLE sellright_app IN DATABASE "+db+" SET lock_timeout = '8s'")
	exec(t, admin, "ALTER ROLE sellright_app IN DATABASE "+db+" SET statement_timeout = '30s'")
	t.Cleanup(drop)
	s := &side{name: name, db: connect(t, onDatabase(owner, db)), fake: paytest.NewFake()}
	t.Cleanup(s.fake.Close)
	s.tables = append(texts(t, s.db, `SELECT DISTINCT c.table_name::text FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
		WHERE c.table_schema = 'public' AND c.column_name = 'store_id' AND t.table_type = 'BASE TABLE' AND c.table_name <> 'session' ORDER BY 1`), "store", "admin_user", "session")
	logs := os.Getenv("EDIT_LOGS")
	if logs == "" {
		logs = t.TempDir()
	}
	for _, kind := range kinds {
		e := &paytest.Engine{Kind: kind, Port: freePort(t), Jobs: freePort(t)}
		e.Env = paytest.Env(onDatabase(app, db), s.fake.URL(), e.Port, e.Jobs)
		e.Env = append(e.Env, "PGPOOL_MAX=3", "PGJOBS_POOL_MAX=1", "PGADVISORY_POOL_MAX=1")
		if kind == "go" {
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			e.Command, e.Env = []string{self}, append(e.Env, "PAY_SERVE=1")
		} else {
			e.Command, e.Dir = []string{"node", "--import", "tsx", "payments-server.vec.ts"}, os.Getenv("EDIT_TS")
		}
		if err := e.Start(logs + "/edit-" + kind + "-" + name + ".log"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(e.Kill)
		s.engines = append(s.engines, e)
	}
	return s
}

func (s *side) truncate(t *testing.T) { exec(t, s.db, "TRUNCATE store, admin_user CASCADE") }

func (s *side) dump(t *testing.T) rows {
	out := rows{}
	for _, table := range s.tables {
		for _, r := range texts(t, s.db, `SELECT to_jsonb(t)::text FROM "`+table+`" t`) {
			out[table] = append(out[table], json.RawMessage(r))
		}
	}
	return out
}

func (s *side) load(t *testing.T, r rows) {
	s.truncate(t)
	exec(t, s.db, "SET session_replication_role = replica")
	for _, table := range s.tables {
		if len(r[table]) > 0 {
			b, _ := json.Marshal(r[table])
			columns := strings.Join(texts(t, s.db, `SELECT quote_ident(column_name) FROM information_schema.columns WHERE table_schema = 'public' AND table_name = $1 AND is_generated = 'NEVER' ORDER BY ordinal_position`, table), ", ")
			exec(t, s.db, `INSERT INTO "`+table+`" (`+columns+`) SELECT `+columns+` FROM jsonb_populate_recordset(NULL::"`+table+`", `+quote(string(b))+`)`)
		}
	}
	exec(t, s.db, "SET session_replication_role = DEFAULT")
}

func text(v any) string { b, _ := json.Marshal(v); return string(b) }

var (
	uuidText = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	hexText  = regexp.MustCompile(`\b[0-9a-f]{64}\b`)
	payToken = regexp.MustCompile(`rt=[A-Za-z0-9_-]{20,}`)
	timeText = regexp.MustCompile(`\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d(:\d\d)?)`)
	tokens   = regexp.MustCompile(`"receipt_token": ?"[^"]*"|"token(_hash)?": ?"[^"]*"|"claim_token": ?"[^"]*"|"last_seen_at": ?"[^"]*"|"license_key": ?"[^"]*"`)
)

// normalized hides what two runs may differ in: ids, digests and times that did not exist before. A new row is named by
// what it is, so that what refers to it is still compared.
func normalized(before, after rows, steps []step, effects []string) *transcript {
	known := map[string]bool{}
	for _, table := range before {
		for _, r := range table {
			for _, re := range []*regexp.Regexp{uuidText, hexText} {
				for _, s := range re.FindAllString(string(r), -1) {
					known[s] = true
				}
			}
		}
	}
	held := map[string]bool{} // receipt tokens the order already had
	for _, r := range before["order"] {
		var row map[string]any
		_ = json.Unmarshal(r, &row)
		token, _ := row["receipt_token"].(string)
		held[token] = true
	}
	names := map[string]string{}
	for _, table := range slices.Sorted(maps.Keys(after)) { // edits before lines, whose own names win
		all := after[table]
		for _, r := range all {
			var row map[string]any
			_ = json.Unmarshal(r, &row)
			id, _ := row["id"].(string)
			if id == "" || known[id] {
				continue
			}
			names[id] = "<" + table + ">"
			if table == "order_line" {
				names[id] = fmt.Sprintf("<line %v x%v %v>", row["variant_sku"], row["quantity"], row["unit_price"])
			}
			if key, _ := row["idempotency_key"].(string); table == "order_edit" {
				var after struct {
					Proposal struct{ LineIDs map[string]string }
				}
				_ = json.Unmarshal([]byte(text(row["after"])), &after)
				for key, line := range after.Proposal.LineIDs { // of an edit that is not live yet
					if names[line] == "" && !known[line] {
						names[line] = "<" + key + ">"
					}
				}
				names[id] = "<edit " + uuidText.ReplaceAllString(key, "") + ">"
			}
		}
	}
	hide := func(re *regexp.Regexp, raw, other string) string {
		return re.ReplaceAllStringFunc(raw, func(s string) string {
			if known[s] {
				return s
			}
			if n := names[s]; n != "" {
				return n
			}
			return other
		})
	}
	mask := func(raw string) string {
		raw = tokens.ReplaceAllString(raw, `"secret":"<secret>"`)
		raw = payToken.ReplaceAllStringFunc(raw, func(s string) string {
			if held[s[3:]] {
				return s
			}
			return "rt=<token>"
		})
		raw = timeText.ReplaceAllString(hide(hexText, hide(uuidText, raw, "<id>"), "<digest>"), "<time>")
		var v any
		if json.Unmarshal([]byte(raw), &v) != nil {
			return raw
		}
		return text(unordered(v))
	}
	out := &transcript{Rows: map[string][]string{}, Effects: []string{}}
	for _, s := range steps {
		out.Steps = append(out.Steps, step{hide(uuidText, s.Label, "<id>"), s.Status, json.RawMessage(mask(string(s.Body)))})
	}
	for table, all := range after {
		if table == "session" { // package auth's, and it depends on the time of day
			continue
		}
		for _, r := range all {
			if table == "email_outbox" {
				var m map[string]any
				_ = json.Unmarshal(r, &m)
				if mail, ok := m["payload"].(map[string]any); ok { // its item rows come in the order of the disk too
					for part, at := range map[string]string{"html": "<tr>", "text": "\n"} {
						body, _ := mail[part].(string)
						pieces := strings.Split(body, at)
						slices.Sort(pieces)
						mail[part] = strings.Join(pieces, at)
					}
				}
				r = json.RawMessage(text(m))
			}
			out.Rows[table] = append(out.Rows[table], mask(string(r)))
		}
		slices.Sort(out.Rows[table])
	}
	for _, e := range effects {
		out.Effects = append(out.Effects, hide(uuidText, e, "<id>"))
	}
	return out
}

// looseLists hold new ids in the order of the ids, or lines in the order the rows lie on disk: neither engine asks the
// database for one. Two runs share neither.
var looseLists = []string{"atPricingRestoreIds", "restoreIds", "lines", "financialLines", "lineAllocations", "perLine", "removedUnits", "stock", "stockDeltas", "positiveDeltas", "targets", "variants", "postings", "postingKeys", "changes"}

func unordered(v any) any {
	switch x := v.(type) {
	case []any:
		for i := range x {
			x[i] = unordered(x[i])
		}
	case map[string]any:
		for k := range x {
			x[k] = unordered(x[k])
			if ids, ok := x[k].([]any); ok && slices.Contains(looseLists, k) {
				slices.SortFunc(ids, func(a, b any) int { return strings.Compare(text(a), text(b)) })
			}
		}
	}
	return v
}

func (want *transcript) diff(got *transcript) string {
	var b strings.Builder
	for i := range max(len(want.Steps), len(got.Steps)) {
		if i >= len(want.Steps) || i >= len(got.Steps) {
			fmt.Fprintf(&b, "step %d exists on one side only\n", i)
			break
		}
		w, g := want.Steps[i], got.Steps[i]
		if text(w) != text(g) {
			x, y := excerpt(text(w), text(g))
			fmt.Fprintf(&b, "step %d %s\n want %s\n  got %s\n", i, w.Label, x, y)
			break
		}
	}
	tables := map[string]bool{}
	for _, side := range []*transcript{want, got} {
		for k := range side.Rows {
			tables[k] = true
		}
	}
	for table := range tables {
		w, g := slices.Clone(want.Rows[table]), slices.Clone(got.Rows[table])
		for _, r := range want.Rows[table] {
			if i := slices.Index(g, r); i >= 0 {
				g = slices.Delete(g, i, i+1)
				j := slices.Index(w, r)
				w = slices.Delete(w, j, j+1)
			}
		}
		for i := range max(len(w), len(g)) {
			x, y := "", ""
			if i < len(w) {
				x = w[i]
			}
			if i < len(g) {
				y = g[i]
			}
			x, y = excerpt(x, y)
			fmt.Fprintf(&b, "%s\n want %s\n  got %s\n", table, x, y)
		}
	}
	if w, g := text(want.Effects), text(got.Effects); w != g {
		fmt.Fprintf(&b, "provider effects\n want %s\n  got %s\n", w, g)
	}
	return b.String()
}

func excerpt(a, b string) (string, string) {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	from := max(0, i-160)
	return a[from:min(len(a), i+260)], b[from:min(len(b), i+260)]
}
