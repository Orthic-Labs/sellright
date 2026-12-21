// Package reservation is the lifecycle of an order's exclusive claim on something, such as an upgrade credit: only one
// live order may hold a given (kind, owner key).
//
//	R1 Reserve             none -> held
//	R2 Consume             held -> consumed            order is Paid or PartiallyRefunded
//	R3 RequestRelease      held, release requested
//	R4 SettleRelease       held -> released            order is Cancelled or Refunded, and no provider can move money
//	R5 ReleaseOnFullRefund consumed -> released        order is Refunded and the hold asked for it
//	R6 OverrideRelease     held -> released            operator, provider state unverified
//
// A method that takes *locks.Held refuses to run without the lock set of the same transaction.
package reservation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type State string

const (
	Held     State = "held"
	Consumed State = "consumed"
	Released State = "released"
)

// Row is one order_reservation row.
type Row struct {
	ID, StoreID, OrderID, Kind, OwnerKey string
	State                                State
	Holder                               json.RawMessage
	ReleaseOnFullRefund                  bool
	CreatedAt, UpdatedAt                 time.Time
	ExpiresAt, ReleaseRequestedAt        *time.Time
	ReleaseReason                        *string
	ReleasedAt                           *time.Time
	ReleasedUnverified                   bool
	ConsumedAt                           *time.Time
	ConsumedPaymentID                    *string
	ConsumedOperationID                  *string
	ProviderTerminalAt                   *time.Time
}

const columns = `id::text, store_id::text, order_id::text, kind, owner_key, state, holder, release_on_full_refund, created_at,
	updated_at, expires_at, release_requested_at, release_reason, released_at, released_unverified, consumed_at,
	consumed_payment_id::text, consumed_operation_id, provider_terminal_at`

// Cause says why a reservation changed state.
type Cause string

const (
	CauseReserved         Cause = "reserved"
	CauseConsumed         Cause = "consumed"
	CauseOrderCancelled   Cause = "order_cancelled"
	CauseOrderRefunded    Cause = "order_refunded"
	CauseOrderPurged      Cause = "order_purged"
	CauseOperatorOverride Cause = "operator_override"
)

// Transition is one state change. From is "" for a new reservation; Reservation is the row after the change.
type Transition struct {
	Reservation Row
	From, To    State
	Cause       Cause
}

// Projection mirrors state changes into a policy's own rows, in the transaction that made the change.
type Projection struct {
	PolicyID     string
	OnTransition func(ctx context.Context, tx *tenancy.Tx, t Transition) error
}

// ConflictReason is a closed set.
type ConflictReason string

const (
	ConflictLiveOwner     ConflictReason = "live_owner"
	ConflictReleased      ConflictReason = "released"
	ConflictOrderTerminal ConflictReason = "order_terminal"
)

// ConflictError refuses a reservation: another live order holds it, this order released it, or the order is over.
type ConflictError struct {
	Reason ConflictReason
	Detail string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("order reservation conflict: %s (%s)", e.Reason, e.Detail)
}

// RuleError is a reservation rule the caller's input breaks.
type RuleError struct{ Message string }

func (e *RuleError) Error() string { return e.Message }

// PolicyUnavailableError reports a failed projection. It has no Unwrap on purpose: a deadlock inside a projection was
// already undone with its savepoint and must not restart the whole transaction as if the engine's own SQL had failed.
type PolicyUnavailableError struct {
	PolicyID string
	Reason   error
}

func (e *PolicyUnavailableError) Error() string {
	return fmt.Sprintf("payment policy %q is unavailable", e.PolicyID)
}

// ReconciliationRequiredError refuses to change the money of an imported order whose history is unreconciled. The route
// answers 409 IMPORTED_FINANCIAL_RECONCILIATION_REQUIRED.
type ReconciliationRequiredError struct{}

const ReconciliationRequiredCode = "IMPORTED_FINANCIAL_RECONCILIATION_REQUIRED"

func (*ReconciliationRequiredError) Error() string {
	return "Imported financial history requires reconciliation before changing money."
}

// CreditReleaser returns the store credit a cancelled order holds, on tx. It must do nothing when the order has no
// pending credit hold.
type CreditReleaser func(ctx context.Context, tx *tenancy.Tx, orderID string) error

// Service runs the lifecycle.
type Service struct {
	db            *tenancy.DB
	locker        *locks.Locker
	releaseCredit CreditReleaser
	projections   []Projection
	log           *slog.Logger
}

// New refuses a missing credit releaser: a cancelled order would then keep the shopper's credit locked, silently.
func New(db *tenancy.DB, locker *locks.Locker, releaseCredit CreditReleaser, log *slog.Logger, projections ...Projection) (*Service, error) {
	if db == nil || locker == nil || releaseCredit == nil || log == nil {
		return nil, errors.New("reservation: database, locker, credit releaser and logger are required")
	}
	for i, p := range projections {
		if p.OnTransition == nil || slices.ContainsFunc(projections[:i], func(q Projection) bool { return q.PolicyID == p.PolicyID }) {
			return nil, fmt.Errorf("reservation: projection %q is empty or registered twice", p.PolicyID)
		}
	}
	return &Service{db: db, locker: locker, releaseCredit: releaseCredit, projections: slices.Clone(projections), log: log}, nil
}

func (s *Service) dispatch(ctx context.Context, tx *tenancy.Tx, rows []Row, from, to State, cause Cause) error {
	for _, row := range rows {
		for _, p := range s.projections {
			err := locks.Savepoint(ctx, tx, func(ctx context.Context, sp *tenancy.Tx) (err error) {
				defer func() { // a broken projection must not take a settlement down with it
					if r := recover(); r != nil {
						err = fmt.Errorf("panic: %v", r)
					}
				}()
				return p.OnTransition(ctx, sp, Transition{Reservation: row, From: from, To: to, Cause: cause})
			})
			if err != nil {
				return &PolicyUnavailableError{p.PolicyID, err}
			}
		}
	}
	return nil
}

func orderState(ctx context.Context, tx *tenancy.Tx, orderID string) (string, error) {
	var state string
	err := tx.QueryRow(ctx, `SELECT state::text FROM "order" WHERE id = $1 AND store_id = $2 LIMIT 1`, orderID, tx.StoreID()).Scan(&state)
	if tenancy.NoRows(err) {
		return "", &RuleError{fmt.Sprintf("order %s not found in store %s", orderID, tx.StoreID())}
	}
	return state, err
}

// quarantined locks the order row and reads the import marker. The marker's presence counts, whatever its value.
func quarantined(ctx context.Context, tx *tenancy.Tx, orderID string) (bool, error) {
	var metadata []byte
	err := tx.QueryRow(ctx, `SELECT metadata FROM "order" WHERE id = $1 AND store_id = $2 LIMIT 1 FOR UPDATE`, orderID, tx.StoreID()).Scan(&metadata)
	if tenancy.NoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var top, vendure map[string]json.RawMessage
	if json.Unmarshal(metadata, &top) != nil || json.Unmarshal(top["vendure"], &vendure) != nil { // not objects
		return false, nil
	}
	_, marked := vendure["financialReconciliationV1"]
	return marked, nil
}

// enter is the first step of every mutation that must refuse an unreconciled import.
func enter(ctx context.Context, tx *tenancy.Tx, held *locks.Held, orderID string) error {
	if err := held.Check(tx); err != nil {
		return err
	}
	marked, err := quarantined(ctx, tx, orderID)
	if err == nil && marked {
		return &ReconciliationRequiredError{}
	}
	return err
}

// ProviderQuiescent is true when no provider work for the order can still move money. Evaluate it under the order lock.
// stripeDiscoverable is the caller's answer, found before the transaction, to whether Stripe can be searched for
// intents this engine lost track of.
func ProviderQuiescent(ctx context.Context, tx *tenancy.Tx, orderID string, stripeDiscoverable bool) (bool, error) {
	var quiescent bool
	err := tx.QueryRow(ctx, `
		SELECT
		  NOT EXISTS (
		    SELECT 1 FROM payment_attempt pa
		     WHERE pa.store_id = $1 AND pa.order_id = $2
		       AND pa.operation <> 'refund'
		       AND pa.status NOT IN ('settled', 'cancelled')
		       AND NOT (pa.status = 'failed' AND (pa.method = 'nmi'
		            OR (pa.method = 'sezzle' AND coalesce((pa.context->'recovery'->>'authorization_released')::boolean, false))))
		  ) AND NOT EXISTS (
		    SELECT 1 FROM payment p
		     WHERE p.store_id = $1 AND p.order_id = $2 AND p.state IN ('Pending', 'Authorized')
		  ) AND NOT (
		    $3::boolean AND EXISTS (
		      SELECT 1 FROM "order" o
		       WHERE o.id = $2 AND o.store_id = $1
		         AND ( coalesce((o.metadata->'stripeDiscovery'->>'hold')::boolean, false)
		            OR ( NOT EXISTS (SELECT 1 FROM payment_attempt pi
		                              WHERE pi.order_id = o.id AND pi.store_id = o.store_id AND pi.operation = 'intent')
		                 AND (o.metadata->'stripeDiscovery'->>'checkedAt') IS NULL ) )
		    )
		  ) AS quiescent`, tx.StoreID(), orderID, stripeDiscoverable).Scan(&quiescent)
	return quiescent, err
}

// Request is the input of Reserve.
type Request struct {
	OrderID, Kind, OwnerKey string
	Holder                  json.RawMessage // nil means {}
	ReleaseOnFullRefund     bool
	ExpiresAt               *time.Time // must be nil once a payment provider is involved
}

// Reserve places a hold (R1). Repeating it for the same order, kind and owner returns the live row. Any error must roll
// the transaction back.
func (s *Service) Reserve(ctx context.Context, tx *tenancy.Tx, held *locks.Held, in Request) (Row, error) {
	if err := enter(ctx, tx, held, in.OrderID); err != nil {
		return Row{}, err
	}
	state, err := orderState(ctx, tx, in.OrderID)
	if err != nil {
		return Row{}, err
	}
	if state == "Cancelled" || state == "Refunded" {
		return Row{}, &ConflictError{ConflictOrderTerminal, "order is " + state}
	}
	if in.ExpiresAt != nil {
		exposed, err := exists(ctx, tx, "SELECT 1 FROM payment_attempt WHERE store_id = $1 AND order_id = $2 AND method IN ('nmi', 'stripe', 'sezzle') LIMIT 1",
			tx.StoreID(), in.OrderID)
		if err != nil {
			return Row{}, err
		}
		if exposed { // the provider may still move money after any deadline set here
			return Row{}, &RuleError{"expires_at must be NULL: provider-bound holds have no fixed expiry"}
		}
	}
	existing, err := query(ctx, tx, "SELECT "+columns+" FROM order_reservation WHERE store_id = $1 AND order_id = $2 AND kind = $3 AND owner_key = $4 LIMIT 1",
		tx.StoreID(), in.OrderID, in.Kind, in.OwnerKey)
	if err != nil {
		return Row{}, err
	}
	if len(existing) == 1 {
		if existing[0].State == Released {
			return Row{}, &ConflictError{ConflictReleased, in.Kind + ":" + in.OwnerKey}
		}
		return existing[0], nil
	}
	var other string
	err = tx.QueryRow(ctx, "SELECT order_id::text FROM order_reservation WHERE store_id = $1 AND kind = $2 AND owner_key = $3 AND state IN ('held', 'consumed') LIMIT 1",
		tx.StoreID(), in.Kind, in.OwnerKey).Scan(&other)
	if err == nil {
		return Row{}, &ConflictError{ConflictLiveOwner, fmt.Sprintf("%s:%s held by order %s", in.Kind, in.OwnerKey, other)}
	}
	if !tenancy.NoRows(err) {
		return Row{}, err
	}
	holder := string(in.Holder)
	if in.Holder == nil {
		holder = "{}"
	}
	var expires *time.Time
	if in.ExpiresAt != nil {
		t := in.ExpiresAt.Truncate(time.Millisecond) // the precision the TypeScript engine stores
		expires = &t
	}
	rows, err := query(ctx, tx, `INSERT INTO order_reservation (store_id, order_id, kind, owner_key, holder, release_on_full_refund, expires_at)
		VALUES ($1, $2, $3, $4, $5::text::jsonb, $6, $7) RETURNING `+columns,
		tx.StoreID(), in.OrderID, in.Kind, in.OwnerKey, holder, in.ReleaseOnFullRefund, expires)
	if err != nil {
		// Two orders can both pass the check above, because their lock sets name different orders. The unique index
		// then refuses the later one, which is the same conflict. The quoted name is the same in every server language.
		if tenancy.SQLState(err) == "23505" && strings.Contains(tenancy.PgMessage(err), `"order_reservation_live_owner"`) {
			return Row{}, &ConflictError{ConflictLiveOwner, fmt.Sprintf("%s:%s held by a concurrent order", in.Kind, in.OwnerKey)}
		}
		return Row{}, err
	}
	locks.AdoptCreatedReservation(ctx, tx, in.OrderID, rows[0].ID)
	return rows[0], s.dispatch(ctx, tx, rows, "", Held, CauseReserved)
}

// Settlement names the money that consumes a reservation.
type Settlement struct {
	OrderID     string
	PaymentID   *string
	OperationID string
}

func consumable(state string) bool { return state == "Paid" || state == "PartiallyRefunded" }

func (s *Service) consume(ctx context.Context, tx *tenancy.Tx, in Settlement) ([]Row, error) {
	if marked, err := quarantined(ctx, tx, in.OrderID); err != nil || marked {
		return nil, err
	}
	state, err := orderState(ctx, tx, in.OrderID)
	if err != nil {
		return nil, err
	}
	if !consumable(state) {
		return nil, &RuleError{fmt.Sprintf("cannot consume reservations of a %s order (I3: consume implies Paid)", state)}
	}
	rows, err := query(ctx, tx, `UPDATE order_reservation SET state = 'consumed', consumed_at = now(), provider_terminal_at = now(),
		consumed_payment_id = $3, consumed_operation_id = $4, updated_at = now()
		WHERE store_id = $1 AND order_id = $2 AND state = 'held' RETURNING `+columns, tx.StoreID(), in.OrderID, in.PaymentID, in.OperationID)
	if err != nil {
		return nil, err
	}
	return rows, s.dispatch(ctx, tx, rows, Held, Consumed, CauseConsumed)
}

// Consume marks the order's held rows consumed because the order became paid in this transaction (R2). It returns the
// rows this call consumed: none on a replay.
func (s *Service) Consume(ctx context.Context, tx *tenancy.Tx, held *locks.Held, in Settlement) ([]Row, error) {
	if err := held.Check(tx); err != nil {
		return nil, err
	}
	rows, err := s.consume(ctx, tx, in)
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// ConsumeForSettlement is R2 inside the transaction that records a payment. It takes the order row and then the held
// rows itself, and does nothing unless the order is paid and has held rows. A failing projection is audited and does
// not stop the settlement: the provider already moved the money, so the record must commit.
func (s *Service) ConsumeForSettlement(ctx context.Context, tx *tenancy.Tx, in Settlement) ([]Row, error) {
	found, err := exists(ctx, tx, "SELECT 1 FROM order_reservation WHERE store_id = $1 AND order_id = $2 AND state = 'held' LIMIT 1", tx.StoreID(), in.OrderID)
	if err != nil || !found {
		return nil, err
	}
	var state string
	err = tx.QueryRow(ctx, `SELECT state::text FROM "order" WHERE id = $1 AND store_id = $2 LIMIT 1 FOR UPDATE`, in.OrderID, tx.StoreID()).Scan(&state)
	if tenancy.NoRows(err) || err == nil && !consumable(state) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.consume(ctx, tx, in)
	var unavailable *PolicyUnavailableError
	if !errors.As(err, &unavailable) {
		return rows, err
	}
	s.log.Error("reservation consume projection failed; settlement continues", "err", unavailable.Reason, "policy", unavailable.PolicyID,
		"orderId", in.OrderID, "operationId", in.OperationID)
	return rows, audit(ctx, tx, in.OrderID, "reservation_projection_failed", map[string]any{
		"cause": CauseConsumed, "operationId": in.OperationID, "reservationIds": ids(rows)})
}

// RequestRelease records that a cancel path wants the holds back (R3). Only SettleRelease acts on it.
func (s *Service) RequestRelease(ctx context.Context, tx *tenancy.Tx, held *locks.Held, orderID, reason string) ([]Row, error) {
	if err := enter(ctx, tx, held, orderID); err != nil {
		return nil, err
	}
	return query(ctx, tx, `UPDATE order_reservation SET release_requested_at = coalesce(release_requested_at, now()),
		release_reason = coalesce(release_reason, $3), updated_at = now()
		WHERE store_id = $1 AND order_id = $2 AND state = 'held' RETURNING `+columns, tx.StoreID(), orderID, reason)
}

// SettleRelease releases requested holds once the order is over and no provider can still move money (R4). It is safe to
// repeat, and does nothing until both hold.
func (s *Service) SettleRelease(ctx context.Context, tx *tenancy.Tx, held *locks.Held, orderID string, stripeDiscoverable bool) ([]Row, error) {
	if err := held.Check(tx); err != nil {
		return nil, err
	}
	return s.settleRelease(ctx, tx, orderID, stripeDiscoverable)
}

func (s *Service) settleRelease(ctx context.Context, tx *tenancy.Tx, orderID string, stripeDiscoverable bool) ([]Row, error) {
	if marked, err := quarantined(ctx, tx, orderID); err != nil || marked {
		return nil, err
	}
	state, err := orderState(ctx, tx, orderID)
	if err != nil || state != "Cancelled" && state != "Refunded" {
		return nil, err
	}
	if state == "Cancelled" {
		quiescent, err := ProviderQuiescent(ctx, tx, orderID, stripeDiscoverable)
		if err != nil {
			return nil, err
		}
		if quiescent {
			if err := s.releaseCredit(ctx, tx, orderID); err != nil {
				return nil, err
			}
		}
	}
	pending, err := query(ctx, tx, "SELECT "+columns+" FROM order_reservation WHERE store_id = $1 AND order_id = $2 AND state = 'held' AND release_requested_at IS NOT NULL",
		tx.StoreID(), orderID)
	if err != nil || len(pending) == 0 {
		return nil, err
	}
	if quiescent, err := ProviderQuiescent(ctx, tx, orderID, stripeDiscoverable); err != nil || !quiescent {
		return nil, err
	}
	released, err := query(ctx, tx, `UPDATE order_reservation SET state = 'released', released_at = now(), provider_terminal_at = now(), updated_at = now()
		WHERE id = ANY($1::text[]::uuid[]) RETURNING `+columns, ids(pending))
	if err != nil {
		return nil, err
	}
	cause := CauseOrderCancelled
	if state == "Refunded" {
		cause = CauseOrderRefunded
	}
	return released, s.dispatch(ctx, tx, released, Held, Released, cause)
}

// Release is R3 then R4: the cancel path's entry point. pending holds the rows that are still held.
func (s *Service) Release(ctx context.Context, tx *tenancy.Tx, held *locks.Held, orderID, reason string, stripeDiscoverable bool) (released, pending []Row, err error) {
	if _, err = s.RequestRelease(ctx, tx, held, orderID, reason); err != nil {
		return nil, nil, err
	}
	if released, err = s.SettleRelease(ctx, tx, held, orderID, stripeDiscoverable); err != nil {
		return nil, nil, err
	}
	pending, err = query(ctx, tx, "SELECT "+columns+" FROM order_reservation WHERE store_id = $1 AND order_id = $2 AND state = 'held'", tx.StoreID(), orderID)
	return released, pending, err
}

// HasPendingRelease is true when the order has a held reservation with a release request. It takes no locks.
func (s *Service) HasPendingRelease(ctx context.Context, storeID, orderID string) (pending bool, err error) {
	err = s.db.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		pending, err = releaseRequested(ctx, tx, orderID)
		return err
	})
	return pending, err
}

func releaseRequested(ctx context.Context, tx *tenancy.Tx, orderID string) (bool, error) {
	return exists(ctx, tx, "SELECT 1 FROM order_reservation WHERE store_id = $1 AND order_id = $2 AND state = 'held' AND release_requested_at IS NOT NULL LIMIT 1",
		tx.StoreID(), orderID)
}

// ReleaseOnProviderTerminal is R4 when a provider confirms a cancellation, in the transaction that recorded it. It takes
// the order row itself. Stripe is assumed searchable, the careful answer: an unknown Stripe side keeps the hold.
func (s *Service) ReleaseOnProviderTerminal(ctx context.Context, tx *tenancy.Tx, orderID string) ([]Row, error) {
	found, err := releaseRequested(ctx, tx, orderID)
	if err == nil && !found {
		found, err = exists(ctx, tx, "SELECT 1 FROM account_credit_transaction WHERE store_id = $1 AND order_id = $2 AND kind = 'RESERVE' AND status = 'PENDING' LIMIT 1",
			tx.StoreID(), orderID)
	}
	if err != nil || !found {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `SELECT id FROM "order" WHERE id = $1 AND store_id = $2 LIMIT 1 FOR UPDATE`, orderID, tx.StoreID()); err != nil {
		return nil, err
	}
	return s.settleRelease(ctx, tx, orderID, true)
}

// SettleOrderReleases is ReleaseOnProviderTerminal in its own transaction.
func (s *Service) SettleOrderReleases(ctx context.Context, storeID, orderID string) (rows []Row, err error) {
	err = s.db.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err = s.ReleaseOnProviderTerminal(ctx, tx, orderID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// ReleaseOnFullRefund releases consumed holds that asked for it once the order is Refunded (R5).
func (s *Service) ReleaseOnFullRefund(ctx context.Context, tx *tenancy.Tx, held *locks.Held, orderID string) ([]Row, error) {
	if err := held.Check(tx); err != nil {
		return nil, err
	}
	if marked, err := quarantined(ctx, tx, orderID); err != nil || marked {
		return nil, err
	}
	state, err := orderState(ctx, tx, orderID)
	if err != nil || state != "Refunded" {
		return nil, err
	}
	released, err := query(ctx, tx, `UPDATE order_reservation SET state = 'released', released_at = now(), updated_at = now()
		WHERE store_id = $1 AND order_id = $2 AND state = 'consumed' AND release_on_full_refund = true RETURNING `+columns, tx.StoreID(), orderID)
	if err != nil {
		return nil, err
	}
	return released, s.dispatch(ctx, tx, released, Consumed, Released, CauseOrderRefunded)
}

// ReleaseOnFullRefundOrDefer is R5 beside a refund the provider already made, so a failing projection must not abort it.
// The release is undone, the rows stay consumed and are marked for the release sweep, and an admin task is written.
func (s *Service) ReleaseOnFullRefundOrDefer(ctx context.Context, tx *tenancy.Tx, held *locks.Held, orderID string, refundID *string) (released []Row, deferred bool, err error) {
	err = held.Savepoint(ctx, tx, func(ctx context.Context, sp *tenancy.Tx, held *locks.Held) error {
		released, err = s.ReleaseOnFullRefund(ctx, sp, held, orderID)
		return err
	})
	if err == nil {
		return released, false, nil
	}
	var unavailable *PolicyUnavailableError
	if !errors.As(err, &unavailable) {
		return nil, false, err
	}
	rows, err := query(ctx, tx, `UPDATE order_reservation SET release_requested_at = coalesce(release_requested_at, now()),
		release_reason = coalesce(release_reason, 'order_refunded'), updated_at = now()
		WHERE store_id = $1 AND order_id = $2 AND state = 'consumed' AND release_on_full_refund = true RETURNING `+columns, tx.StoreID(), orderID)
	if err != nil {
		return nil, false, err
	}
	if len(rows) == 0 {
		return nil, true, nil
	}
	if err := audit(ctx, tx, orderID, "reservation_projection_failed", map[string]any{
		"cause": CauseOrderRefunded, "refundId": refundID, "reservationIds": ids(rows)}); err != nil {
		return nil, false, err
	}
	err = audit(ctx, tx, orderID, "policy_admin_task", map[string]any{
		"title":  "Reservation release pending after refund",
		"detail": fmt.Sprintf("release of %d reservation(s) deferred after a refund: projection unavailable; the sweep retries", len(rows)),
		"code":   "reservation_projection_failed"})
	return nil, err == nil, err
}

// ReleaseOnFullRefundInSet is ReleaseOnFullRefundOrDefer for a refund path: it reuses the order's lock set, or takes it.
func (s *Service) ReleaseOnFullRefundInSet(ctx context.Context, tx *tenancy.Tx, orderID string, refundID *string) (released []Row, deferred bool, err error) {
	err = s.locker.WithLockedSetInTx(ctx, tx, []locks.Subject{locks.OrderSubject{OrderID: orderID}}, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) error {
		released, deferred, err = s.ReleaseOnFullRefundOrDefer(ctx, tx, held, orderID, refundID)
		return err
	})
	return released, deferred, err
}

// OverrideRelease is the operator's release of a cancelled order's holds while provider state is unverified (R6).
func (s *Service) OverrideRelease(ctx context.Context, tx *tenancy.Tx, held *locks.Held, orderID, reason string) ([]Row, error) {
	if err := enter(ctx, tx, held, orderID); err != nil {
		return nil, err
	}
	reason = jsnum.Trim(reason)
	if jsnum.Len(reason) < 10 {
		return nil, &RuleError{"override reason must be at least 10 characters"}
	}
	state, err := orderState(ctx, tx, orderID)
	if err != nil {
		return nil, err
	}
	if state != "Cancelled" {
		return nil, &RuleError{fmt.Sprintf("operator override requires a Cancelled order (order is %s)", state)}
	}
	released, err := query(ctx, tx, `UPDATE order_reservation SET state = 'released', released_at = now(), provider_terminal_at = now(),
		released_unverified = true, release_reason = $3, updated_at = now()
		WHERE store_id = $1 AND order_id = $2 AND state = 'held' RETURNING `+columns, tx.StoreID(), orderID, "operator_override: "+reason)
	if err != nil {
		return nil, err
	}
	return released, s.dispatch(ctx, tx, released, Held, Released, CauseOperatorOverride)
}

// PurgeBlocked is true when deleting the order would drop a hold whose provider work could still move money. Evaluate it
// under the order lock and refuse the purge.
func PurgeBlocked(ctx context.Context, tx *tenancy.Tx, orderID string, stripeDiscoverable bool) (bool, error) {
	found, err := exists(ctx, tx, "SELECT 1 FROM order_reservation WHERE store_id = $1 AND order_id = $2 AND state = 'held' LIMIT 1", tx.StoreID(), orderID)
	if err != nil || !found {
		return false, err
	}
	quiescent, err := ProviderQuiescent(ctx, tx, orderID, stripeDiscoverable)
	return err == nil && !quiescent, err
}

// Purge projects every reservation of the order as released and deletes it, before the order row itself goes.
func (s *Service) Purge(ctx context.Context, tx *tenancy.Tx, held *locks.Held, orderID string) ([]Row, error) {
	if err := enter(ctx, tx, held, orderID); err != nil {
		return nil, err
	}
	rows, err := query(ctx, tx, "SELECT "+columns+" FROM order_reservation WHERE store_id = $1 AND order_id = $2", tx.StoreID(), orderID)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	for _, row := range rows {
		from := row.State
		row.State = Released
		if err := s.dispatch(ctx, tx, []Row{row}, from, Released, CauseOrderPurged); err != nil {
			return nil, err
		}
	}
	_, err = tx.Exec(ctx, "DELETE FROM order_reservation WHERE store_id = $1 AND order_id = $2", tx.StoreID(), orderID)
	return rows, err
}

// Filter narrows FindOpen; an empty field does not narrow.
type Filter struct{ OrderID, Kind, OwnerKey string }

// FindOpen lists held and consumed reservations.
func FindOpen(ctx context.Context, tx *tenancy.Tx, f Filter) ([]Row, error) {
	sql, args := "SELECT "+columns+" FROM order_reservation WHERE store_id = $1 AND state IN ('held', 'consumed')", []any{tx.StoreID()}
	for _, c := range [...]struct{ column, value string }{{"order_id", f.OrderID}, {"kind", f.Kind}, {"owner_key", f.OwnerKey}} {
		if c.value != "" {
			args = append(args, c.value)
			sql += fmt.Sprintf(" AND %s = $%d", c.column, len(args))
		}
	}
	return query(ctx, tx, sql, args...)
}

func audit(ctx context.Context, tx *tenancy.Tx, orderID, action string, data map[string]any) error {
	b, err := jsonx.Marshal(data)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "INSERT INTO audit_log (store_id, actor, entity, entity_id, action, data) VALUES ($1, 'system:policy', 'order', $2, $3, $4::text::jsonb)",
		tx.StoreID(), orderID, action, string(b))
	return err
}

func ids(rows []Row) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return out
}

func exists(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) (bool, error) {
	var one int
	err := tx.QueryRow(ctx, sql, args...).Scan(&one)
	if tenancy.NoRows(err) {
		return false, nil
	}
	return err == nil, err
}

func query(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) ([]Row, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		var r Row
		if err := rows.Scan(&r.ID, &r.StoreID, &r.OrderID, &r.Kind, &r.OwnerKey, &r.State, &r.Holder, &r.ReleaseOnFullRefund, &r.CreatedAt,
			&r.UpdatedAt, &r.ExpiresAt, &r.ReleaseRequestedAt, &r.ReleaseReason, &r.ReleasedAt, &r.ReleasedUnverified, &r.ConsumedAt,
			&r.ConsumedPaymentID, &r.ConsumedOperationID, &r.ProviderTerminalAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
