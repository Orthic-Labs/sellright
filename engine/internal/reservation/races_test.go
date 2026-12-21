package reservation_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// outcome is what the TypeScript engine reached in the same race (testdata/races.json).
func outcome(t *testing.T, name string, into any) {
	t.Helper()
	raw, err := os.ReadFile("testdata/races.json")
	if err != nil {
		t.Fatal(err)
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(all[name], into); err != nil {
		t.Fatal(err)
	}
}

type fixture struct {
	db     *tenancy.DB
	locker *locks.Locker
	s      *reservation.Service
	store  string
	exec   func(sql string, args ...any)
	one    func(sql string, args ...any) string
}

func setup(t *testing.T, pool string, p ...reservation.Projection) fixture {
	t.Helper()
	owner, db := testdb.Owner(t), testdb.Open(t, pool)
	f := fixture{db: db, locker: locks.New(db)}
	f.s = service(t, db, f.locker, p...)
	f.exec = func(sql string, args ...any) {
		t.Helper()
		if _, err := owner.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	f.one = func(sql string, args ...any) (s string) {
		t.Helper()
		if err := owner.QueryRow(t.Context(), sql, args...).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	f.store = testdb.Store(t, owner, fmt.Sprintf("race-%d", time.Now().UnixNano()), "{}")
	return f
}

func (f fixture) order(state string) string {
	return f.one(`INSERT INTO "order" (store_id, code, state) VALUES ($1, gen_random_uuid()::text, $2::text::order_state) RETURNING id::text`, f.store, state)
}

func (f fixture) under(ctx context.Context, orderID string, fn func(context.Context, *tenancy.Tx, *locks.Held) error) error {
	return f.locker.WithLockedSet(ctx, f.store, []locks.Subject{locks.OrderSubject{OrderID: orderID}}, fn)
}

func TestOneOwnerUnderConcurrentOrders(t *testing.T) {
	f := setup(t, "12")
	var orders []string
	for range 12 {
		orders = append(orders, f.order("PendingPayment"))
	}
	var won, conflicts atomic.Int32
	var wg sync.WaitGroup
	for _, o := range orders {
		wg.Go(func() {
			err := f.under(t.Context(), o, func(ctx context.Context, tx *tenancy.Tx, h *locks.Held) error {
				_, err := f.s.Reserve(ctx, tx, h, reservation.Request{OrderID: o, Kind: "k", OwnerKey: "one"})
				return err
			})
			var conflict *reservation.ConflictError
			switch {
			case err == nil:
				won.Add(1)
			case errors.As(err, &conflict) && conflict.Reason == reservation.ConflictLiveOwner:
				conflicts.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	var want struct{ Won, Conflicts int32 }
	outcome(t, "owner", &want)
	if won.Load() != want.Won || conflicts.Load() != want.Conflicts {
		t.Fatalf("won %d, conflicts %d; TypeScript %+v", won.Load(), conflicts.Load(), want)
	}
	if n := f.one("SELECT count(*)::text FROM order_reservation WHERE store_id = $1 AND state = 'held'", f.store); n != "1" {
		t.Fatalf("%s live holds", n)
	}
}

func TestSettlementsRaceACancelPath(t *testing.T) {
	f := setup(t, "12")
	o := f.order("Paid")
	f.exec("INSERT INTO order_reservation (store_id, order_id, kind, owner_key) VALUES ($1, $2, 'k', 'x'), ($1, $2, 'k', 'y')", f.store, o)
	var consumed, won atomic.Int32
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			var err error
			if i%3 != 0 {
				n := 0
				err = f.db.WithStore(t.Context(), f.store, func(ctx context.Context, tx *tenancy.Tx) error {
					rows, err := f.s.ConsumeForSettlement(ctx, tx, reservation.Settlement{OrderID: o, OperationID: fmt.Sprint("op", i)})
					n = len(rows)
					return err
				})
				if err == nil {
					consumed.Add(int32(n))
				}
			} else {
				err = f.under(t.Context(), o, func(ctx context.Context, tx *tenancy.Tx, h *locks.Held) error {
					_, _, err := f.s.Release(ctx, tx, h, o, "cancel", false)
					return err
				})
			}
			if err != nil {
				t.Error(err)
				return
			}
			won.Add(1)
		})
	}
	wg.Wait()
	var want struct {
		Won, Consumed int32
		Rows          []struct{ State string }
	}
	outcome(t, "settle", &want)
	if won.Load() != want.Won || consumed.Load() != want.Consumed {
		t.Fatalf("won %d, consumed %d; TypeScript %+v", won.Load(), consumed.Load(), want)
	}
	if got := f.one("SELECT string_agg(state, ',') FROM order_reservation WHERE order_id = $1", o); got != want.Rows[0].State+","+want.Rows[1].State {
		t.Fatalf("final states %s", got)
	}
}

func TestParallelRefundsReleaseOnce(t *testing.T) {
	f := setup(t, "10")
	o := f.order("Refunded")
	f.exec(`INSERT INTO order_reservation (store_id, order_id, kind, owner_key, state, consumed_at, provider_terminal_at, release_on_full_refund)
		VALUES ($1, $2, 'k', 'x', 'consumed', now(), now(), true)`, f.store, o)
	var released atomic.Int32
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			err := f.db.WithStore(t.Context(), f.store, func(ctx context.Context, tx *tenancy.Tx) error {
				rows, _, err := f.s.ReleaseOnFullRefundInSet(ctx, tx, o, nil)
				released.Add(int32(len(rows)))
				return err
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	var want struct{ Released int32 }
	outcome(t, "refund", &want)
	if released.Load() != want.Released {
		t.Fatalf("released %d times; TypeScript %d", released.Load(), want.Released)
	}
}

// Nothing in either engine acts on expires_at: a past expiry neither frees the owner nor stops the hold from being
// consumed. A caller that relies on expiry must release the hold itself.
func TestAPastExpiryStillHolds(t *testing.T) {
	f := setup(t, "2")
	first, second := f.order("PendingPayment"), f.order("PendingPayment")
	past := time.Now().Add(-time.Hour)
	reserve := func(o string, expires *time.Time) (row reservation.Row, err error) {
		err = f.under(t.Context(), o, func(ctx context.Context, tx *tenancy.Tx, h *locks.Held) error {
			row, err = f.s.Reserve(ctx, tx, h, reservation.Request{OrderID: o, Kind: "k", OwnerKey: "e", ExpiresAt: expires})
			return err
		})
		return row, err
	}
	row, err := reserve(first, &past)
	if err != nil || row.ExpiresAt == nil || !row.ExpiresAt.Equal(past.Truncate(time.Millisecond)) {
		t.Fatalf("%+v, %v", row, err)
	}
	var conflict *reservation.ConflictError
	if _, err := reserve(second, nil); !errors.As(err, &conflict) || conflict.Reason != reservation.ConflictLiveOwner {
		t.Fatalf("an expired hold gave its owner away: %v", err)
	}
}

// A Held from one transaction is refused by every mutator on another, before any row changes.
func TestMutatorsRefuseAForeignHeld(t *testing.T) {
	f := setup(t, "2")
	o := f.order("Cancelled")
	f.exec("INSERT INTO order_reservation (store_id, order_id, kind, owner_key, release_on_full_refund) VALUES ($1, $2, 'k', 'x', true)", f.store, o)
	var escaped *locks.Held
	if err := f.under(t.Context(), o, func(_ context.Context, _ *tenancy.Tx, h *locks.Held) error { escaped = h; return nil }); err != nil {
		t.Fatal(err)
	}
	for _, held := range []*locks.Held{escaped, {}, nil} {
		for name, call := range map[string]func(context.Context, *tenancy.Tx) error{
			"Reserve": func(ctx context.Context, tx *tenancy.Tx) error {
				_, err := f.s.Reserve(ctx, tx, held, reservation.Request{OrderID: o, Kind: "k", OwnerKey: "z"})
				return err
			},
			"Consume": func(ctx context.Context, tx *tenancy.Tx) error {
				_, err := f.s.Consume(ctx, tx, held, reservation.Settlement{OrderID: o})
				return err
			},
			"RequestRelease": func(ctx context.Context, tx *tenancy.Tx) error {
				_, err := f.s.RequestRelease(ctx, tx, held, o, "r")
				return err
			},
			"SettleRelease": func(ctx context.Context, tx *tenancy.Tx) error {
				_, err := f.s.SettleRelease(ctx, tx, held, o, false)
				return err
			},
			"Release": func(ctx context.Context, tx *tenancy.Tx) error {
				_, _, err := f.s.Release(ctx, tx, held, o, "r", false)
				return err
			},
			"FullRefund": func(ctx context.Context, tx *tenancy.Tx) error {
				_, err := f.s.ReleaseOnFullRefund(ctx, tx, held, o)
				return err
			},
			"OrDefer": func(ctx context.Context, tx *tenancy.Tx) error {
				_, _, err := f.s.ReleaseOnFullRefundOrDefer(ctx, tx, held, o, nil)
				return err
			},
			"Override": func(ctx context.Context, tx *tenancy.Tx) error {
				_, err := f.s.OverrideRelease(ctx, tx, held, o, "long enough reason")
				return err
			},
			"Purge": func(ctx context.Context, tx *tenancy.Tx) error { _, err := f.s.Purge(ctx, tx, held, o); return err },
		} {
			err := f.db.WithStore(t.Context(), f.store, func(ctx context.Context, tx *tenancy.Tx) error {
				if e := call(ctx, tx); !isNotHeld(e) {
					t.Errorf("%s accepted a foreign Held: %v", name, e)
				}
				return nil
			})
			if err != nil {
				t.Error(name, err)
			}
		}
	}
	if got := f.one("SELECT string_agg(owner_key || state || (release_requested_at IS NULL), ',') FROM order_reservation WHERE order_id = $1", o); got != "xheldtrue" {
		t.Fatalf("rows changed: %s", got)
	}
}

func isNotHeld(err error) bool { var e *locks.NotHeldError; return errors.As(err, &e) }

func TestNewRefusesMissingParts(t *testing.T) {
	db := testdb.Open(t, "1")
	if _, err := reservation.New(db, locks.New(db), nil, quiet); err == nil {
		t.Fatal("no credit releaser, no error")
	}
	p := projections()[0]
	if _, err := reservation.New(db, locks.New(db), releaseCredit, quiet, p, p); err == nil {
		t.Fatal("a policy registered twice")
	}
}
