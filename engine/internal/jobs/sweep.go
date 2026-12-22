package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/cart"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/payments"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Sweeper holds the jobs that tidy up orders, carts and used-up rows.
type Sweeper struct {
	DB           *tenancy.DB
	Log          *slog.Logger
	Locker       *locks.Locker
	Cart         *cart.Service
	Payments     Stripe
	Reservations *reservation.Service
	Lifecycle    cart.Lifecycle // the deployment's defaults
	StockChanged func(slug string)

	// cursor is where the last reservation sweep of each store ended. Orders that cannot be settled yet would otherwise fill
	// every batch. It is lost on a restart, which only starts the round again. One pass runs at a time.
	cursor map[string]string
}

// Stripe is what must be asked before an unpaid order may go. *payments.Service answers.
type Stripe interface {
	StripeDiscoverable(ctx context.Context, storeID string, config json.RawMessage) bool
	DiscoverStaleUntracked(ctx context.Context, storeID string, config json.RawMessage, cutoff, now time.Time, limit int) (payments.SweepStats, error)
	SweepStaleIntents(ctx context.Context, storeID string, cutoff, now time.Time, limit int) (payments.SweepStats, error)
	SweepBalanceIntents(ctx context.Context, storeID string, now time.Time, limit int) (payments.SweepStats, error)
	SweepOrphanPreMints(ctx context.Context, storeID string, now time.Time, limit int) (payments.SweepStats, error)
}

func scanID(scan func(...any) error) (id string, err error) { return id, scan(&id) }

func collect[T any](ctx context.Context, tx *tenancy.Tx, scan func(func(...any) error) (T, error), sql string, args ...any) ([]T, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

type store struct {
	id, slug string
	config   json.RawMessage
}

func stores(ctx context.Context, db *tenancy.DB) (list []store, err error) {
	err = db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		list, err = collect(ctx, tx, func(scan func(...any) error) (s store, err error) { return s, scan(&s.id, &s.slug, &s.config) }, "SELECT id::text, slug, config FROM store ORDER BY id")
		return err
	})
	return list, err
}

// EachStore runs fn for every store until ctx ends.
func EachStore(ctx context.Context, db *tenancy.DB, fn func(ctx context.Context, id string) error) error {
	list, err := stores(ctx, db)
	if err != nil {
		return err
	}
	for _, s := range list {
		if ctx.Err() != nil {
			return nil
		}
		if err := fn(ctx, s.id); err != nil {
			return err
		}
	}
	return nil
}

type orderRef struct{ id, code string }

func scanOrder(scan func(...any) error) (o orderRef, err error) { return o, scan(&o.id, &o.code) }

func subject(orderID string) []locks.Subject {
	return []locks.Subject{locks.OrderSubject{OrderID: orderID}}
}

// staleSQL picks what cart.UnpaidCancellable will accept, by the same rule: an order it refuses must not use up the batch.
const staleSQL = `SELECT o.id::text, o.code FROM "order" o WHERE o.state = 'PendingPayment' AND o.created_at < $2 AND o.store_id = $1
	AND (o.metadata #> ARRAY['vendure', 'financialReconciliationV1']) IS NULL
	AND NOT EXISTS (SELECT 1 FROM payment_attempt pa WHERE pa.order_id = o.id AND pa.store_id = o.store_id
	    AND (pa.status IN ('processing', 'unknown', 'pending') OR (pa.operation = 'intent' AND pa.status IN ('open', 'failed', 'action_required'))))
	AND coalesce((o.metadata->'stripeDiscovery'->>'hold')::boolean, false) = false
	AND (NOT $4::boolean
	    OR EXISTS (SELECT 1 FROM payment_attempt pi WHERE pi.order_id = o.id AND pi.store_id = o.store_id AND pi.operation = 'intent')
	    OR (o.metadata->'stripeDiscovery'->>'checkedAt') IS NOT NULL)
	AND NOT EXISTS (SELECT 1 FROM payment p WHERE p.order_id = o.id AND p.store_id = o.store_id AND p.state IN ('Pending', 'Authorized'))
	ORDER BY o.created_at LIMIT $3`

const releaseStale = "release-stale" // on the audit row, and what TrashAbandoned looks for

// ReleaseStale cancels unpaid orders older than ttl and gives back what they held. Before that Stripe is asked about every
// payment that could still arrive: paid is settled, money in flight keeps the order. Without apply it only counts, and asks
// nobody.
func (s *Sweeper) ReleaseStale(ctx context.Context, apply bool, ttl time.Duration) (orders int, units int64, err error) {
	if ttl <= 0 {
		return 0, 0, errors.New("the age of a stale order must be positive")
	}
	const limit = 200
	now := time.Now()
	cutoff := now.Add(-ttl)
	list, err := stores(ctx, s.DB)
	if err != nil {
		return 0, 0, err
	}
	for _, st := range list {
		discover := s.Payments.StripeDiscoverable(ctx, st.id, st.config)
		if apply {
			for _, sweep := range []func() (payments.SweepStats, error){
				func() (payments.SweepStats, error) {
					return s.Payments.DiscoverStaleUntracked(ctx, st.id, st.config, cutoff, now, limit)
				},
				func() (payments.SweepStats, error) {
					return s.Payments.SweepStaleIntents(ctx, st.id, cutoff, now, limit)
				},
				func() (payments.SweepStats, error) { return s.Payments.SweepBalanceIntents(ctx, st.id, now, limit) },
				func() (payments.SweepStats, error) { return s.Payments.SweepOrphanPreMints(ctx, st.id, now, limit) },
			} {
				if _, err := sweep(); err != nil {
					return orders, units, err
				}
			}
		}
		var due []orderRef
		if err := s.DB.WithStore(ctx, st.id, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			due, err = collect(ctx, tx, scanOrder, staleSQL, st.id, cutoff, limit, discover)
			return err
		}); err != nil {
			return orders, units, err
		}
		var released int64
		for _, o := range due {
			if ctx.Err() != nil {
				break
			}
			var n int64
			hit := false
			err := s.Locker.WithLockedSet(ctx, st.id, subject(o.id), func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) (err error) {
				n = 0
				if hit, err = cart.UnpaidCancellable(ctx, tx, o.id, cutoff, discover); err != nil || !hit {
					return err
				}
				if !apply {
					return tx.QueryRow(ctx, "SELECT coalesce(sum(quantity - fulfilled_qty - cancelled_qty), 0) FROM order_line WHERE order_id = $1 AND variant_id IS NOT NULL AND quantity - fulfilled_qty - cancelled_qty > 0", o.id).Scan(&n)
				}
				reason, err := json.Marshal(map[string]any{"reason": "stale_unpaid", "ttlMin": ttl.Minutes()})
				if err != nil {
					return err
				}
				n, err = s.Cart.CancelUnpaid(ctx, tx, held, cart.UnpaidCancel{OrderID: o.id, Actor: "system:reservation-expiry", Reason: reason, CancelSource: releaseStale, StripeDiscoverable: discover})
				return err
			})
			switch {
			case errors.Is(err, locks.ErrUnstable):
				s.Log.Info("release-stale skipped an order; a later pass retries", "store", st.slug, "order", o.id)
			case err != nil:
				return orders, units, err
			case hit:
				orders++
				released += n
			}
		}
		units += released
		if apply && released > 0 {
			s.StockChanged(st.slug)
		}
	}
	s.Log.Info("release-stale", "apply", apply, "orders", orders, "units", units)
	return orders, units, nil
}

// untouched is true for an order "o" that never had anything to do with money and that nobody asked to keep.
const untouched = ` AND (o.metadata #> ARRAY['vendure', 'financialReconciliationV1']) IS NULL
	AND coalesce((o.metadata->>'retainCancelled')::boolean, false) = false
	AND NOT EXISTS (SELECT 1 FROM payment p WHERE p.order_id = o.id AND p.state NOT IN ('Declined', 'Failed'))
	AND NOT EXISTS (SELECT 1 FROM payment_attempt pa WHERE pa.order_id = o.id AND pa.status NOT IN ('failed', 'cancelled'))
	AND NOT EXISTS (SELECT 1 FROM refund r WHERE r.order_id = o.id)
	AND NOT EXISTS (SELECT 1 FROM fulfillment f WHERE f.order_id = o.id)
	AND NOT EXISTS (SELECT 1 FROM dispute d WHERE d.order_id = o.id)`

const (
	cancelledAt = `coalesce((SELECT max(al.at) FROM audit_log al WHERE al.store_id = o.store_id AND al.entity = 'order' AND al.entity_id = o.id::text AND al.to_state = 'Cancelled'), o.updated_at)`
	purgeable   = `o.state = 'Cancelled' AND o.store_id = $1 AND ` + cancelledAt + ` < $2` + untouched

	// The latest move to Cancelled counts. An order that staff or its shopper cancelled is never trashed, whatever happened
	// to it before.
	lastCancel = `(SELECT al.at, al.data FROM audit_log al WHERE al.store_id = o.store_id AND al.entity = 'order' AND al.entity_id = o.id::text AND al.to_state = 'Cancelled' ORDER BY al.at DESC, al.id DESC LIMIT 1)`
	trashable  = `o.state = 'Cancelled' AND o.store_id = $1 AND o.deleted_at IS NULL
	AND EXISTS (SELECT 1 FROM ` + lastCancel + ` lc WHERE lc.data->>'cancelSource' = 'release-stale' AND lc.at < $2)` + untouched + `
	AND NOT EXISTS (SELECT 1 FROM audit_log ap WHERE ap.store_id = o.store_id AND ap.entity = 'order' AND ap.entity_id = o.id::text AND ap.to_state IN ('Paid', 'PartiallyRefunded', 'Refunded'))`
)

func (s *Sweeper) candidates(ctx context.Context, storeID, sql string, args ...any) (due []orderRef, err error) {
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		due, err = collect(ctx, tx, scanOrder, sql, args...)
		return err
	})
	return due, err
}

// Purge deletes one cancelled order for good. eligible is asked under the order's locks, and returns when the order was
// cancelled, or nil when it may no longer go. kept says why it stays.
type Purge func(ctx context.Context, storeID, orderID string, eligible func(context.Context, *tenancy.Tx) (*time.Time, error), hours float64) (code, kept string, stockChanged bool, err error)

// PurgeCancelled deletes orders that were cancelled more than hours ago and never touched money. purge nil only counts.
func (s *Sweeper) PurgeCancelled(ctx context.Context, purge Purge, hours float64) (purged, kept int, err error) {
	if !(hours > 0) {
		return 0, 0, errors.New("hours must be a positive number")
	}
	cutoff := time.Now().Add(-time.Duration(hours * float64(time.Hour)))
	list, err := stores(ctx, s.DB)
	if err != nil {
		return 0, 0, err
	}
	for _, st := range list {
		due, err := s.candidates(ctx, st.id, `SELECT o.id::text, o.code FROM "order" o WHERE `+purgeable+` ORDER BY o.created_at LIMIT 100`, st.id, cutoff)
		if err != nil {
			return purged, kept, err
		}
		changed := false
		for _, o := range due {
			if ctx.Err() != nil {
				break
			}
			if purge == nil {
				purged++
				continue
			}
			_, why, moved, err := purge(ctx, st.id, o.id, func(ctx context.Context, tx *tenancy.Tx) (*time.Time, error) {
				var at time.Time
				err := tx.QueryRow(ctx, `SELECT `+cancelledAt+` FROM "order" o WHERE `+purgeable+` AND o.id = $3 FOR UPDATE OF o`, st.id, cutoff, o.id).Scan(&at)
				if tenancy.NoRows(err) {
					return nil, nil
				}
				return &at, err
			}, hours)
			switch {
			case errors.Is(err, locks.ErrUnstable):
				kept++
			case err != nil:
				return purged, kept, err
			case why != "":
				kept++
				s.Log.Info("purge-cancelled kept an order", "store", st.slug, "order", o.code, "why", why)
			default:
				purged++
				changed = changed || moved
				s.Log.Info("purge-cancelled deleted an order", "store", st.slug, "order", o.code)
			}
		}
		if changed {
			s.StockChanged(st.slug)
		}
	}
	return purged, kept, nil
}

// TrashAbandoned moves orders to the trash that ReleaseStale cancelled more than minutes ago. They can be restored.
func (s *Sweeper) TrashAbandoned(ctx context.Context, apply bool, minutes float64) (trashed, kept int, err error) {
	if !(minutes > 0) {
		return 0, 0, errors.New("minutes must be a positive number")
	}
	cutoff := time.Now().Add(-time.Duration(minutes * float64(time.Minute)))
	list, err := stores(ctx, s.DB)
	if err != nil {
		return 0, 0, err
	}
	for _, st := range list {
		due, err := s.candidates(ctx, st.id, `SELECT o.id::text, o.code FROM "order" o WHERE `+trashable+` ORDER BY o.created_at LIMIT 200`, st.id, cutoff)
		if err != nil {
			return trashed, kept, err
		}
		for _, o := range due {
			if ctx.Err() != nil {
				break
			}
			if !apply {
				trashed++
				continue
			}
			gone := false
			err := s.Locker.WithLockedSet(ctx, st.id, subject(o.id), func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) error {
				gone = false
				var at time.Time
				if err := tx.QueryRow(ctx, `SELECT (SELECT lc.at FROM `+lastCancel+` lc) FROM "order" o WHERE `+trashable+` AND o.id = $3 FOR UPDATE OF o`, st.id, cutoff, o.id).Scan(&at); err != nil {
					if tenancy.NoRows(err) {
						return nil
					}
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE "order" SET deleted_at = now(), updated_at = now() WHERE id = $1 AND deleted_at IS NULL`, o.id); err != nil {
					return err
				}
				gone = true
				// No to_state: PurgeCancelled takes the last move to Cancelled as the time of the cancellation.
				return effects.Audit(ctx, tx, "system:abandoned-order-trash", "order", o.id, "trash",
					map[string]any{"reason": "abandoned_cancelled", "cancelSource": releaseStale, "cancelledAt": at.UTC().Format("2006-01-02T15:04:05.000Z"), "minutes": minutes})
			})
			switch {
			case errors.Is(err, locks.ErrUnstable):
				kept++
			case err != nil:
				return trashed, kept, err
			case gone:
				trashed++
			default:
				kept++
			}
		}
	}
	return trashed, kept, nil
}

// Reservations counts one reservation sweep.
type Reservations struct{ Orders, Released, Deferred, Skipped, Errors int }

// ReleaseReservations settles releases that were asked for and never happened: the process died in between, or a policy
// failed. One order's failure does not hold up the others.
func (s *Sweeper) ReleaseReservations(ctx context.Context) (out Reservations, err error) {
	const limit = 100
	if s.cursor == nil {
		s.cursor = map[string]string{}
	}
	list, err := stores(ctx, s.DB)
	if err != nil {
		return out, err
	}
	for _, st := range list {
		discover := s.Payments.StripeDiscoverable(ctx, st.id, st.config)
		page := func(after *string) (ids []string, err error) {
			err = s.DB.WithStore(ctx, st.id, func(ctx context.Context, tx *tenancy.Tx) error {
				ids, err = collect(ctx, tx, scanID, `SELECT r.order_id::text FROM order_reservation r JOIN "order" o ON o.id = r.order_id AND o.store_id = r.store_id
					WHERE r.store_id = $1 AND r.release_requested_at IS NOT NULL AND (r.state = 'held' OR r.state = 'consumed' AND o.state = 'Refunded')
					  AND NOT coalesce(jsonb_typeof(o.metadata->'vendure') = 'object' AND (o.metadata->'vendure') ? 'financialReconciliationV1', false)
					  AND ($2::uuid IS NULL OR r.order_id > $2::uuid)
					GROUP BY r.order_id ORDER BY r.order_id LIMIT $3`, st.id, after, limit)
				return err
			})
			return ids, err
		}
		var after *string
		if c, ok := s.cursor[st.id]; ok {
			after = &c
		}
		ids, err := page(after)
		if err != nil {
			return out, err
		}
		if after != nil && len(ids) < limit { // and on from the beginning
			again, err := page(nil)
			if err != nil {
				return out, err
			}
			seen := len(ids)
			for _, id := range again {
				if len(ids) >= limit || slices.Contains(ids[:seen], id) {
					break
				}
				ids = append(ids, id)
			}
		}
		if delete(s.cursor, st.id); len(ids) > 0 {
			s.cursor[st.id] = ids[len(ids)-1]
		}
		for _, id := range ids {
			if ctx.Err() != nil {
				return out, nil
			}
			var released, deferred int
			err := s.Locker.WithLockedSet(ctx, st.id, subject(id), func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) error {
				released, deferred = 0, 0
				var state string
				var metadata json.RawMessage
				if err := tx.QueryRow(ctx, `SELECT state, metadata FROM "order" WHERE id = $1 AND store_id = $2 FOR UPDATE`, id, st.id).Scan(&state, &metadata); err != nil {
					if tenancy.NoRows(err) {
						return nil
					}
					return err
				}
				if orderstate.ReconciliationRequired(metadata) {
					return nil
				}
				if state == "Refunded" {
					rows, later, err := s.Reservations.ReleaseOnFullRefundOrDefer(ctx, tx, held, id, nil)
					if err != nil {
						return err
					}
					if released += len(rows); later {
						deferred++
					}
				}
				rows, err := s.Reservations.SettleRelease(ctx, tx, held, id, discover)
				released += len(rows)
				return err
			})
			switch {
			case errors.Is(err, locks.ErrUnstable):
				out.Skipped++
			case errors.Is(err, tenancy.ErrLeaseLost):
				return out, err
			case err != nil:
				out.Errors++
				s.Log.Error("reservation-sweep failed for an order", "err", err, "store", st.slug, "order", id)
			default:
				out.Orders++
				out.Released += released
				out.Deferred += deferred
			}
		}
	}
	return out, nil
}

// ── carts ──

const (
	cartsPerPass = 500 // of one store, by each rule
	cartsPerTx   = 100 // a transaction holds the rows of so many shoppers at most
)

// AbandonCarts marks carts with lines that nobody has touched for a while, and announces each. A shopper who comes back
// takes the cart up again.
func (s *Sweeper) AbandonCarts(ctx context.Context) (abandoned int, err error) {
	list, err := stores(ctx, s.DB)
	if err != nil {
		return 0, err
	}
	for _, st := range list {
		cutoff := time.Now().Add(-time.Duration(s.Lifecycle.ForStore(st.config).AbandonAfterHours * float64(time.Hour)))
		for seen := 0; seen < cartsPerPass && ctx.Err() == nil; {
			take, found := min(cartsPerTx, cartsPerPass-seen), 0
			if err := s.DB.WithStore(ctx, st.id, func(ctx context.Context, tx *tenancy.Tx) error {
				// The rows are locked where they are chosen: a cart its shopper changes at this moment is judged by the change.
				ids, err := collect(ctx, tx, scanID, `SELECT c.id::text FROM cart c WHERE c.store_id = $1 AND c.status = 'active' AND c.converted_order_id IS NULL AND c.updated_at < $2
					AND EXISTS (SELECT 1 FROM cart_line cl WHERE cl.cart_id = c.id) ORDER BY c.id LIMIT $3 FOR UPDATE OF c`, st.id, cutoff, take)
				if found = len(ids); err != nil || found == 0 {
					return err
				}
				type gone struct {
					Token string  `json:"token"`
					Email *string `json:"email"`
				}
				flipped, err := collect(ctx, tx, func(scan func(...any) error) (any, error) { var g gone; err := scan(&g.Token, &g.Email); return g, err },
					`UPDATE cart c SET status = 'abandoned', updated_at = now(), revision = c.revision + 1
					WHERE c.id = ANY($2::text[]::uuid[]) AND c.store_id = $1 AND c.status = 'active' AND c.converted_order_id IS NULL AND c.updated_at < $3
					  AND EXISTS (SELECT 1 FROM cart_line cl WHERE cl.cart_id = c.id) RETURNING c.token, c.email`, st.id, ids, cutoff)
				if err != nil {
					return err
				}
				abandoned += len(flipped)
				return events.EmitAll(ctx, tx, "cart.abandoned", flipped)
			}); err != nil {
				return abandoned, err
			}
			if seen += found; found < take {
				break
			}
		}
	}
	return abandoned, nil
}

// DeleteCarts removes empty carts past their time and abandoned ones past the store's retention. A cart that became an
// order is never removed: payment recovery finds the order through it.
func (s *Sweeper) DeleteCarts(ctx context.Context) (deleted int64, err error) {
	list, err := stores(ctx, s.DB)
	if err != nil {
		return 0, err
	}
	now := time.Now()
	const (
		expired = "c.store_id = $1 AND c.expires_at < $2 AND c.status IN ('active', 'merged') AND c.converted_order_id IS NULL AND NOT EXISTS (SELECT 1 FROM cart_line cl WHERE cl.cart_id = c.id)"
		aged    = "c.store_id = $1 AND c.status = 'abandoned' AND c.converted_order_id IS NULL AND c.updated_at < $2"
	)
	for _, st := range list {
		rules := []struct {
			where  string
			cutoff time.Time
		}{{expired, now}}
		if days := s.Lifecycle.ForStore(st.config).RetentionDays; days != nil {
			rules = append(rules, struct {
				where  string
				cutoff time.Time
			}{aged, now.Add(-time.Duration(*days * float64(24*time.Hour)))})
		}
		for _, r := range rules {
			for seen := 0; seen < cartsPerPass && ctx.Err() == nil; {
				take, found := min(cartsPerTx, cartsPerPass-seen), 0
				if err := s.DB.WithStore(ctx, st.id, func(ctx context.Context, tx *tenancy.Tx) error {
					ids, err := collect(ctx, tx, scanID, "SELECT c.id::text FROM cart c WHERE "+r.where+" ORDER BY c.id LIMIT $3 FOR UPDATE OF c", st.id, r.cutoff, take)
					if found = len(ids); err != nil || found == 0 {
						return err
					}
					// The rows are locked, so every cart that loses its lines here is deleted too.
					if _, err := tx.Exec(ctx, "DELETE FROM cart_line WHERE cart_id = ANY($1::text[]::uuid[])", ids); err != nil {
						return err
					}
					n, err := tx.Exec(ctx, "DELETE FROM cart c WHERE c.id = ANY($3::text[]::uuid[]) AND "+r.where, st.id, r.cutoff, ids)
					deleted += n
					return err
				}); err != nil {
					return deleted, err
				}
				if seen += found; found < take {
					break
				}
			}
		}
	}
	return deleted, nil
}
