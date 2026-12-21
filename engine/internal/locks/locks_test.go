package locks_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

type ctxT = context.Context

type fixture struct {
	t     *testing.T
	exec  func(sql string, args ...any) error
	query func(sql string, args ...any) (string, error)
	db    *tenancy.DB
	store string
}

func setup(t *testing.T, pool string) fixture {
	t.Helper()
	owner := testdb.Owner(t)
	exec := func(sql string, args ...any) error { _, err := owner.Exec(t.Context(), sql, args...); return err }
	query := func(sql string, args ...any) (s string, err error) {
		err = owner.QueryRow(t.Context(), sql, args...).Scan(&s)
		return s, err
	}
	return fixture{t, exec, query, testdb.Open(t, pool), testdb.Store(t, owner, fmt.Sprintf("locks-%d", time.Now().UnixNano()), "{}")}
}

func (f fixture) one(sql string, args ...any) string {
	f.t.Helper()
	s, err := f.query(sql, args...)
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (f fixture) order() string {
	return f.one(`INSERT INTO "order" (store_id, code) VALUES ($1, gen_random_uuid()::text) RETURNING id::text`, f.store)
}

func (f fixture) license(order string) string {
	return f.one("INSERT INTO license (store_id, app_key, license_key, order_id) VALUES ($1, 'app', gen_random_uuid()::text, $2) RETURNING id::text", f.store, order)
}

const newReservation = "INSERT INTO order_reservation (store_id, order_id, kind, owner_key) VALUES ($1, $2, 'k', gen_random_uuid()::text) RETURNING id::text"

func order(id string) []locks.Subject { return []locks.Subject{locks.OrderSubject{OrderID: id}} }

// waitBlocked returns once a session of this database waits for a lock.
func (f fixture) waitBlocked() {
	f.t.Helper()
	for range 1000 {
		if f.one("SELECT count(*)::text FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'") != "0" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	f.t.Fatal("no session ever waited for a lock")
}

type purchase struct{ StoreID, Environment, OriginalTransactionID string }

// The plans, and the order of the purchase locks, come from the TypeScript planner (testdata/README.md).
func TestPlansMatchTypeScript(t *testing.T) {
	path := os.Getenv("ENGINE_LOCKS_CORPUS")
	if path == "" {
		path = "testdata/plans.jsonl"
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	owner, db := testdb.Owner(t), testdb.Open(t, "4")
	l := locks.New(db)
	n, bad := 0, 0
	sc := bufio.NewScanner(file)
	sc.Buffer(nil, 1<<24)
	for sc.Scan() {
		var r struct {
			Kind, Store string
			Seed        []string
			Subjects    []struct {
				Kind, OrderID, CustomerID, Scope, SourceLicenseID string
				Purchase                                          purchase
				Purchases                                         []purchase
			}
			Out struct{ Licenses, Orders, Reservations, Purchases, Hashes []string }
		}
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		if r.Kind != "plan" {
			continue
		}
		n++
		for _, sql := range r.Seed {
			if _, err := owner.Exec(t.Context(), sql); err != nil {
				t.Fatal(err)
			}
		}
		var subjects []locks.Subject
		for _, s := range r.Subjects {
			switch s.Kind {
			case "order":
				subjects = append(subjects, locks.OrderSubject{OrderID: s.OrderID})
			case "customer":
				subjects = append(subjects, locks.CustomerSubject{CustomerID: s.CustomerID, OrdersOnly: s.Scope == "orders"})
			case "loyalty":
				subjects = append(subjects, locks.LoyaltySubject{CustomerID: s.CustomerID})
			case "checkout":
				subjects = append(subjects, locks.CheckoutSubject{SourceLicenseID: s.SourceLicenseID})
			case "notification":
				subjects = append(subjects, locks.NotificationSubject{Purchase: locks.PurchaseID(s.Purchase)})
			case "link":
				var ps []locks.PurchaseID
				for _, p := range s.Purchases {
					ps = append(ps, locks.PurchaseID(p))
				}
				subjects = append(subjects, locks.LinkSubject{Purchases: ps})
			default:
				t.Fatalf("unknown subject %q", s.Kind)
			}
		}
		var p locks.Plan
		var hashes []string
		err := l.WithLockedSet(t.Context(), r.Store, subjects, func(ctx ctxT, tx *tenancy.Tx, h *locks.Held) error {
			p = h.Plan()
			if err := h.Assert(ctx, tx); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `SELECT ((classid::bigint << 32) | objid::bigint)::text FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid()
				ORDER BY ((classid::bigint << 32) | objid::bigint)`)
			if err != nil {
				return err
			}
			defer rows.Close()
			hashes = nil
			for rows.Next() {
				var s string
				if err := rows.Scan(&s); err != nil {
					return err
				}
				hashes = append(hashes, s)
			}
			return rows.Err()
		})
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, x := range p.Purchases {
			keys = append(keys, x.Key())
		}
		for _, ids := range [][]string{p.LicenseIDs, p.OrderIDs, p.ReservationIDs, keys} {
			slices.Sort(ids)
		}
		if !slices.Equal(p.LicenseIDs, r.Out.Licenses) || !slices.Equal(p.OrderIDs, r.Out.Orders) || !slices.Equal(p.ReservationIDs, r.Out.Reservations) ||
			!slices.Equal(keys, r.Out.Purchases) || !slices.Equal(hashes, r.Out.Hashes) {
			if bad++; bad <= 5 {
				t.Errorf("%+v\n got: %+v %v %v\nwant: %+v", r.Subjects, p, keys, hashes, r.Out)
			}
		}
	}
	if err := sc.Err(); err != nil || n == 0 {
		t.Fatalf("%d plans, %v", n, err)
	}
	t.Logf("%d plans, %d mismatches", n, bad)
}

func TestHeldIsTiedToItsTransaction(t *testing.T) {
	f := setup(t, "3")
	l := locks.New(f.db)
	o := f.order()
	var notHeld *locks.NotHeldError
	refused := func(what string, err error) {
		t.Helper()
		if !errors.As(err, &notHeld) {
			t.Errorf("%s: got %v, want NotHeldError", what, err)
		}
	}
	var escaped *locks.Held
	var escapedTx *tenancy.Tx
	err := l.WithLockedSet(t.Context(), f.store, order(o), func(ctx ctxT, tx *tenancy.Tx, h *locks.Held) error {
		escaped, escapedTx = h, tx
		if err := h.Check(tx); err != nil || locks.Current(ctx, tx) != h {
			t.Errorf("the set is not usable on its own transaction: %v", err)
		}
		err := f.db.WithStore(ctx, f.store, func(ctx ctxT, other *tenancy.Tx) error {
			refused("another open transaction", h.Check(other))
			if locks.Current(ctx, other) != nil {
				t.Error("the set leaked into another transaction")
			}
			return nil
		})
		if err != nil {
			return err
		}
		if err := tx.Savepoint(ctx, func(sp *tenancy.Tx) error { refused("a bare savepoint", h.Check(sp)); return nil }); err != nil {
			return err
		}
		var inner *locks.Held
		if err := h.Savepoint(ctx, tx, func(ctx ctxT, sp *tenancy.Tx, in *locks.Held) error {
			inner = in
			if locks.Current(ctx, sp) != in {
				t.Error("the savepoint does not see its set")
			}
			return in.Check(sp)
		}); err != nil {
			return err
		}
		refused("a savepoint's Held outside it", inner.Check(tx))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	refused("after the transaction", escaped.Check(escapedTx))
	refused("zero value", (&locks.Held{}).Check(escapedTx))
	refused("zero value, no transaction", (&locks.Held{}).Check(nil))
	refused("nil", (*locks.Held)(nil).Check(escapedTx))
}

// A row that joins the order while the set waits for the order row restarts the whole set, which then holds it.
func TestGrowthRestartsWithTheNewRows(t *testing.T) {
	for name, opts := range map[string][]locks.Option{"default": nil, "must commit": {locks.MustCommit(), locks.MaxRestarts(0)}} {
		t.Run(name, func(t *testing.T) {
			f := setup(t, "4")
			l := locks.New(f.db)
			o := f.order()
			first := f.license(o)
			locked, done := make(chan struct{}), make(chan error, 1)
			go func() {
				done <- f.db.WithStore(t.Context(), f.store, func(ctx ctxT, tx *tenancy.Tx) error {
					if err := l.LockOrderRowsInTx(ctx, tx, []string{o}); err != nil {
						return err
					}
					close(locked)
					if err := waitBlockedOn(ctx, f.db, f.store); err != nil {
						return err
					}
					if _, err := tx.Exec(ctx, "INSERT INTO license (store_id, app_key, license_key, order_id) VALUES ($1, 'app', gen_random_uuid()::text, $2)", f.store, o); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, newReservation, f.store, o)
					return err
				})
			}()
			<-locked
			runs := 0
			var plan locks.Plan
			err := l.WithLockedSet(t.Context(), f.store, order(o), func(_ ctxT, _ *tenancy.Tx, h *locks.Held) error { runs++; plan = h.Plan(); return nil }, opts...)
			if err := errors.Join(err, <-done); err != nil {
				t.Fatal(err)
			}
			if runs != 1 || len(plan.LicenseIDs) != 2 || len(plan.ReservationIDs) != 1 || !slices.Contains(plan.LicenseIDs, first) {
				t.Fatalf("fn ran %d times with plan %+v", runs, plan)
			}
		})
	}
}

// waitBlockedOn returns once another session waits for a lock.
func waitBlockedOn(ctx ctxT, db *tenancy.DB, store string) error {
	for range 1000 {
		var waiting int
		if err := db.WithStore(ctx, store, func(ctx ctxT, tx *tenancy.Tx) error {
			return tx.QueryRow(ctx, "SELECT count(*) FROM pg_locks WHERE NOT granted").Scan(&waiting)
		}); err != nil || waiting > 0 {
			return err
		}
		time.Sleep(5 * time.Millisecond)
	}
	return errors.New("no session ever waited for a lock")
}

func TestEndlessGrowthIsBounded(t *testing.T) {
	f := setup(t, "2")
	o := f.order()
	plans := 0
	l := locks.New(f.db, func(ctxT, *tenancy.Tx, locks.Subject) (locks.Plan, error) {
		plans++
		return locks.Plan{LicenseIDs: []string{fmt.Sprintf("00000000-0000-4000-8000-%012d", plans)}}, nil
	})
	never := func(ctxT, *tenancy.Tx, *locks.Held) error { t.Error("fn ran on an unstable set"); return nil }
	if err := l.WithLockedSet(t.Context(), f.store, order(o), never); !errors.Is(err, locks.ErrUnstable) || plans != 5 {
		t.Fatalf("got %v after %d plans, want ErrUnstable after 1 + 4", err, plans)
	}
	var grew *locks.GrewError
	err := f.db.WithStore(t.Context(), f.store, func(ctx ctxT, tx *tenancy.Tx) error {
		return l.WithLockedSetInTx(ctx, tx, order(o), never)
	})
	if !errors.As(err, &grew) {
		t.Fatalf("in a caller's transaction: got %v, want GrewError", err)
	}
	boom := errors.New("policy down")
	l = locks.New(f.db, func(ctxT, *tenancy.Tx, locks.Subject) (locks.Plan, error) { return locks.Plan{}, boom })
	if err := l.WithLockedSet(t.Context(), f.store, order(o), never); !errors.Is(err, boom) {
		t.Fatalf("a failing contributor: %v", err)
	}
}

func TestTransientFailuresRestart(t *testing.T) {
	f := setup(t, "2")
	l := locks.New(f.db)
	o := f.order()
	raise := func(ctx ctxT, tx *tenancy.Tx, code string) error {
		_, err := tx.Exec(ctx, "DO $$ BEGIN RAISE EXCEPTION 'x' USING ERRCODE = '"+code+"'; END $$")
		return err
	}
	for _, c := range []struct {
		code     string
		failures int
		opts     []locks.Option
		runs     int
		state    string
		unstable bool
	}{
		{"40P01", 2, nil, 3, "", false},
		{"40001", 1, []locks.Option{locks.MustCommit()}, 2, "", false},
		{"40P01", 99, []locks.Option{locks.MustCommit(), locks.MaxRestarts(2)}, 3, "40P01", false},
		{"40001", 99, nil, 4, "40001", false},
		{"55P03", 2, nil, 3, "", false},
		{"55P03", 99, nil, 4, "", true},
		{"55P03", 99, []locks.Option{locks.MustCommit()}, 1, "55P03", false},
		{"23505", 99, nil, 1, "23505", false},
	} {
		runs := 0
		err := l.WithLockedSet(t.Context(), f.store, order(o), func(ctx ctxT, tx *tenancy.Tx, _ *locks.Held) error {
			if runs++; runs <= c.failures {
				if _, err := tx.Exec(ctx, `UPDATE "order" SET grand_total = grand_total + 1 WHERE id = $1`, o); err != nil {
					return err
				}
				return raise(ctx, tx, c.code)
			}
			return nil
		}, c.opts...)
		if runs != c.runs || tenancy.SQLState(err) != c.state || errors.Is(err, locks.ErrUnstable) != c.unstable {
			t.Errorf("%s x%d: %d runs, %v", c.code, c.failures, runs, err)
		}
	}
	if got := f.one(`SELECT grand_total::text FROM "order" WHERE id = $1`, o); got != "0" {
		t.Fatalf("a failed run left %s behind", got)
	}
}

// While another session holds the order past lock_timeout, an ordinary set gives up and a must-commit set waits, even
// after its caller has gone away.
func TestMustCommitOutwaitsLockTimeoutAndCancellation(t *testing.T) {
	f := setup(t, "4")
	l := locks.New(f.db)
	o := f.order()
	locked, release := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := f.db.WithStore(t.Context(), f.store, func(ctx ctxT, tx *tenancy.Tx) error {
			err := l.LockOrderRowsInTx(ctx, tx, []string{o})
			close(locked)
			<-release
			return err
		}); err != nil {
			t.Error(err)
		}
	})
	<-locked
	ctx, cancel := context.WithCancel(t.Context())
	recorded := false
	wg.Go(func() {
		if err := l.WithLockedSet(ctx, f.store, order(o), func(ctxT, *tenancy.Tx, *locks.Held) error { recorded = true; return nil }, locks.MustCommit()); err != nil {
			t.Error(err)
		}
	})
	f.waitBlocked()
	cancel()
	err := l.WithLockedSet(t.Context(), f.store, order(o), func(ctxT, *tenancy.Tx, *locks.Held) error { return nil }, locks.MaxRestarts(0))
	if !errors.Is(err, locks.ErrUnstable) {
		t.Errorf("past lock_timeout: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	close(release)
	wg.Wait()
	if !recorded {
		t.Fatal("the must-commit work was lost")
	}
}

func TestInTransactionFormReusesACoveringSet(t *testing.T) {
	f := setup(t, "2")
	l := locks.New(f.db)
	a, b := f.order(), f.order()
	f.license(a)
	err := l.WithLockedSet(t.Context(), f.store, order(a), func(ctx ctxT, tx *tenancy.Tx, outer *locks.Held) error {
		if err := l.WithLockedSetInTx(ctx, tx, order(strings.ToUpper(a)), func(_ ctxT, _ *tenancy.Tx, h *locks.Held) error {
			if h != outer {
				t.Error("a covering set was not reused")
			}
			return nil
		}); err != nil {
			return err
		}
		if covered, err := l.Covers(ctx, tx, order(b)); err != nil || covered {
			t.Errorf("the set of one order covers another: %v", err)
		}
		if err := l.WithLockedSetInTx(ctx, tx, order(b), func(ctx ctxT, tx *tenancy.Tx, h *locks.Held) error {
			if h == outer || !slices.Equal(h.Plan().OrderIDs, []string{b}) || locks.Current(ctx, tx) != h {
				t.Errorf("uncovered order: plan %+v", h.Plan())
			}
			return h.Check(tx)
		}); err != nil {
			return err
		}
		// A reservation this transaction inserts is growth until it is adopted, and is forgotten with its savepoint.
		add := func(ctx ctxT, tx *tenancy.Tx) error {
			var id string
			if err := tx.QueryRow(ctx, newReservation, f.store, a).Scan(&id); err != nil {
				return err
			}
			if covered, err := l.Covers(ctx, tx, order(a)); err != nil || covered {
				t.Errorf("an unadopted reservation is covered: %v", err)
			}
			locks.AdoptCreatedReservation(ctx, tx, a, id)
			if covered, err := l.Covers(ctx, tx, order(a)); err != nil || !covered {
				t.Errorf("an adopted reservation is not covered: %v", err)
			}
			return nil
		}
		undo := errors.New("undo")
		if err := locks.Savepoint(ctx, tx, func(ctx ctxT, sp *tenancy.Tx) error { return errors.Join(add(ctx, sp), undo) }); !errors.Is(err, undo) {
			return err
		}
		if n := len(outer.Plan().ReservationIDs); n != 0 {
			t.Errorf("%d reservations survived the rollback", n)
		}
		if err := locks.Savepoint(ctx, tx, add); err != nil {
			return err
		}
		if n := len(outer.Plan().ReservationIDs); n != 1 {
			t.Errorf("%d reservations adopted, want 1", n)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// On a plain transaction the rows stay locked until that transaction ends, not just until fn returns.
	err = f.db.WithStore(t.Context(), f.store, func(ctx ctxT, tx *tenancy.Tx) error {
		if err := l.WithLockedSetInTx(ctx, tx, order(a), func(ctxT, *tenancy.Tx, *locks.Held) error { return nil }); err != nil {
			return err
		}
		err := f.exec(`SELECT 1 FROM "order" WHERE id = $1 FOR UPDATE NOWAIT`, a)
		if tenancy.SQLState(err) != "55P03" {
			t.Errorf("the order row is free while the transaction is open: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Workflows over the same orders and purchases in opposite orders all finish, one at a time. A deadlock would be
// hidden by the restart, so the planner is counted: each workflow plans once before and once under the locks.
func TestOppositeOrderWritersNeverDeadlock(t *testing.T) {
	// Shared purchases would serialise the workflows before they reach a row, so the row order needs its own run.
	t.Run("rows", func(t *testing.T) { oppositeWriters(t, false) })
	t.Run("purchases and rows", func(t *testing.T) { oppositeWriters(t, true) })
}

func oppositeWriters(t *testing.T, withPurchases bool) {
	f := setup(t, "16")
	var plans atomic.Int32
	l := locks.New(f.db, func(ctxT, *tenancy.Tx, locks.Subject) (locks.Plan, error) { plans.Add(1); return locks.Plan{}, nil })
	a, b := f.order(), f.order()
	f.license(a)
	f.license(b)
	purchases := []locks.PurchaseID{{StoreID: f.store, Environment: "Sandbox", OriginalTransactionID: "1"}, {StoreID: f.store, Environment: "Sandbox", OriginalTransactionID: "2"}}
	if !withPurchases {
		purchases = nil
	}
	var runs, inside, overlap atomic.Int32
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			subjects := []locks.Subject{locks.LinkSubject{Purchases: slices.Clone(purchases)}, locks.OrderSubject{OrderID: a}, locks.OrderSubject{OrderID: b}}
			ids := []string{a, b}
			if i%2 == 1 {
				slices.Reverse(subjects)
				slices.Reverse(ids)
				slices.Reverse(subjects[2].(locks.LinkSubject).Purchases)
			}
			err := l.WithLockedSet(t.Context(), f.store, subjects, func(ctx ctxT, tx *tenancy.Tx, h *locks.Held) error {
				runs.Add(1)
				if inside.Add(1) > 1 {
					overlap.Add(1)
				}
				defer inside.Add(-1)
				for _, id := range ids {
					if _, err := tx.Exec(ctx, `UPDATE "order" SET grand_total = grand_total + 1 WHERE id = $1`, id); err != nil {
						return err
					}
				}
				return h.Assert(ctx, tx)
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := plans.Load(); n != 16*2*3 {
		t.Errorf("%d subject plans, want %d: a workflow restarted", n, 16*2*3)
	}
	raw, err := os.ReadFile("testdata/races.json")
	if err != nil {
		t.Fatal(err)
	}
	var want struct {
		Opposite struct {
			Won  int32
			Rows []struct {
				GrandTotal int `json:"grand_total"`
			}
		}
	}
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	total := fmt.Sprintf("%d,%d", want.Opposite.Rows[0].GrandTotal, want.Opposite.Rows[1].GrandTotal)
	if got := f.one(`SELECT string_agg(grand_total::text, ',') FROM "order" WHERE store_id = $1`, f.store); got != total || runs.Load() != want.Opposite.Won || overlap.Load() != 0 {
		t.Fatalf("totals %s (want %s), %d runs, %d overlaps", got, total, runs.Load(), overlap.Load())
	}
}

func TestStoreScopeAndLookup(t *testing.T) {
	f := setup(t, "2")
	l := locks.New(f.db)
	o := f.order()
	code := f.one(`SELECT code FROM "order" WHERE id = $1`, o)
	if id, found, err := locks.OrderIDByCode(t.Context(), f.db, f.store, code); err != nil || !found || id != o {
		t.Fatalf("%s %t %v", id, found, err)
	}
	if _, found, err := locks.OrderIDByCode(t.Context(), f.db, f.store, "nope"); err != nil || found {
		t.Fatalf("%t %v", found, err)
	}
	if err := l.WithLockedSet(t.Context(), f.store, []locks.Subject{nil}, func(ctxT, *tenancy.Tx, *locks.Held) error { return nil }); err == nil {
		t.Fatal("an unknown subject was planned as nothing")
	}
}
