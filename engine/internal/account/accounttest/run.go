package accounttest

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Story is one scenario.
type Story struct {
	Name string
	Run  func(r *R)
}

const template = "sr_template_test"

func rename(t *testing.T, raw, db string) string {
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + db
	return u.String()
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// Connect opens what the tests may and this package may not: it is given URLs of loopback databases.
type Connect struct {
	Owner  func(url string) Owner
	Engine func(url string) *tenancy.DB
	Extra  Extra // nil: only the shopper routes
}

// Run compares the stories of an area. app and owner are the URLs of the test database.
//
// Without ACCT_TS the Go engine is compared with what the TypeScript engine did when testdata was recorded. With ACCT_TS
// naming the directory that holds account-server.vec.ts, the TypeScript engine runs beside it, and two more arms alternate
// the engines on one database, request by request: a session, token or link that one makes, the other must honour.
// ACCT_RECORD=1 then records, ACCT_ONLY selects stories by name, ACCT_LOGS keeps the TypeScript log.
func Run(t *testing.T, area string, stories []Story, app, owner string, c Connect) {
	dir := os.Getenv("ACCT_TS")
	logs := os.Getenv("ACCT_LOGS")
	if logs == "" {
		logs = t.TempDir()
	}
	u, err := url.Parse(app)
	if err != nil {
		t.Fatal(err)
	}
	base := strings.TrimSuffix(strings.TrimPrefix(u.Path, "/"), "_test")
	admin := c.Owner(owner)
	quiet, err := os.OpenFile(logs+"/go.log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { quiet.Close() })
	build := func(name, db string, kinds ...string) *arm {
		if db != base+"_test" {
			drop := func() { _ = admin.Exec("DROP DATABASE IF EXISTS " + db + " WITH (FORCE)") }
			drop()
			for _, sql := range []string{"CREATE DATABASE " + db + " TEMPLATE " + template + " OWNER sellright", "GRANT CONNECT ON DATABASE " + db + " TO sellright_app",
				"ALTER ROLE sellright_app IN DATABASE " + db + " SET statement_timeout = '30s'", "ALTER ROLE sellright_app IN DATABASE " + db + " SET lock_timeout = '5s'"} {
				if err := admin.Exec(sql); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(drop)
		}
		if c.Extra != nil {
			// Neither engine asks for an order of an order's lines, so they come as the plan finds them. One plan for all: by index,
			// and without the compiler that the price of a forbidden scan would call in.
			for _, setting := range []string{"enable_seqscan", "enable_bitmapscan", "jit"} {
				if err := admin.Exec("ALTER ROLE sellright_app IN DATABASE " + db + " SET " + setting + " = off"); err != nil {
					t.Fatal(err)
				}
			}
		}
		a := &arm{name: name, owner: c.Owner(rename(t, owner, db)), fake: newFake()}
		t.Cleanup(a.fake.Close)
		for _, kind := range kinds {
			var e engine
			var stop func()
			if kind == "go" {
				e, stop, err = startGo(c.Engine(rename(t, app, db)), a.fake.URL, slog.New(slog.NewTextHandler(quiet, nil)), c.Extra)
			} else {
				e, stop, err = startTS(dir, rename(t, app, db), a.fake.URL, logs+"/ts-"+name+".log", freePort(t), freePort(t))
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(stop)
			a.engines = append(a.engines, e)
		}
		return a
	}
	recorded, live := "testdata/"+area+".jsonl.gz", dir != ""
	var arms []*arm
	var back *arm
	golden := map[string]*Transcript{}
	if live {
		arms = []*arm{build("ts", base+"_ts_test", "ts"), build("go", base+"_test", "go")}
		if os.Getenv("ACCT_MIX") != "0" {
			mixed := build("ts-then-go", base+"_mix_test", "ts", "go")
			turned := *mixed
			turned.name, turned.first = "go-then-ts", 1
			arms, back = append(arms, mixed), &turned
		}
	} else {
		arms = []*arm{build("go", base+"_test", "go")}
		if golden, err = load(recorded); err != nil {
			t.Fatal(err)
		}
	}
	tables, err := arms[0].owner.Texts(`SELECT table_name::text FROM information_schema.tables WHERE table_schema = 'public' AND table_type = 'BASE TABLE' AND table_name NOT LIKE '%migration%' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	type counts struct{ stories, requests, rows, calls, mismatches int }
	total := map[string]*counts{}
	var keep []*Transcript
	compare := func(t *testing.T, a *arm, n int, s Story, want *Transcript) {
		got, err := a.play(n, s, tables)
		if err != nil {
			t.Fatalf("%s: %v", a.name, err)
		}
		if total[a.name] == nil {
			total[a.name] = &counts{}
		}
		c := total[a.name]
		c.stories, c.requests, c.calls = c.stories+1, c.requests+len(got.Steps), c.calls+len(got.Calls)
		for _, rows := range got.Rows {
			c.rows += len(rows)
		}
		if d := want.diff(got); d != "" {
			c.mismatches++
			t.Errorf("%s differs\n%s", a.name, d)
		}
	}
	for i, s := range stories {
		if !strings.Contains(s.Name, os.Getenv("ACCT_ONLY")) {
			continue
		}
		t.Run(s.Name, func(t *testing.T) {
			rest := arms
			if live {
				want, err := arms[0].play(i+1, s, tables)
				if err != nil {
					t.Fatalf("%s: %v", arms[0].name, err)
				}
				golden[s.Name], keep, rest = want, append(keep, want), arms[1:]
				if os.Getenv("ACCT_SHOW") != "" {
					t.Log(strings.Join(want.Steps, "\n\n"))
				}
			}
			if golden[s.Name] == nil {
				t.Fatal("this story was never recorded")
			}
			for _, a := range rest {
				compare(t, a, i+1, s, golden[s.Name])
			}
		})
	}
	// The fourth arm uses the third's processes. They remember a spent budget for seconds, so it goes last.
	for i, s := range stories {
		if want := golden[s.Name]; back != nil && want != nil {
			t.Run("back/"+s.Name, func(t *testing.T) { compare(t, back, i+1, s, want) })
		}
	}
	for name, c := range total {
		t.Logf("%s: %d stories, %d steps, %d rows, %d outside calls compared, %d mismatches", name, c.stories, c.requests, c.rows, c.calls, c.mismatches)
	}
	if live && os.Getenv("ACCT_RECORD") != "" && !t.Failed() {
		if err := save(recorded, keep); err != nil {
			t.Fatal(err)
		}
	}
}

func (a *arm) play(n int, s Story, tables []string) (*Transcript, error) {
	if err := a.owner.Exec("TRUNCATE store, admin_user, session, rate_limit_attempt, processed_event CASCADE"); err != nil {
		return nil, err
	}
	a.fake.reset()
	r := &R{arm: a, N: n, Store: ID(1, n), Slug: fmt.Sprintf("shop-%d", n), start: time.Now(), jar: map[string]string{}}
	s.Run(r)
	return r.finish(s.Name, tables)
}

func load(path string) (map[string]*Transcript, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	out := map[string]*Transcript{}
	lines := bufio.NewScanner(z)
	lines.Buffer(nil, 1<<27)
	for lines.Scan() {
		var t Transcript
		if err := json.Unmarshal(lines.Bytes(), &t); err != nil {
			return nil, err
		}
		out[t.Name] = &t
	}
	return out, lines.Err()
}

func save(path string, all []*Transcript) error {
	if err := os.MkdirAll("testdata", 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	z := gzip.NewWriter(f)
	for _, t := range all {
		b, err := json.Marshal(t)
		if err != nil {
			return err
		}
		if _, err := z.Write(append(b, '\n')); err != nil {
			return err
		}
	}
	if err := z.Close(); err != nil {
		return err
	}
	return f.Close()
}
