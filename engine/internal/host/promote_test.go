package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/dbroles"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// cluster is the disposable test server, reached with PostgreSQL's own programs.
type cluster struct {
	h    *Host
	port string
	user string
}

func newCluster(t *testing.T) cluster {
	t.Helper()
	_, owner := testdb.Env(t)
	u, err := url.Parse(owner)
	must(t, err)
	h := &Host{ctx: context.Background(), out: io.Discard, err: io.Discard}
	h.pg = func(name string, args ...string) step {
		path := pgBin + name
		if !exists(path) { // psql may be of another version than the server; pg_dump may not, and needsDump looks at that
			path, err = exec.LookPath(name)
			must(t, err)
		}
		return step{name: path, args: args, env: []string{"PGHOST=" + u.Hostname(), "PGUSER=" + u.User.Username()}}
	}
	return cluster{h, u.Port(), u.User.Username()}
}

func (c cluster) sql(t *testing.T, db, script string) string {
	t.Helper()
	out, err := c.h.sql(c.port, db, script)
	must(t, err)
	return out
}

// database makes a database that goes with the test, whatever name it has by then.
func (c cluster) database(t *testing.T, name, template string) string {
	t.Helper()
	c.sql(t, "postgres", "CREATE DATABASE "+name+" TEMPLATE "+template+";")
	id := c.sql(t, "postgres", "SELECT oid FROM pg_database WHERE datname = '"+name+"';")
	t.Cleanup(func() {
		if now := c.sql(t, "postgres", "SELECT datname FROM pg_database WHERE oid = "+id+";"); now != "" {
			must(t, c.h.dropDatabase(c.port, now))
		}
	})
	return id
}

// stand is a shop in the middle of a restore: two real databases, real folders, and stand-ins for systemd.
type stand struct {
	t       *testing.T
	c       cluster
	p       *promotion
	running bool
	started int // how often the service was opened
	enabled bool
	closed  bool // the maintenance page
	// fail makes the next call of that name fail before it does anything; after makes it fail when it is done.
	fail, after map[string]int
}

var errFault = errors.New("injected fault")

func (s *stand) call(name string, do func() error) error {
	if s.fail[name] > 0 {
		s.fail[name]--
		return fmt.Errorf("%s: %w", name, errFault)
	}
	err := do()
	if s.after[name] > 0 {
		s.after[name]--
		return errors.Join(err, fmt.Errorf("after %s: %w", name, errFault))
	}
	return err
}

func newStand(t *testing.T) *stand {
	c := newCluster(t)
	dir, id := t.TempDir(), fmt.Sprintf("%08x", rand.Uint32())
	r := record{Phase: phasePrepared, Version: "1.0.0", Live: "host_" + id + "_live_test", Next: "host_" + id + "_next_test", Previous: "host_" + id + "_previous_test",
		Work: filepath.Join(dir, "work"), Safety: "the safety set"}
	for name, data := range map[string]string{r.Live: "old", r.Next: "new"} {
		c.database(t, name, "template0")
		c.sql(t, name, "CREATE TABLE shop (data text); INSERT INTO shop VALUES ('"+data+"');")
	}
	put := func(path, body string) {
		must(t, os.MkdirAll(filepath.Dir(path), 0o700))
		must(t, os.WriteFile(path, []byte(body), 0o600))
	}
	put(filepath.Join(dir, "data/assets/a/picture"), "old picture")
	put(filepath.Join(dir, "data/assets/only-old"), "old")
	put(filepath.Join(dir, "data/downloads/file"), "old file")
	put(filepath.Join(r.Work, "next/assets/a/picture"), "new picture")
	put(filepath.Join(r.Work, "next/downloads/file"), "new file")
	put(filepath.Join(dir, "sellright.env"), "old settings")
	put(filepath.Join(dir, "kit.json"), "old kit")
	s := &stand{t: t, c: c, running: true, enabled: true, closed: true, fail: map[string]int{}, after: map[string]int{}}
	s.p = s.promotion(r, dir)
	must(t, s.p.begin(time.Now()))
	return s
}

func (s *stand) promotion(r record, dir string) *promotion {
	return &promotion{
		record: r, at: filepath.Join(dir, "unfinished.json"), data: filepath.Join(dir, "data"), settings: filepath.Join(dir, "sellright.env"), kit: filepath.Join(dir, "kit.json"),
		sql: func(script string) (out string, err error) {
			name := "ask"
			switch {
			case strings.Contains(script, "RENAME"):
				name = "rename"
			case strings.Contains(script, "ALLOW_CONNECTIONS true"):
				name = "allow"
			}
			err = s.call(name, func() error { out, err = s.c.h.sql(s.c.port, "postgres", script); return err })
			return out, err
		},
		stop: func() error { return s.call("stop", func() error { s.running, s.enabled = false, false; return nil }) },
		open: func() error {
			return s.call("open", func() error { s.running = true; s.started++; return s.consistent() })
		},
		keep:   func() error { return s.call("keep", func() error { s.enabled = true; return nil }) },
		reopen: func() error { return s.call("reopen", func() error { s.closed = false; return nil }) },
		write: func(path string, body []byte) error {
			return s.call("write", func() error { return os.WriteFile(path, body, 0o600) })
		},
		give:  func() error { return s.call("give", func() error { return nil }) },
		flush: func() {},
		say:   func(string, ...any) {},
	}
}

// consistent fails when the service is started on parts of two shops.
func (s *stand) consistent() error {
	if got := s.holds(); got != "old" && got != "new" {
		s.t.Errorf("the service was started on a mixture: %s", got)
	}
	return nil
}

// holds says whose data is live: old, new, or what each part is.
func (s *stand) holds() string {
	s.t.Helper()
	read := func(path string) string {
		raw, err := os.ReadFile(path)
		if err != nil {
			return "none"
		}
		word, _, _ := strings.Cut(string(raw), " ")
		return word
	}
	db, err := s.c.h.sql(s.c.port, s.p.Live, "SELECT data FROM shop;")
	if err != nil {
		db = "none"
	}
	all := []string{db, read(filepath.Join(s.p.data, "assets/a/picture")), read(filepath.Join(s.p.data, "downloads/file")), read(s.p.settings), read(s.p.kit)}
	only := map[bool]string{true: "old", false: "new"}[exists(filepath.Join(s.p.data, "assets/only-old"))]
	for _, part := range append(all, only) {
		if part != all[0] {
			return strings.Join(append(all, only), ",")
		}
	}
	return all[0]
}

func (s *stand) run() error { return s.p.run([]byte("new settings"), []byte("new kit")) }

// settled expects a shop that runs on that data, with nothing left to do.
func (s *stand) settled(want string) {
	s.t.Helper()
	if got := s.holds(); got != want || !s.running || !s.enabled || s.closed || exists(s.p.at) {
		s.t.Fatalf("holds %s, want %s; running %t, starts with the machine %t, maintenance page %t, unfinished %t", got, want, s.running, s.enabled, s.closed, exists(s.p.at))
	}
}

// shut expects a shop that is closed, says so, and lost nothing.
func (s *stand) shut(err error) {
	s.t.Helper()
	if err == nil || strings.Contains(err.Error(), errBack.Error()) || !strings.Contains(err.Error(), "restore --recover") {
		s.t.Fatalf("the message: %v", err)
	}
	if s.running || s.enabled || !exists(s.p.at) {
		s.t.Fatalf("running %t, starts with the machine %t, record %t", s.running, s.enabled, exists(s.p.at))
	}
	for _, path := range []string{"previous/assets/a/picture", "before/sellright.env", "before/kit.json"} {
		if !exists(filepath.Join(s.p.Work, path)) {
			s.t.Fatalf("%s is gone", path)
		}
	}
	if n := s.c.sql(s.t, "postgres", "SELECT count(*) FROM pg_database WHERE oid IN ("+s.p.OldID+", "+s.p.NewID+");"); n != "2" {
		s.t.Fatalf("%s databases are left", n)
	}
}

// again is the next command, which knows only what the record says.
func (s *stand) again() (restored bool, err error) {
	s.t.Helper()
	r, err := readRecord(s.p.at)
	must(s.t, err)
	s.p = s.promotion(r, filepath.Dir(s.p.at))
	return s.p.recover()
}

func TestPromotion(t *testing.T) {
	s := newStand(t)
	must(t, s.run())
	s.settled("new")
	if s.c.sql(t, "postgres", "SELECT count(*) FROM pg_database WHERE oid = "+s.p.OldID+";") != "0" {
		t.Fatal("the replaced database is still there")
	}
}

// One step fails, and the shop runs on the old data, all of it.
func TestPromotionPutsTheOldDataBack(t *testing.T) {
	for name, set := range map[string]func(*stand){
		"stopping the service":               func(s *stand) { s.fail["stop"] = 1 },
		"before the names change":            func(s *stand) { s.fail["rename"] = 1 },
		"files replaced, not yet handed":     func(s *stand) { s.fail["give"] = 1 },
		"between the files and the key":      func(s *stand) { s.fail["write"] = 1 },
		"after the settings, before the kit": func(s *stand) { s.after["write"] = 1 },
		"starting":                           func(s *stand) { s.fail["open"] = 1 },
		"the check after starting":           func(s *stand) { s.after["open"] = 1 },
		"half of the files": func(s *stand) {
			must(t, exec.Command("mkfifo", filepath.Join(s.p.Work, "next/downloads/pipe")).Run())
		},
		"the restored database is gone": func(s *stand) { must(t, s.c.h.dropDatabase(s.c.port, s.p.Next)) },
	} {
		t.Run(name, func(t *testing.T) {
			s := newStand(t)
			set(s)
			if err := s.run(); !errors.Is(err, errBack) {
				t.Fatalf("%v", err)
			}
			s.settled("old")
		})
	}
}

// The names changed, and the client was told of an error: the server's own answer counts.
func TestRenameCommittedButReportedAsFailed(t *testing.T) {
	s := newStand(t)
	s.after["rename"] = 1
	must(t, s.run())
	s.settled("new")
	// The same on the way back.
	s = newStand(t)
	s.after["rename"], s.fail["open"] = 2, 1
	if err := s.run(); !errors.Is(err, errBack) {
		t.Fatal(err)
	}
	s.settled("old")
}

// Whatever cannot be proven keeps the shop closed, and the next command settles it.
func TestUncertainStaysClosed(t *testing.T) {
	for name, set := range map[string]func(*stand){
		"no answer after the names changed":       func(s *stand) { s.after["rename"], s.fail["ask"] = 1, 2 },
		"the old database accepts no connections": func(s *stand) { s.fail["write"], s.fail["allow"] = 1, 1 },
		"the names do not change back":            func(s *stand) { s.fail["open"] = 1; s.p.say = func(string, ...any) { s.fail["rename"] = 1 } },
		"the old settings cannot be written":      func(s *stand) { s.fail["write"] = 4 },
		"the old data is back but does not start": func(s *stand) { s.fail["open"] = 2 },
	} {
		t.Run(name, func(t *testing.T) {
			s := newStand(t)
			set(s)
			s.shut(s.run())
			s.fail, s.after = map[string]int{}, map[string]int{}
			if restored, err := s.again(); restored || err != nil {
				t.Fatal(restored, err)
			}
			s.settled("old")
		})
	}
}

// A copy of the old files that is no longer whole is not called the old data.
func TestDamagedCopyStaysClosed(t *testing.T) {
	s := newStand(t)
	s.fail["open"] = 1
	s.p.give = func() error { // runs after the files were put back
		if s.p.reached(phaseStarting) {
			return os.WriteFile(filepath.Join(s.p.data, "assets/a/picture"), []byte("something else"), 0o600)
		}
		return nil
	}
	err := s.run()
	if err == nil || !strings.Contains(err.Error(), "is not the copy it was made from") {
		t.Fatal(err)
	}
	s.shut(err)
}

// The machine stops at the beginning of a step or just after it. The next command knows from the record what to do.
func TestInterruptedAtEveryPhase(t *testing.T) {
	type stopped struct{}
	for i, at := range phases[:len(phases)-1] {
		for _, late := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s late %t", at, late), func(t *testing.T) {
				s := newStand(t)
				// The first call that belongs to the phase is where the machine stops.
				call := map[phase]string{phasePrepared: "stop", phaseDatabase: "rename", phaseFiles: "give", phaseKey: "write", phaseStarting: "open", phaseValidated: "keep"}[at]
				die := func(do func() error) error {
					if s.p.Phase != at {
						return do()
					}
					if late {
						must(t, do())
					}
					panic(stopped{})
				}
				sql := s.p.sql
				s.p.sql = func(script string) (out string, err error) {
					do := func() error { out, err = sql(script); return err }
					if call == "rename" && strings.Contains(script, "RENAME") {
						return out, die(do)
					}
					return out, do()
				}
				for name, fn := range map[string]*func() error{"stop": &s.p.stop, "give": &s.p.give, "open": &s.p.open, "keep": &s.p.keep} {
					if do := *fn; name == call {
						*fn = func() error { return die(do) }
					}
				}
				if write := s.p.write; call == "write" {
					s.p.write = func(path string, body []byte) error { return die(func() error { return write(path, body) }) }
				}
				func() {
					defer func() {
						if _, ok := recover().(stopped); !ok {
							t.Fatal("the machine did not stop")
						}
					}()
					_ = s.run()
				}()
				s.running = false
				restored, err := s.again()
				must(t, err)
				want := map[bool]string{true: "new", false: "old"}[phases[i] == phaseValidated]
				if restored != (want == "new") {
					t.Fatalf("restored %t", restored)
				}
				s.settled(want)
			})
		}
	}
}

// Another database has the live name: neither side is believed, and nothing is renamed or started.
func TestUnknownDatabase(t *testing.T) {
	s := newStand(t)
	s.fail["write"], s.fail["allow"] = 1, 1
	s.shut(s.run())
	s.c.sql(t, "postgres", "ALTER DATABASE "+s.p.Live+" RENAME TO "+s.p.Live+"_aside;")
	s.c.database(t, s.p.Live, "template0")
	started := s.started
	_, err := s.again()
	if err == nil || !strings.Contains(err.Error(), "uncertain which database is live") || s.started != started {
		t.Fatal(err, s.started)
	}
	s.shut(err)
}

// After the shop works again only leftovers remain: a second try does not replace files that changed since.
func TestReturnedIsNotRepeated(t *testing.T) {
	s := newStand(t)
	s.fail["open"], s.fail["keep"] = 1, 1
	err := s.run()
	if err == nil || errors.Is(err, errBack) || !s.running || !strings.Contains(err.Error(), "restore --recover") {
		t.Fatal(err, s.running)
	}
	must(t, os.WriteFile(filepath.Join(s.p.data, "assets/later"), []byte("later"), 0o600))
	if restored, err := s.again(); restored || err != nil {
		t.Fatal(restored, err)
	}
	s.settled("old")
	if !exists(filepath.Join(s.p.data, "assets/later")) {
		t.Fatal("a later picture is gone")
	}
}

func TestRecordIsChecked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "record")
	for _, body := range []string{"", "{}", `{"phase":"files","live":"a; DROP","next":"b","previous":"c","oldId":"1","newId":"2","work":"w"}`,
		`{"phase":"other","live":"a","next":"b","previous":"c","oldId":"1","newId":"2","work":"w"}`} {
		must(t, os.WriteFile(path, []byte(body), 0o600))
		if _, err := readRecord(path); err == nil {
			t.Errorf("%q was read", body)
		}
	}
	if !databaseName.MatchString("sellright_restore_"+dbroles.Secret(4)) || !databaseName.MatchString(database) {
		t.Fatal("our own names are refused")
	}
}
