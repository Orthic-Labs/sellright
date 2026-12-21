// Package locks is the engine's one lock-order authority. Every path that changes an order, its licences or its
// reservations plans the rows it touches, takes them in the global class order, re-plans under the locks and restarts
// only when the plan grew:
//
//	L1 purchase advisories -> L2 licence rows -> L3 order rows -> L4 order_reservation rows
//
// Within a class, rows are taken in ascending canonical id, one statement per row. This order is what stops two payment
// workflows from deadlocking or acting on the same money twice; do not lock these rows anywhere else.
package locks

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const defaultMaxRestarts = 3

// ErrUnstable reports that the set could not be locked within the restart budget. The caller answers "busy, try again".
var ErrUnstable = errors.New("lock set unstable after restarts")

// GrewError reports rows that joined the plan while the locks were being taken. WithLockedSet restarts on it; from
// WithLockedSetInTx it must roll the caller's transaction back.
type GrewError struct{ Grown Plan }

func (*GrewError) Error() string { return "lock set grew under lock" }

// NotHeldError reports a Held that does not prove the locks for the transaction it was used on.
type NotHeldError struct{ Reason string }

func (e *NotHeldError) Error() string { return e.Reason }

// PurchaseID identifies one StoreKit purchase. It may have no row yet, which is why L1 is an advisory lock.
type PurchaseID struct{ StoreID, Environment, OriginalTransactionID string }

// Key is the text hashed into the purchase advisory lock. Both engines must derive the same key.
func (p PurchaseID) Key() string {
	return p.StoreID + ":" + p.Environment + ":" + p.OriginalTransactionID
}

// Subject names what a workflow is about; the planner turns it into rows. The set of subjects is closed.
type Subject interface{ subject() }

type (
	OrderSubject        struct{ OrderID string }
	NotificationSubject struct{ Purchase PurchaseID }
	LinkSubject         struct{ Purchases []PurchaseID }
	// CustomerSubject covers the customer's orders and, unless OrdersOnly, licences.
	CustomerSubject struct {
		CustomerID string
		OrdersOnly bool
	}
	// CheckoutSubject covers the licence an upgrade starts from; "" when there is none.
	CheckoutSubject struct{ SourceLicenseID string }
	// LoyaltySubject covers only the customer's orders with a held-back edit earn.
	LoyaltySubject struct{ CustomerID string }
)

func (OrderSubject) subject()        {}
func (NotificationSubject) subject() {}
func (LinkSubject) subject()         {}
func (CustomerSubject) subject()     {}
func (CheckoutSubject) subject()     {}
func (LoyaltySubject) subject()      {}

// Plan is the set of rows to lock.
type Plan struct {
	Purchases      []PurchaseID
	LicenseIDs     []string
	OrderIDs       []string
	ReservationIDs []string // derived from the planned orders
}

// Contributor adds rows a policy touches for a subject. It must only read.
type Contributor func(ctx context.Context, tx *tenancy.Tx, subject Subject) (Plan, error)

// Locker plans and takes lock sets.
type Locker struct {
	db           *tenancy.DB
	contributors []Contributor
}

// New takes every plan contributor up front: one added later would leave earlier workflows with a smaller plan.
func New(db *tenancy.DB, contributors ...Contributor) *Locker {
	return &Locker{db: db, contributors: slices.Clone(contributors)}
}

// Held proves that a lock set was taken in one transaction. Only this package can make a usable one, and Check refuses
// it on any other transaction, including a savepoint: locks taken inside a savepoint vanish when it rolls back. Use
// Savepoint to carry a Held into one.
type Held struct {
	tx         *tenancy.Tx
	plan       Plan
	advisories []int64
	ended      bool
}

// Plan returns the rows the set covers.
func (h *Held) Plan() Plan {
	return Plan{slices.Clone(h.plan.Purchases), slices.Clone(h.plan.LicenseIDs), slices.Clone(h.plan.OrderIDs), slices.Clone(h.plan.ReservationIDs)}
}

// Check reports whether h was minted for tx. It costs no I/O and runs in every build. Rows need no second look: a Held
// exists only after every planned row was locked.
func (h *Held) Check(tx *tenancy.Tx) error {
	switch {
	case h == nil || h.tx == nil:
		return &NotHeldError{"Held was not minted by this package"}
	case tx == nil || h.tx != tx:
		return &NotHeldError{"Held belongs to a different transaction"}
	case h.ended:
		return &NotHeldError{"Held outlived its transaction"}
	}
	return nil
}

// Assert is Check plus proof from pg_locks that every promised purchase advisory is granted to this session.
func (h *Held) Assert(ctx context.Context, tx *tenancy.Tx) error {
	if err := h.Check(tx); err != nil || len(h.advisories) == 0 {
		return err
	}
	rows, err := tx.Query(ctx, "SELECT classid::text AS hi, objid::text AS lo FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid() AND granted")
	if err != nil {
		return err
	}
	defer rows.Close()
	granted := map[int64]bool{}
	for rows.Next() {
		var hi, lo string
		if err := rows.Scan(&hi, &lo); err != nil {
			return err
		}
		h, err1 := strconv.ParseUint(hi, 10, 32)
		l, err2 := strconv.ParseUint(lo, 10, 32)
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
		granted[int64(h<<32|l)] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, k := range h.advisories {
		if !granted[k] {
			return &NotHeldError{fmt.Sprintf("purchase advisory %d not granted", k)}
		}
	}
	return nil
}

// Savepoint runs fn in a savepoint with a Held valid there. The outer locks were taken before the savepoint, so they
// survive its rollback; reservations adopted inside it are forgotten with it.
func (h *Held) Savepoint(ctx context.Context, tx *tenancy.Tx, fn func(context.Context, *tenancy.Tx, *Held) error) error {
	if err := h.Check(tx); err != nil {
		return err
	}
	return tx.Savepoint(ctx, func(sp *tenancy.Tx) error {
		inner := &Held{tx: sp, plan: h.Plan(), advisories: h.advisories}
		defer func() { inner.ended = true }()
		if err := fn(withCurrent(ctx, inner), sp, inner); err != nil {
			return err
		}
		h.plan = inner.plan
		return nil
	})
}

type currentKey struct{}

func withCurrent(ctx context.Context, h *Held) context.Context {
	return context.WithValue(ctx, currentKey{}, h)
}

// Current returns the set held on tx, or nil. Helpers use it to reuse their caller's locks.
func Current(ctx context.Context, tx *tenancy.Tx) *Held {
	if h, _ := ctx.Value(currentKey{}).(*Held); h.Check(tx) == nil {
		return h
	}
	return nil
}

// Savepoint is tx.Savepoint that keeps the current set, if any, visible inside.
func Savepoint(ctx context.Context, tx *tenancy.Tx, fn func(context.Context, *tenancy.Tx) error) error {
	if h := Current(ctx, tx); h != nil {
		return h.Savepoint(ctx, tx, func(ctx context.Context, sp *tenancy.Tx, _ *Held) error { return fn(ctx, sp) })
	}
	return tx.Savepoint(ctx, func(sp *tenancy.Tx) error { return fn(ctx, sp) })
}

// AdoptCreatedReservation adds a reservation this transaction just inserted to the current set. Nobody else can see the
// row, so no lock is needed; without this the next covering check would read it as growth. It does nothing unless the
// set covers the reservation's order.
func AdoptCreatedReservation(ctx context.Context, tx *tenancy.Tx, orderID, reservationID string) {
	h := Current(ctx, tx)
	if h == nil || !slices.ContainsFunc(h.plan.OrderIDs, func(id string) bool { return canonical(id) == canonical(orderID) }) {
		return
	}
	h.plan = union(h.plan, Plan{ReservationIDs: []string{reservationID}})
}

type options struct {
	maxRestarts int
	mustCommit  bool
}

// Option changes how WithLockedSet waits and restarts.
type Option func(*options)

// MaxRestarts replaces the default of 3. Zero means one attempt.
func MaxRestarts(n int) Option { return func(o *options) { o.maxRestarts = n } }

// MustCommit is for a transaction that records money a provider has already moved. Lock waits have no lock_timeout,
// plan growth restarts until the set is stable, and the caller's cancellation is ignored: a shopper closing the tab
// must not lose the record of a charge.
func MustCommit() Option { return func(o *options) { o.mustCommit = true } }

// WithLockedSet plans subjects, locks them in one new transaction and runs fn under the locks. fn runs again from the
// start after a deadlock, a serialization failure, a lock timeout or growth, so it must not keep state between runs.
func (l *Locker) WithLockedSet(ctx context.Context, storeID string, subjects []Subject, fn func(context.Context, *tenancy.Tx, *Held) error, opts ...Option) error {
	o := options{maxRestarts: defaultMaxRestarts}
	for _, set := range opts {
		set(&o)
	}
	if o.mustCommit {
		ctx = context.WithoutCancel(ctx)
	}
	var plan Plan
	err := l.db.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		plan, err = l.plan(ctx, tx, subjects)
		return err
	})
	if err != nil {
		return err
	}
	transient := 0
	for attempt := 0; ; attempt++ {
		err := l.db.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
			timeout := "SET LOCAL lock_timeout = '5s'"
			if o.mustCommit {
				timeout = "SET LOCAL lock_timeout = 0"
			}
			if _, err := tx.Exec(ctx, timeout); err != nil {
				return err
			}
			held, err := l.acquire(ctx, tx, subjects, plan)
			if err != nil {
				return err
			}
			defer func() { held.ended = true }()
			return fn(withCurrent(ctx, held), tx, held)
		})
		if err == nil {
			return nil
		}
		var grew *GrewError
		switch code := tenancy.SQLState(err); {
		case code == "40P01" || code == "40001":
			// The rollback released every lock, and money recording is idempotent by operation id.
			if transient >= o.maxRestarts {
				return err
			}
			transient++
			if e := pause(ctx, transient); e != nil {
				return e
			}
		case errors.As(err, &grew):
			// Under MustCommit this ends too: the plan only grows, over a finite set of rows.
			if !o.mustCommit && attempt >= o.maxRestarts {
				return ErrUnstable
			}
			plan = union(plan, grew.Grown)
		case code == "55P03" && !o.mustCommit:
			if attempt >= o.maxRestarts {
				return ErrUnstable
			}
			// A NOWAIT refusal comes back at once; without a pause the budget burns inside one holder's transaction.
			if e := pause(ctx, attempt+1); e != nil {
				return e
			}
		default:
			return err
		}
	}
}

func pause(ctx context.Context, n int) error {
	t := time.NewTimer(time.Duration(10+rand.IntN(40)*n) * time.Millisecond)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// WithLockedSetInTx is the form for helpers that run on an existing transaction. It reuses the current set when that
// covers the subjects; otherwise it takes them on tx, so they commit or roll back with the caller's work.
func (l *Locker) WithLockedSetInTx(ctx context.Context, tx *tenancy.Tx, subjects []Subject, fn func(context.Context, *tenancy.Tx, *Held) error) error {
	covered, err := l.Covers(ctx, tx, subjects)
	if err != nil {
		return err
	}
	if covered {
		return fn(ctx, tx, Current(ctx, tx))
	}
	plan, err := l.plan(ctx, tx, subjects)
	if err != nil {
		return err
	}
	held, err := l.acquire(ctx, tx, subjects, plan)
	if err != nil {
		return err
	}
	return fn(withCurrent(ctx, held), tx, held)
}

// Covers re-plans subjects on tx with unlocked reads and reports whether the current set already holds every row.
func (l *Locker) Covers(ctx context.Context, tx *tenancy.Tx, subjects []Subject) (bool, error) {
	h := Current(ctx, tx)
	if h == nil {
		return false, nil
	}
	plan, err := l.plan(ctx, tx, subjects)
	return err == nil && subset(plan, h.plan), err
}

// LockOrderRowsInTx is for paths that update only the orders' own rows. Taking L3 alone keeps the class order when the
// caller already holds licences. It mints nothing.
func (l *Locker) LockOrderRowsInTx(ctx context.Context, tx *tenancy.Tx, orderIDs []string) error {
	if len(orderIDs) == 0 {
		return nil
	}
	subjects := make([]Subject, len(orderIDs))
	for i, id := range orderIDs {
		subjects[i] = OrderSubject{id}
	}
	if covered, err := l.Covers(ctx, tx, subjects); err != nil || covered {
		return err
	}
	return lockRows(ctx, tx, lockOrder, orderIDs)
}

// acquire takes plan in class order. The re-plan sits after L3 and before L4, so a reservation is never locked before
// its order and growth is seen before anything depends on the set.
func (l *Locker) acquire(ctx context.Context, tx *tenancy.Tx, subjects []Subject, plan Plan) (*Held, error) {
	advisories, err := acquirePurchases(ctx, tx, plan.Purchases)
	if err != nil {
		return nil, err
	}
	if err := lockRows(ctx, tx, lockLicense, plan.LicenseIDs); err != nil {
		return nil, err
	}
	if err := lockRows(ctx, tx, lockOrder, plan.OrderIDs); err != nil {
		return nil, err
	}
	again, err := l.plan(ctx, tx, subjects)
	if err != nil {
		return nil, err
	}
	if !subset(again, plan) {
		return nil, &GrewError{again}
	}
	if err := lockRows(ctx, tx, lockReservation, plan.ReservationIDs); err != nil {
		return nil, err
	}
	return &Held{tx: tx, plan: plan, advisories: advisories}, nil
}

const (
	lockLicense     = `SELECT 1 FROM license WHERE id = $1 AND store_id = $2 FOR UPDATE`
	lockOrder       = `SELECT 1 FROM "order" WHERE id = $1 AND store_id = $2 FOR UPDATE`
	lockReservation = `SELECT 1 FROM order_reservation WHERE id = $1 AND store_id = $2 FOR UPDATE`
)

func lockRows(ctx context.Context, tx *tenancy.Tx, sql string, ids []string) error {
	for _, id := range sortedIDs(ids) {
		if _, err := tx.Exec(ctx, sql, id, tx.StoreID()); err != nil {
			return err
		}
	}
	return nil
}

// acquirePurchases takes the L1 locks in ascending order of the signed hash, so two keys that collide are one lock.
func acquirePurchases(ctx context.Context, tx *tenancy.Tx, purchases []PurchaseID) ([]int64, error) {
	if len(purchases) == 0 {
		return nil, nil
	}
	keys := make([]string, len(purchases))
	for i, p := range purchases {
		keys[i] = p.Key()
	}
	texts, err := column(ctx, tx, "SELECT hashtextextended(k, 0)::text AS h FROM unnest($1::text[]) AS k", keys)
	if err != nil {
		return nil, err
	}
	hashes := make([]int64, len(texts))
	for i, s := range texts {
		if hashes[i], err = strconv.ParseInt(s, 10, 64); err != nil {
			return nil, err
		}
	}
	slices.Sort(hashes)
	hashes = slices.Compact(hashes)
	for _, h := range hashes {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1::bigint)", h); err != nil {
			return nil, err
		}
	}
	return hashes, nil
}

// StockRow is a locked stock row.
type StockRow struct {
	VariantID                   string
	OnHand, Allocated, Incoming int64
}

// StockRowsInOrder locks stock rows in ascending variant id, one statement per row, before the caller changes them.
// Every writer of more than one stock row must use it: sorting the input of one UPDATE does not fix the order in which
// Postgres locks the rows. FOR NO KEY UPDATE is the lock the later update takes, and leaves foreign-key checks alone.
// Variants without a stock row in this store are skipped.
func StockRowsInOrder(ctx context.Context, tx *tenancy.Tx, variantIDs []string) ([]StockRow, error) {
	var out []StockRow
	for _, id := range sortedIDs(variantIDs) {
		var r StockRow
		err := tx.QueryRow(ctx, "SELECT variant_id::text, on_hand, allocated, incoming FROM stock WHERE variant_id = $1 AND store_id = $2 FOR NO KEY UPDATE",
			id, tx.StoreID()).Scan(&r.VariantID, &r.OnHand, &r.Allocated, &r.Incoming)
		if tenancy.NoRows(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// OrderIDByCode is the unlocked lookup that turns a public code into a plan subject.
func OrderIDByCode(ctx context.Context, db *tenancy.DB, storeID, code string) (id string, found bool, err error) {
	err = db.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		ids, err := column(ctx, tx, `SELECT id::text FROM "order" WHERE store_id = $1 AND code = $2 LIMIT 1`, storeID, code)
		if len(ids) == 1 {
			id, found = ids[0], true
		}
		return err
	})
	return id, found, err
}

// canonical lower-cases an id; lower-case text order is Postgres uuid order.
func canonical(id string) string { return strings.ToLower(id) }

func sortedIDs(ids []string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = canonical(id)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func column(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
