package tenancy_test

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func seedTwo(t *testing.T) (a, b, productA, productB string) {
	t.Helper()
	o := testdb.Owner(t)
	if _, err := o.Exec(t.Context(), "TRUNCATE store CASCADE"); err != nil {
		t.Fatal(err)
	}
	a, b = testdb.Store(t, o, "tenant-a", "{}"), testdb.Store(t, o, "tenant-b", "{}")
	for store, id := range map[string]*string{a: &productA, b: &productB} {
		if err := o.QueryRow(t.Context(), "INSERT INTO product(store_id,slug,name,status) VALUES($1,'same-slug','P','active') RETURNING id::text", store).Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	return
}

// One pooled connection serves alternating tenants: neither ever sees the other's row, and the setting does not survive
// the transaction that made it.
func TestAlternatingTenantsOnOneConnection(t *testing.T) {
	a, b, pa, pb := seedTwo(t)
	db := testdb.Open(t, "1")
	pids := map[int]bool{}
	for i := range 20 {
		store, want := a, pa
		if i%2 == 1 {
			store, want = b, pb
		}
		err := db.WithStore(t.Context(), store, func(ctx context.Context, tx *tenancy.Tx) error {
			var id string
			var n, pid int
			if err := tx.QueryRow(ctx, "SELECT min(id::text), count(*), pg_backend_pid() FROM product").Scan(&id, &n, &pid); err != nil {
				return err
			}
			if id != want || n != 1 {
				t.Fatalf("round %d: saw %s (%d rows), want only %s", i, id, n, want)
			}
			pids[pid] = true
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(pids) != 1 {
		t.Fatalf("used %d connections; the test must reuse one", len(pids))
	}
}

// Naming another store's id, for reading or writing, touches nothing.
func TestCrossStoreIDs(t *testing.T) {
	a, b, _, pb := seedTwo(t)
	db := testdb.Open(t, "2")
	err := db.WithStore(t.Context(), a, func(ctx context.Context, tx *tenancy.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM product WHERE id = $1", pb).Scan(&n); err != nil {
			return err
		}
		upd, err := tx.Exec(ctx, "UPDATE product SET name = 'stolen' WHERE id = $1", pb)
		if err != nil {
			return err
		}
		del, err := tx.Exec(ctx, "DELETE FROM product WHERE id = $1", pb)
		if n != 0 || upd != 0 || del != 0 {
			t.Fatalf("store A reached store B's product: read %d, updated %d, deleted %d", n, upd, del)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = db.WithStore(t.Context(), a, func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, "INSERT INTO product(store_id,slug,name,status) VALUES($1,'planted','P','active')", b)
		return err
	})
	if tenancy.SQLState(err) != "42501" {
		t.Fatalf("inserting a row for another store: got %v, want an RLS refusal", err)
	}
}

func TestJobScopeIsStillTenantScoped(t *testing.T) {
	a, _, pa, _ := seedTwo(t)
	db := testdb.Open(t, "1")
	err := db.WithStore(tenancy.JobScope(t.Context()), a, func(ctx context.Context, tx *tenancy.Tx) error {
		var id, app, timeout string
		if err := tx.QueryRow(ctx, "SELECT min(id::text), current_setting('application_name'), current_setting('statement_timeout') FROM product").Scan(&id, &app, &timeout); err != nil {
			return err
		}
		if id != pa || !strings.HasSuffix(app, "-jobs") || timeout != "2min" {
			t.Fatalf("job transaction: product %s, pool %s, statement_timeout %s", id, app, timeout)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCommitRollbackAndAfterCommit(t *testing.T) {
	a, _, pa, _ := seedTwo(t)
	db := testdb.Open(t, "1")
	name := func() (s string) {
		if err := db.WithStore(t.Context(), a, func(ctx context.Context, tx *tenancy.Tx) error {
			return tx.QueryRow(ctx, "SELECT name FROM product WHERE id=$1", pa).Scan(&s)
		}); err != nil {
			t.Fatal(err)
		}
		return
	}
	boom := errors.New("boom")
	ran := []string{}
	write := func(v string, result error) error {
		return db.WithStore(t.Context(), a, func(ctx context.Context, tx *tenancy.Tx) error {
			tx.AfterCommit(func() { ran = append(ran, v) })
			if _, err := tx.Exec(ctx, "UPDATE product SET name=$2 WHERE id=$1", pa, v); err != nil {
				return err
			}
			spErr := tx.Savepoint(ctx, func(sp *tenancy.Tx) error {
				sp.AfterCommit(func() { ran = append(ran, "dropped") })
				if _, err := sp.Exec(ctx, "UPDATE product SET name='savepoint' WHERE id=$1", pa); err != nil {
					return err
				}
				return boom
			})
			if !errors.Is(spErr, boom) {
				t.Fatalf("savepoint error: %v", spErr)
			}
			return result
		})
	}
	if err := write("rolled back", boom); !errors.Is(err, boom) || name() != "P" {
		t.Fatalf("rollback: err %v, name %s", err, name())
	}
	func() {
		defer func() { _ = recover() }()
		_ = db.WithStore(t.Context(), a, func(ctx context.Context, tx *tenancy.Tx) error {
			_, _ = tx.Exec(ctx, "UPDATE product SET name='panicked' WHERE id=$1", pa)
			panic("handler panic")
		})
	}()
	if name() != "P" {
		t.Fatalf("a panicking handler committed: %s", name())
	}
	if err := write("kept", nil); err != nil || name() != "kept" {
		t.Fatalf("commit: err %v, name %s", err, name())
	}
	if strings.Join(ran, ",") != "kept" {
		t.Fatalf("after-commit work ran for %v, want only the committed transaction", ran)
	}
}

func TestPoolBusyIsDistinguishable(t *testing.T) {
	a, _, _, _ := seedTwo(t)
	db := testdb.Open(t, "1")
	err := db.WithStore(t.Context(), a, func(ctx context.Context, _ *tenancy.Tx) error {
		return db.WithStore(ctx, a, func(context.Context, *tenancy.Tx) error { return nil })
	})
	if !errors.Is(err, tenancy.ErrPoolBusy) {
		t.Fatalf("got %v, want ErrPoolBusy", err)
	}
}

// A database that does not answer in time is busy, whether the wait for a connection ends first or the attempt to open one.
func TestSilentDatabaseIsBusy(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	c := testdb.Config(t, "postgres://nobody@"+silent.Addr().String()+"/silent_test?sslmode=disable", "1")
	c.PoolConnTimeout = 100 * time.Millisecond
	db, err := tenancy.Open(t.Context(), c, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for range 20 {
		err := db.WithStore(t.Context(), "00000000-0000-4000-8000-000000000000", func(context.Context, *tenancy.Tx) error { return nil })
		if !errors.Is(err, tenancy.ErrPoolBusy) {
			t.Fatalf("got %v, want ErrPoolBusy", err)
		}
	}
}

// A shortage of connections is counted, and told once: not for every request that waits, and not for a caller that gave up at once.
func TestLongWaitsForAConnectionAreTold(t *testing.T) {
	a, _, _, _ := seedTwo(t)
	var out lockedBuffer
	c := testdb.Config(t, os.Getenv("ENGINE_TEST_DATABASE_URL"), "1")
	c.PoolConnTimeout = 1200 * time.Millisecond
	db, err := tenancy.Open(t.Context(), c, slog.New(slog.NewTextHandler(&out, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	nothing := func(context.Context, *tenancy.Tx) error { return nil }
	if err := db.WithStore(t.Context(), a, func(ctx context.Context, _ *tenancy.Tx) error {
		short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		_ = db.WithStore(short, a, nothing)
		if n := db.Gauges()["requests"].LongWaits; n != 0 {
			t.Errorf("%d long waits after one of 50 ms", n)
		}
		var all sync.WaitGroup
		for range 3 {
			all.Go(func() { _ = db.WithStore(ctx, a, nothing) })
		}
		all.Wait()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n := db.Gauges()["requests"].LongWaits; n != 3 {
		t.Errorf("%d long waits, want 3", n)
	}
	if told := out.String(); strings.Count(told, "wait for a database connection") != 1 || !strings.Contains(told, "pool=requests") {
		t.Errorf("the log says %q", told)
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestAdvisoryLocksExcludeAndRelease(t *testing.T) {
	db := testdb.Open(t, "8")
	var mu sync.Mutex
	active, peak := 0, 0
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			// Keys are passed in opposite orders on purpose: they are taken in lexical order, so this cannot deadlock.
			keys := []string{"refund:x", "pay:x"}
			if err := db.WithAdvisoryLocks(t.Context(), keys, func(context.Context) error {
				mu.Lock()
				active++
				peak = max(peak, active)
				mu.Unlock()
				time.Sleep(10 * time.Millisecond)
				mu.Lock()
				active--
				mu.Unlock()
				return nil
			}); err != nil && !errors.Is(err, tenancy.ErrPoolBusy) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if peak != 1 {
		t.Fatalf("%d workflows held the same lock at once", peak)
	}
	var held int
	if err := testdb.Owner(t).QueryRow(t.Context(), "SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND database=(SELECT oid FROM pg_database WHERE datname=current_database())").Scan(&held); err != nil || held != 0 {
		t.Fatalf("%d advisory locks left behind (err %v)", held, err)
	}
}

func TestPrivilegedRoleIsRefused(t *testing.T) {
	_, owner := testdb.Env(t)
	db, err := tenancy.Open(t.Context(), testdb.Config(t, owner, "1"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.AssertUnprivileged(t.Context()); err == nil {
		t.Fatal("a superuser role was accepted")
	}
	if err := testdb.Open(t, "1").AssertUnprivileged(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// Without a store, tenant tables are empty and closed, including on a connection that has just served a tenant.
func TestWithoutStoreReachesNoTenant(t *testing.T) {
	a, _, pa, _ := seedTwo(t)
	db := testdb.Open(t, "1")
	if err := db.WithStore(t.Context(), a, func(context.Context, *tenancy.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	err := db.WithoutStore(t.Context(), func(ctx context.Context, tx *tenancy.Tx) error {
		var products, stores int
		if err := tx.QueryRow(ctx, "SELECT (SELECT count(*) FROM product), (SELECT count(*) FROM store)").Scan(&products, &stores); err != nil {
			return err
		}
		upd, err := tx.Exec(ctx, "UPDATE product SET name='x' WHERE id=$1", pa)
		if products != 0 || upd != 0 || stores != 2 {
			t.Fatalf("saw %d products, updated %d, saw %d stores", products, upd, stores)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = db.WithoutStore(t.Context(), func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, "INSERT INTO product(store_id,slug,name,status) VALUES($1,'planted','P','active')", a)
		return err
	})
	if tenancy.SQLState(err) != "42501" {
		t.Fatalf("inserting a tenant row without a store: got %v, want an RLS refusal", err)
	}
	if err := db.WithStore(t.Context(), "", func(context.Context, *tenancy.Tx) error { return nil }); err == nil {
		t.Fatal("WithStore accepted an empty store id")
	}
}
