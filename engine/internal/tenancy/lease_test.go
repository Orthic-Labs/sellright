package tenancy_test

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func key(name string) tenancy.LeaseKey {
	return tenancy.LeaseKey{Name: name, Legacy: "6003952856300781659"}
}

func exec(t *testing.T, o *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := o.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func nameOf(t *testing.T, o *pgx.Conn, id string) (s string) {
	t.Helper()
	if err := o.QueryRow(t.Context(), "SELECT name FROM product WHERE id = $1", id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func leases(t *testing.T, o *pgx.Conn) (n int) {
	t.Helper()
	if err := o.QueryRow(t.Context(), "SELECT count(*) FROM scheduler_lease").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func rename(db *tenancy.DB, ctx context.Context, store, id, name string, last func()) error {
	return db.WithStore(ctx, store, func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, "UPDATE product SET name = $2 WHERE id = $1", id, name)
		if last != nil {
			last()
		}
		return err
	})
}

func TestLeaseHasOneHolder(t *testing.T) {
	a, _, pa, _ := seedTwo(t)
	o, db, ctx := testdb.Owner(t), testdb.Open(t, "4"), t.Context()
	exec(t, o, "DELETE FROM scheduler_lease")
	never := func(context.Context) error { t.Error("a second holder ran"); return nil }
	other := testdb.Open(t, "2") // stands for a second process
	ran, err := db.WithLease(ctx, key("one"), func(ctx context.Context) error {
		if ran, err := other.WithLease(t.Context(), key("one"), never); ran || err != nil {
			t.Errorf("second holder: %t, %v", ran, err)
		}
		if ran, err := db.WithLease(ctx, key("one"), never); ran || err != nil {
			t.Errorf("nested: %t, %v", ran, err)
		}
		if ran, err := db.WithLease(ctx, key("two"), func(ctx context.Context) error { return rename(db, ctx, a, pa, "both", nil) }); !ran || err != nil {
			t.Errorf("another lease inside: %t, %v", ran, err)
		}
		return rename(db, ctx, a, pa, "held", nil)
	})
	if !ran || err != nil || nameOf(t, o, pa) != "held" || leases(t, o) != 0 {
		t.Errorf("ran %t, %v, name %q, %d leases left", ran, err, nameOf(t, o, pa), leases(t, o))
	}
	broken := errors.New("broken")
	if ran, err := db.WithLease(ctx, key("one"), func(context.Context) error { return broken }); !ran || err != broken || leases(t, o) != 0 {
		t.Errorf("a failing pass: %t, %v, %d leases left", ran, err, leases(t, o))
	}
	// A crashed holder keeps the others out until its term ends.
	exec(t, o, "INSERT INTO scheduler_lease (name, token, holder, expires_at) VALUES ('one', gen_random_uuid(), 'gone', now() + interval '1 minute')")
	if ran, err := db.WithLease(ctx, key("one"), never); ran || err != nil {
		t.Errorf("before the term ends: %t, %v", ran, err)
	}
	exec(t, o, "UPDATE scheduler_lease SET expires_at = now() - interval '1 second'")
	if ran, err := db.WithLease(ctx, key("one"), func(context.Context) error { return nil }); !ran || err != nil {
		t.Errorf("after it: %t, %v", ran, err)
	}
	// So does an engine from before leases, by number and by hashed text.
	exec(t, o, "SELECT pg_advisory_lock(6003952856300781659), pg_advisory_lock(hashtextextended('6003952856300781581:shop', 0))")
	for _, k := range []tenancy.LeaseKey{key("one"), {Name: "two", Legacy: "6003952856300781581:shop", Hashed: true}} {
		if ran, err := db.WithLease(ctx, k, never); ran || err != nil {
			t.Errorf("%s with an old holder: %t, %v", k.Name, ran, err)
		}
	}
}

// Whatever happens to the lease before COMMIT, nothing of the transaction is kept.
func TestNothingCommitsWithoutTheLease(t *testing.T) {
	a, _, pa, _ := seedTwo(t)
	o, db := testdb.Owner(t), testdb.Open(t, "4")
	steal := func(name string) func() {
		return func() {
			exec(t, o, "UPDATE scheduler_lease SET token = gen_random_uuid(), holder = 'thief', expires_at = now() + interval '1 minute' WHERE name = $1", name)
		}
	}
	for name, last := range map[string]func(){
		"stolen": steal("outer"),
		"expired": func() {
			exec(t, o, "UPDATE scheduler_lease SET expires_at = clock_timestamp() - interval '1 millisecond' WHERE name = 'outer'")
		},
		"deleted": func() { exec(t, o, "DELETE FROM scheduler_lease") },
	} {
		exec(t, o, "DELETE FROM scheduler_lease")
		var later error
		ran, err := db.WithLease(t.Context(), key("outer"), func(ctx context.Context) error {
			first := rename(db, ctx, a, pa, name, last)
			later = rename(db, context.WithoutCancel(ctx), a, pa, name, nil)
			return first
		})
		if !ran || !errors.Is(err, tenancy.ErrLeaseLost) || !errors.Is(later, tenancy.ErrLeaseLost) || nameOf(t, o, pa) != "P" {
			t.Errorf("%s: ran %t, %v, later %v, name %q", name, ran, err, later, nameOf(t, o, pa))
		}
		if name == "stolen" && leases(t, o) != 1 {
			t.Error("the new holder's lease was given back by the old one")
		}
	}
	// With two leases, losing either one is enough, whichever transaction it is and without a store as well.
	for _, lost := range []string{"outer", "inner"} {
		exec(t, o, "DELETE FROM scheduler_lease")
		_, _ = db.WithLease(t.Context(), key("outer"), func(ctx context.Context) error {
			_, err := db.WithLease(ctx, key("inner"), func(ctx context.Context) error {
				err := rename(db, ctx, a, pa, "two", steal(lost))
				global := db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
					_, err := tx.Exec(ctx, "INSERT INTO processed_event (id, type) VALUES ('fence', 'test')")
					return err
				})
				if !errors.Is(err, tenancy.ErrLeaseLost) || !errors.Is(global, tenancy.ErrLeaseLost) || nameOf(t, o, pa) != "P" {
					t.Errorf("%s lost: %v, %v, name %q", lost, err, global, nameOf(t, o, pa))
				}
				return nil
			})
			return err
		})
	}
	// Work that outlives its pass has no lease.
	exec(t, o, "DELETE FROM scheduler_lease")
	var kept context.Context
	if _, err := db.WithLease(t.Context(), key("outer"), func(ctx context.Context) error { kept = context.WithoutCancel(ctx); return nil }); err != nil {
		t.Fatal(err)
	}
	if err := rename(db, kept, a, pa, "late", nil); !errors.Is(err, tenancy.ErrLeaseLost) || nameOf(t, o, pa) != "P" {
		t.Errorf("after the pass: %v, name %q", err, nameOf(t, o, pa))
	}
	// A pass that is told to stop commits nothing either, and a savepoint proves nothing by itself.
	ctx, cancel := context.WithCancel(t.Context())
	_, err := db.WithLease(ctx, key("outer"), func(ctx context.Context) error { return rename(db, ctx, a, pa, "stopped", cancel) })
	if !errors.Is(err, context.Canceled) || nameOf(t, o, pa) != "P" {
		t.Errorf("cancelled: %v, name %q", err, nameOf(t, o, pa))
	}
	_, err = db.WithLease(t.Context(), key("outer"), func(ctx context.Context) error {
		return db.WithStore(ctx, a, func(ctx context.Context, tx *tenancy.Tx) error {
			if err := tx.Savepoint(ctx, func(tx *tenancy.Tx) error {
				_, err := tx.Exec(ctx, "UPDATE product SET name = 'saved' WHERE id = $1", pa)
				steal("outer")()
				return err
			}); err != nil {
				t.Errorf("savepoint: %v", err)
			}
			return nil
		})
	})
	if !errors.Is(err, tenancy.ErrLeaseLost) || nameOf(t, o, pa) != "P" {
		t.Errorf("savepoint, then commit: %v, name %q", err, nameOf(t, o, pa))
	}
}

func TestRenewalKeepsTheLease(t *testing.T) {
	a, _, pa, _ := seedTwo(t)
	o, db := testdb.Owner(t), testdb.Open(t, "4")
	exec(t, o, "DELETE FROM scheduler_lease")
	db.SetLeaseTiming(600*time.Millisecond, 100*time.Millisecond)
	if _, err := db.WithLease(t.Context(), key("long"), func(ctx context.Context) error {
		time.Sleep(1500 * time.Millisecond)
		return rename(db, ctx, a, pa, "renewed", nil)
	}); err != nil || nameOf(t, o, pa) != "renewed" {
		t.Errorf("%v, name %q", err, nameOf(t, o, pa))
	}
	// No connection is left for the renewal: the work is stopped, and what it still does is not kept.
	var after error
	_, err := db.WithLease(t.Context(), key("starved"), func(ctx context.Context) error {
		free, err := db.TakeLocksPool(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer free()
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
			t.Error("the pass was not told")
		}
		after = rename(db, context.WithoutCancel(ctx), a, pa, "starved", nil)
		return context.Cause(ctx)
	})
	if !errors.Is(err, tenancy.ErrLeaseLost) || !errors.Is(after, tenancy.ErrLeaseLost) || nameOf(t, o, pa) != "renewed" {
		t.Errorf("starved: %v, %v, name %q", err, after, nameOf(t, o, pa))
	}
}

// wire stands between the engine and the database. It records every statement and can cut the connections.
type wire struct {
	net.Listener
	mu         sync.Mutex
	statements []string
	conns      []net.Conn
}

func newWire(t *testing.T) (*wire, *tenancy.DB) {
	t.Helper()
	app, _ := testdb.Env(t)
	u, err := url.Parse(app)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	w, upstream := &wire{Listener: l}, u.Host
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			s, err := net.Dial("tcp", upstream)
			if err != nil {
				c.Close()
				continue
			}
			w.mu.Lock()
			w.conns = append(w.conns, c, s)
			w.mu.Unlock()
			go func() { _, _ = io.Copy(c, s); c.Close() }()
			go func() { w.record(io.TeeReader(c, s)); s.Close() }()
		}
	}()
	u.Host = l.Addr().String()
	db, err := tenancy.Open(t.Context(), testdb.Config(t, u.String(), "1"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return w, db
}

func (w *wire) record(r io.Reader) {
	started, prepared := false, map[string]string{}
	for {
		kind := []byte{0}
		if started {
			if _, err := io.ReadFull(r, kind); err != nil {
				return
			}
		}
		var n [4]byte
		if _, err := io.ReadFull(r, n[:]); err != nil {
			return
		}
		body := make([]byte, binary.BigEndian.Uint32(n[:])-4)
		if _, err := io.ReadFull(r, body); err != nil {
			return
		}
		if !started {
			started = binary.BigEndian.Uint32(body) == 196608 // a request for TLS comes before the startup message
			continue
		}
		parts := strings.Split(string(body), "\x00")
		w.mu.Lock()
		switch kind[0] {
		case 'Q':
			w.statements = append(w.statements, parts[0])
		case 'P':
			prepared[parts[0]] = parts[1]
		case 'B':
			w.statements = append(w.statements, prepared[parts[1]])
		}
		w.mu.Unlock()
	}
}

func (w *wire) take() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.statements
	w.statements = nil
	return s
}

func (w *wire) cut() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.conns {
		c.Close()
	}
	w.conns = nil
}

func TestStatementsOnTheWire(t *testing.T) {
	a, _, pa, _ := seedTwo(t)
	exec(t, testdb.Owner(t), "DELETE FROM scheduler_lease")
	w, db := newWire(t)
	const set, update = "SELECT set_config('app.current_store', $1, true)", "UPDATE product SET name = $2 WHERE id = $1"
	const check = "SELECT 1 FROM scheduler_lease WHERE name = $1 AND token = $2 AND expires_at > clock_timestamp() FOR SHARE"
	run := func(ctx context.Context) error {
		return errors.Join(rename(db, ctx, a, pa, "x", nil), db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
			_, err := tx.Exec(ctx, "SELECT 1")
			return err
		}))
	}
	if err := run(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Exactly what the engine sent before there were leases.
	if got, want := w.take(), []string{"begin", set, update, "commit", "begin", set, "SELECT 1", "commit"}; !slices.Equal(got, want) {
		t.Errorf("without a lease:\n got %q\nwant %q", got, want)
	}
	if _, err := db.WithLease(t.Context(), key("wire"), func(ctx context.Context) error { w.take(); err := run(ctx); return err }); err != nil {
		t.Fatal(err)
	}
	got := w.take()
	if want := []string{"begin", set, update, check, "commit", "begin", set, "SELECT 1", check, "commit"}; len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
		t.Errorf("with a lease:\n got %q\nwant %q", got, want)
	}
}

func TestListenSurvivesALostConnection(t *testing.T) {
	o := testdb.Owner(t)
	w, db := newWire(t)
	ctx, cancel := context.WithCancel(t.Context())
	got, done := make(chan [2]string, 100), make(chan struct{})
	go func() {
		defer close(done)
		db.Listen(ctx, []string{"tenancy_a", "tenancy_b"}, func(c, p string) { got <- [2]string{c, p} })
	}()
	hears := func(channel, payload string) {
		t.Helper()
		for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			exec(t, o, "SELECT pg_notify($1, $2), pg_notify('tenancy_other', 'x')", channel, payload)
			select {
			case m := <-got:
				if m != [2]string{channel, payload} {
					t.Fatalf("heard %q, want %s %s", m, channel, payload)
				}
				time.Sleep(100 * time.Millisecond)
				for len(got) > 0 {
					<-got
				}
				return
			default:
			}
		}
		t.Fatalf("%s was not heard", channel)
	}
	hears("tenancy_a", "1")
	hears("tenancy_b", `{"slug":"x"}`)
	w.cut()
	hears("tenancy_a", "2")
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("Listen did not end")
	}
	var open int
	for range 50 {
		if err := o.QueryRow(t.Context(), "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND application_name LIKE '%-listen'").Scan(&open); err != nil {
			t.Fatal(err)
		}
		if open == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("%d listener connections left", open)
}

func TestGaugesAndBudget(t *testing.T) {
	db := testdb.Open(t, "3")
	total, parts := db.Budget()
	if parts["requests"] != 3 || parts["listener"] != 1 || total != 3+1+parts["jobs"]+parts["locks"]+parts["advisory"] {
		t.Errorf("%d %v", total, parts)
	}
	if err := db.CheckBudget(t.Context(), total); err != nil {
		t.Error(err)
	}
	if err := db.CheckBudget(t.Context(), total-1); !errors.Is(err, tenancy.ErrOverBudget) {
		t.Errorf("over the budget: %v", err)
	}
	_ = db.WithoutStore(t.Context(), func(ctx context.Context, tx *tenancy.Tx) error {
		if g := db.Gauges()["requests"]; g.Total != 1 || g.Idle != 0 || g.Max != 3 || g.Waiting != 0 {
			t.Errorf("%+v", g)
		}
		return nil
	})
}
