package paytest

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"
)

// Main turns the test binary into the engine process when it was started as one. Every package that calls Run needs it as
// its TestMain, because the engine must be a process of its own to be killed.
func Main(m *testing.M) {
	if os.Getenv("PAY_SERVE") == "1" {
		fmt.Println(Serve())
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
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

// Run compares an area. connect opens an owner connection; app and owner are the URLs of the test database.
//
// Without PAY_TS the Go engine alone is compared with what the TypeScript engine did when testdata was recorded. With
// PAY_TS naming the directory that holds payments-server.vec.ts, the TypeScript engine runs beside it, and two more
// arms alternate the engines on one database, request by request: what one writer starts, the other must finish.
func Run(t *testing.T, area, app, owner string, connect func(url string) Owner) {
	dir := os.Getenv("PAY_TS")
	logs := os.Getenv("PAY_LOGS")
	if logs == "" {
		logs = t.TempDir()
	}
	u, err := url.Parse(app)
	if err != nil {
		t.Fatal(err)
	}
	base := strings.TrimSuffix(strings.TrimPrefix(u.Path, "/"), "_test")
	admin := connect(owner)
	arm := func(name, db string, kinds ...string) *Arm {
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
		a := &Arm{Name: name, Owner: connect(rename(t, owner, db)), Fake: NewFake(), LogDir: logs}
		t.Cleanup(a.Fake.Close)
		for _, kind := range kinds {
			e := &Engine{Kind: kind, Port: freePort(t), Jobs: freePort(t)}
			e.Env = Env(rename(t, app, db), a.Fake.URL(), e.Port, e.Jobs)
			if kind == "go" {
				self, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				e.Command, e.Env = []string{self}, append(e.Env, "PAY_SERVE=1")
			} else {
				e.Command, e.Dir = []string{"node", "--import", "tsx", "payments-server.vec.ts"}, dir
			}
			if err := e.Start(logs + "/" + kind + "-" + name + ".log"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(e.Kill)
			a.Engines = append(a.Engines, e)
		}
		return a
	}
	recorded := "testdata/" + area + ".jsonl.gz"
	if dir == "" {
		Compare(t, area, recorded, []*Arm{arm("go", base+"_test", "go")}, false)
		return
	}
	ts, own := arm("ts", base+"_ts_test", "ts"), arm("go", base+"_test", "go")
	arms := []*Arm{ts, own}
	if os.Getenv("PAY_MIX") != "0" {
		mixed := arm("ts-then-go", base+"_mix_test", "ts", "go")
		back := *mixed
		back.Name, back.First = "go-then-ts", 1
		arms = append(arms, mixed, &back)
	}
	Compare(t, area, recorded, arms, true)
}
