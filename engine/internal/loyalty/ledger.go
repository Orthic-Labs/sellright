package loyalty

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Service posts to the ledger.
type Service struct {
	locker *locks.Locker
	mail   PointsMailer
	now    func() time.Time
}

// New takes the mailer that announces earned points; it writes to the e-mail outbox on the caller's transaction.
func New(locker *locks.Locker, mail PointsMailer) *Service {
	return &Service{locker: locker, mail: mail, now: time.Now}
}

func (s *Service) nowMS() time.Time { return s.now().UTC().Truncate(time.Millisecond) }

func expiry(at time.Time, days *int64) *time.Time {
	if days == nil || *days == 0 {
		return nil
	}
	t := time.UnixMilli(at.UnixMilli() + *days*86_400_000).UTC()
	return &t
}

type posting struct {
	customerID, kind  string
	points, shortfall int64
	orderID, refundID *string
	sourceRef         *string
	expiresAt         *time.Time
	actor, reason     string
	metadata          any // nil: SQL NULL
	createdAt         time.Time
}

// post inserts one row and returns its id, or "" when a row with the same source_ref already exists.
func post(ctx context.Context, tx *tenancy.Tx, p posting) (string, error) {
	var metadata *string
	if p.metadata != nil {
		b, err := jsonx.Marshal(p.metadata)
		if err != nil {
			return "", err
		}
		text := string(b)
		metadata = &text
	}
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO loyalty_ledger (store_id, customer_id, kind, points, order_id, refund_id, source_ref, expires_at, shortfall, reason, actor, metadata, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::text::jsonb, $13) ON CONFLICT DO NOTHING RETURNING id::text`,
		tx.StoreID(), p.customerID, p.kind, p.points, p.orderID, p.refundID, p.sourceRef, p.expiresAt, p.shortfall, p.reason, p.actor, metadata,
		p.createdAt.Truncate(time.Millisecond)).Scan(&id)
	if tenancy.NoRows(err) {
		return "", nil
	}
	return id, err
}

func ref(format string, args ...any) *string { s := fmt.Sprintf(format, args...); return &s }

// Lock serialises every balance-dependent write of one customer until the transaction ends. Both engines derive the same
// key.
func Lock(ctx context.Context, tx *tenancy.Tx, customerID string) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", "loyalty:"+tx.StoreID()+":"+customerID)
	return err
}

// PostExpiry writes expired points off with one row and returns how many. The caller holds Lock.
func (s *Service) PostExpiry(ctx context.Context, tx *tenancy.Tx, customerID string, now time.Time) (int64, error) {
	p, err := Balance(ctx, tx, customerID, now)
	if err != nil || p.PendingExpiry <= 0 {
		return 0, err
	}
	_, err = post(ctx, tx, posting{customerID: customerID, kind: "expire", points: -p.PendingExpiry, createdAt: now,
		sourceRef: ref("expire:%s:%d", customerID, now.UnixMilli()), actor: "system:loyalty-expiry", reason: "points_expired"})
	return p.PendingExpiry, err
}

// LockedAvailable is the balance a redemption or adjustment may spend: it locks the customer, posts what is due and
// reads. Points an edit earned while the order was still unpaid become spendable here once it is settled.
func (s *Service) LockedAvailable(ctx context.Context, tx *tenancy.Tx, customerID string, now time.Time) (int64, error) {
	if err := Lock(ctx, tx, customerID); err != nil {
		return 0, err
	}
	if err := s.SettleDeferredEarns(ctx, tx, customerID); err != nil {
		return 0, err
	}
	if _, err := s.PostExpiry(ctx, tx, customerID, now); err != nil {
		return 0, err
	}
	p, err := Balance(ctx, tx, customerID, now)
	return p.Available, err
}

// ReserveRedemption spends points on an order that is being created. Call it after LockedAvailable, in the same
// transaction. It is idempotent per order.
func (s *Service) ReserveRedemption(ctx context.Context, tx *tenancy.Tx, customerID, orderID string, points, discountCents int64) error {
	if points <= 0 {
		return nil
	}
	_, err := post(ctx, tx, posting{customerID: customerID, orderID: &orderID, kind: "redeem", points: -points, sourceRef: ref("redeem:%s", orderID),
		actor: "system:checkout", reason: "checkout_redemption", metadata: map[string]int64{"discountCents": discountCents}, createdAt: s.nowMS()})
	return err
}

type orderFacts struct {
	customerID *string
	metadata   json.RawMessage
}

func factsOf(ctx context.Context, tx *tenancy.Tx, orderID string) (*orderFacts, error) {
	var o orderFacts
	err := tx.QueryRow(ctx, `SELECT customer_id::text, metadata FROM "order" WHERE id = $1 LIMIT 1`, orderID).Scan(&o.customerID, &o.metadata)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &o, nil
}

// PostEarnForPaidOrder posts what a Paid order earns, once. A guest order earns nothing.
func (s *Service) PostEarnForPaidOrder(ctx context.Context, tx *tenancy.Tx, orderID string, paidAt time.Time) (int64, error) {
	o, err := factsOf(ctx, tx, orderID)
	if err != nil || o == nil || o.customerID == nil {
		return 0, err
	}
	snap := OrderSnapshot(o.metadata)
	if snap == nil || snap.EarnPoints <= 0 {
		return 0, nil
	}
	c, err := mailbox(ctx, tx, *o.customerID)
	if err != nil || !auth.CustomerOwnsOrder(c, o.customerID, o.metadata) {
		return 0, err
	}
	if err := Lock(ctx, tx, *o.customerID); err != nil {
		return 0, err
	}
	id, err := post(ctx, tx, posting{customerID: *o.customerID, orderID: &orderID, kind: "earn", points: snap.EarnPoints, expiresAt: expiry(paidAt, snap.ExpiryDays),
		sourceRef: ref("earn:%s", orderID), actor: "system:order-paid", reason: "order_paid", createdAt: paidAt})
	if err != nil || id == "" {
		return 0, err
	}
	return snap.EarnPoints, nil
}

type orderRow struct {
	customerID, kind  string
	points, shortfall int64
	reason            *string
}

func (r orderRow) is(kind, reason string) bool {
	return r.kind == kind && r.reason != nil && *r.reason == reason
}

// earned is what the row says the order earned: the original earn, and each edit's intended change.
func (r orderRow) earned() int64 {
	switch {
	case r.kind == "earn":
		return r.points
	case r.is("adjust", "order_edit_earn"):
		return r.points - r.shortfall
	}
	return 0
}

func rowsOfOrder(ctx context.Context, tx *tenancy.Tx, orderID string) ([]orderRow, error) {
	rows, err := tx.Query(ctx, "SELECT customer_id::text, kind, points, shortfall, reason FROM loyalty_ledger WHERE order_id = $1", orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []orderRow
	for rows.Next() {
		var r orderRow
		if err := rows.Scan(&r.customerID, &r.kind, &r.points, &r.shortfall, &r.reason); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Returned is what one reconciliation posted.
type Returned struct {
	Restored  int64 `json:"restored"`
	Reversed  int64 `json:"reversed"`
	Shortfall int64 `json:"shortfall"`
}

// Reconcile is the input of ReconcileOrder: Num of Den cents of the order have been given back in all.
type Reconcile struct {
	OrderID   string
	Num, Den  int64
	SourceRef string // names the refund or cancellation; its rows are posted once
	Actor     string
	RefundID  *string
	Settings  *money.LoyaltySettings // nil: read from the store
}

// ReconcileOrder brings an order's points in line with the share of its money that was given back: spent points are
// restored and earned points reversed in that proportion. Each call posts only the difference to the target. Restores
// come first, so that a reversal can draw on them.
func (s *Service) ReconcileOrder(ctx context.Context, tx *tenancy.Tx, in Reconcile) (out Returned, err error) {
	rows, err := rowsOfOrder(ctx, tx, in.OrderID)
	if err != nil || len(rows) == 0 {
		return out, err
	}
	customerID := rows[0].customerID
	if err := Lock(ctx, tx, customerID); err != nil {
		return out, err
	}
	// Another reconciliation of this order may have posted before the lock was granted.
	if rows, err = rowsOfOrder(ctx, tx, in.OrderID); err != nil {
		return out, err
	}
	var redeemed, restored, earned, reversed int64
	for _, r := range rows {
		earned += r.earned()
		switch {
		case r.kind == "redeem":
			redeemed -= r.points
		case r.is("reverse", "redeem_restore"):
			restored += r.points
		case r.is("reverse", "earn_reversal"):
			reversed += r.shortfall - r.points
		}
	}
	now := s.nowMS()
	if delta := money.ProportionalTarget(redeemed, in.Num, in.Den) - restored; delta > 0 {
		settings := in.Settings
		if settings == nil {
			program, err := programOf(ctx, tx)
			if err != nil {
				return out, err
			}
			settings = &program.settings
		}
		id, err := post(ctx, tx, posting{customerID: customerID, orderID: &in.OrderID, refundID: in.RefundID, kind: "reverse", points: delta,
			expiresAt: expiry(now, settings.ExpiryDays), sourceRef: ref("%s:restore", in.SourceRef), actor: in.Actor, reason: "redeem_restore", createdAt: now})
		if err != nil {
			return out, err
		}
		if id != "" {
			out.Restored = delta
		}
	}
	if delta := money.ProportionalTarget(max(0, earned), in.Num, in.Den) - reversed; delta > 0 {
		taken, short, err := s.take(ctx, tx, customerID, delta, now)
		if err != nil {
			return out, err
		}
		id, err := post(ctx, tx, posting{customerID: customerID, orderID: &in.OrderID, refundID: in.RefundID, kind: "reverse", points: -taken, shortfall: short,
			sourceRef: ref("%s:earn", in.SourceRef), actor: in.Actor, reason: "earn_reversal", createdAt: now.Add(time.Millisecond)})
		if err != nil {
			return out, err
		}
		if id != "" {
			out.Reversed, out.Shortfall = taken, short
		}
	}
	return out, nil
}

// take posts what has expired and splits a debit into what the balance covers and what it does not.
func (s *Service) take(ctx context.Context, tx *tenancy.Tx, customerID string, points int64, now time.Time) (taken, short int64, err error) {
	if _, err = s.PostExpiry(ctx, tx, customerID, now); err != nil {
		return 0, 0, err
	}
	p, err := Balance(ctx, tx, customerID, now)
	taken = min(points, p.Available)
	return taken, points - taken, err
}

// ReleaseOrder undoes all points of an order that was cancelled or will never be paid.
func (s *Service) ReleaseOrder(ctx context.Context, tx *tenancy.Tx, orderID, actor string, settings *money.LoyaltySettings) (Returned, error) {
	return s.ReconcileOrder(ctx, tx, Reconcile{OrderID: orderID, Num: 1, Den: 1, SourceRef: "cancel:" + orderID, Actor: actor, Settings: settings})
}

// ReconcileRefund runs in the transaction that settles a refund: refunded and captured are the order's totals so far.
func (s *Service) ReconcileRefund(ctx context.Context, tx *tenancy.Tx, orderID, refundID string, refunded, captured int64, actor string) (Returned, error) {
	if captured <= 0 {
		return Returned{}, nil
	}
	return s.ReconcileOrder(ctx, tx, Reconcile{OrderID: orderID, Num: refunded, Den: captured, SourceRef: "refund:" + refundID, RefundID: &refundID, Actor: actor})
}

// EditEarn is what an order edit did to the order's points.
type EditEarn struct {
	Delta           int64 `json:"delta"`
	Posted          int64 `json:"posted"`
	Shortfall       int64 `json:"shortfall"`
	Deferred        bool  `json:"deferred,omitempty"`
	SnapshotUpdated bool  `json:"snapshotUpdated,omitempty"`
}

// PostEditEarn brings a paid order's earn to target, once per edit. It does nothing for an order that never earned.
func (s *Service) PostEditEarn(ctx context.Context, tx *tenancy.Tx, orderID, editID string, target int64, actor string) (EditEarn, error) {
	var none EditEarn
	o, err := factsOf(ctx, tx, orderID)
	if err != nil || o == nil || o.customerID == nil {
		return none, err
	}
	if err := Lock(ctx, tx, *o.customerID); err != nil {
		return none, err
	}
	rows, err := rowsOfOrder(ctx, tx, orderID)
	if err != nil || !slices.ContainsFunc(rows, func(r orderRow) bool { return r.kind == "earn" }) {
		return none, err
	}
	delta := max(0, target)
	for _, r := range rows {
		delta -= r.earned()
	}
	if delta == 0 {
		return none, nil
	}
	now := s.nowMS()
	p := posting{customerID: *o.customerID, orderID: &orderID, kind: "adjust", points: delta, sourceRef: ref("order_edit:%s:earn", editID), actor: actor, reason: "order_edit_earn", createdAt: now}
	if delta > 0 {
		if snap := OrderSnapshot(o.metadata); snap != nil {
			p.expiresAt = expiry(now, snap.ExpiryDays)
		}
	} else {
		taken, short, err := s.take(ctx, tx, *o.customerID, -delta, now)
		if err != nil {
			return none, err
		}
		p.points, p.shortfall = -taken, short
	}
	id, err := post(ctx, tx, p)
	if err != nil || id == "" {
		return none, err
	}
	return EditEarn{Delta: delta, Posted: p.points, Shortfall: p.shortfall}, nil
}

// patchSnapshot sets one key of order.metadata.loyalty, or removes it when value is nil.
func patchSnapshot(ctx context.Context, tx *tenancy.Tx, orderID, key string, value any) error {
	if value == nil {
		_, err := tx.Exec(ctx, `UPDATE "order" SET metadata = jsonb_set(coalesce(metadata, '{}'::jsonb), '{loyalty}', (coalesce(metadata->'loyalty', '{}'::jsonb) - $1::text), true)
			WHERE id = $2 AND store_id = $3 AND metadata ? 'loyalty'`, key, orderID, tx.StoreID())
		return err
	}
	b, err := jsonx.Marshal(value)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE "order" SET metadata = jsonb_set(coalesce(metadata, '{}'::jsonb), '{loyalty}', coalesce(metadata->'loyalty', '{}'::jsonb) || jsonb_build_object($1::text, $2::text::jsonb), true)
		WHERE id = $3 AND store_id = $4 AND metadata ? 'loyalty'`, key, string(b), orderID, tx.StoreID())
	return err
}

// SyncEditEarn brings the earn of an edited order to target. An unpaid order has its snapshot rewritten, so that the
// later payment earns on the edited merchandise. A paid order is corrected at once, except for an increase while
// settled is false: that is parked on the order until its balance is paid.
func (s *Service) SyncEditEarn(ctx context.Context, tx *tenancy.Tx, orderID, editID string, target int64, actor string, settled bool) (EditEarn, error) {
	var none EditEarn
	var o orderFacts
	var state string
	err := tx.QueryRow(ctx, `SELECT customer_id::text, metadata, state::text FROM "order" WHERE id = $1 AND store_id = $2 LIMIT 1`, orderID, tx.StoreID()).
		Scan(&o.customerID, &o.metadata, &state)
	if tenancy.NoRows(err) || err == nil && o.customerID == nil {
		return none, nil
	}
	if err != nil {
		return none, err
	}
	snap := OrderSnapshot(o.metadata)
	if snap == nil {
		return none, nil
	}
	if err := Lock(ctx, tx, *o.customerID); err != nil {
		return none, err
	}
	rows, err := rowsOfOrder(ctx, tx, orderID)
	if err != nil {
		return none, err
	}
	target = max(0, target)
	if !slices.ContainsFunc(rows, func(r orderRow) bool { return r.kind == "earn" }) {
		if state != "PendingPayment" || snap.EarnPoints == target {
			return none, nil
		}
		return EditEarn{Delta: target - snap.EarnPoints, SnapshotUpdated: true}, patchSnapshot(ctx, tx, orderID, "earnPoints", target)
	}
	delta := target
	for _, r := range rows {
		delta -= r.earned()
	}
	if delta > 0 && !settled {
		return EditEarn{Delta: delta, Deferred: true}, patchSnapshot(ctx, tx, orderID, "deferredEarn", struct {
			EditID     string `json:"editId"`
			TargetEarn int64  `json:"targetEarn"`
		}{editID, target})
	}
	if raw, _ := loyaltyOf(o.metadata); truthy(raw["deferredEarn"]) {
		if err := patchSnapshot(ctx, tx, orderID, "deferredEarn", nil); err != nil {
			return none, err
		}
	}
	return s.PostEditEarn(ctx, tx, orderID, editID, target, actor)
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case string:
		return x != ""
	}
	return true
}

// SettleDeferredEarn posts an order's parked edit earn once its balance is paid, and returns the points posted.
func (s *Service) SettleDeferredEarn(ctx context.Context, tx *tenancy.Tx, orderID string) (int64, error) {
	if err := s.locker.LockOrderRowsInTx(ctx, tx, []string{orderID}); err != nil { // orders before the customer lock
		return 0, err
	}
	var o orderFacts
	var state string
	var grandTotal int64
	err := tx.QueryRow(ctx, `SELECT customer_id::text, metadata, state::text, grand_total FROM "order" WHERE id = $1 AND store_id = $2 LIMIT 1`, orderID, tx.StoreID()).
		Scan(&o.customerID, &o.metadata, &state, &grandTotal)
	if tenancy.NoRows(err) || err == nil && o.customerID == nil {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	raw, _ := loyaltyOf(o.metadata)
	parked, _ := raw["deferredEarn"].(anyObject)
	target, ok := whole(parked["targetEarn"])
	if !ok || !truthy(parked["editId"]) || state != "Paid" && state != "PartiallyRefunded" {
		return 0, nil
	}
	due, err := orderstate.AmountDue(ctx, tx, orderID, grandTotal)
	if err != nil || due > 0 {
		return 0, err
	}
	if err := Lock(ctx, tx, *o.customerID); err != nil {
		return 0, err
	}
	editID, isText := parked["editId"].(string)
	if !isText { // written by SyncEditEarn only; anything else is a corrupt order
		return 0, fmt.Errorf("loyalty: deferred earn of order %s names no edit", orderID)
	}
	r, err := s.PostEditEarn(ctx, tx, orderID, editID, target, "system:order-edit-settled")
	if err != nil {
		return 0, err
	}
	return r.Posted, patchSnapshot(ctx, tx, orderID, "deferredEarn", nil)
}

// SettleDeferredEarns does it for every order of a customer. The orders are locked, or already covered by the caller's
// lock set, in one go.
func (s *Service) SettleDeferredEarns(ctx context.Context, tx *tenancy.Tx, customerID string) error {
	rows, err := tx.Query(ctx, `SELECT id::text FROM "order" WHERE store_id = $1 AND customer_id = $2 AND metadata->'loyalty'->'deferredEarn' IS NOT NULL`, tx.StoreID(), customerID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil || len(ids) == 0 {
		return err
	}
	if err := s.locker.LockOrderRowsInTx(ctx, tx, ids); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := s.SettleDeferredEarn(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

// AdjustError refuses a manual adjustment. Its message is safe to show to the operator.
type AdjustError struct{ Message string }

func (e *AdjustError) Error() string { return e.Message }

// Adjustment is an administrator's manual change. The caller checks the permission and writes the audit row.
type Adjustment struct {
	CustomerID     string
	Points         int64
	Reason, Actor  string
	IdempotencyKey string // empty: not idempotent
	ExpiryDays     *int64 // of a credit
}

// Adjust posts an adjustment; it refuses to take more than the customer can spend. id is "" for a repeated key.
func (s *Service) Adjust(ctx context.Context, tx *tenancy.Tx, a Adjustment) (id string, p Points, err error) {
	if a.Points == 0 || a.Points > jsnum.MaxSafeInteger || a.Points < -jsnum.MaxSafeInteger {
		return "", p, &AdjustError{"points must be a non-zero integer"}
	}
	now := s.nowMS()
	free, err := s.LockedAvailable(ctx, tx, a.CustomerID, now)
	if err != nil {
		return "", p, err
	}
	if a.Points < 0 && -a.Points > free {
		return "", p, &AdjustError{"cannot remove " + strconv.FormatInt(-a.Points, 10) + " points; " + strconv.FormatInt(free, 10) + " available"}
	}
	row := posting{customerID: a.CustomerID, kind: "adjust", points: a.Points, actor: a.Actor, reason: a.Reason, createdAt: now}
	if a.Points > 0 {
		row.expiresAt = expiry(now, a.ExpiryDays)
	}
	if a.IdempotencyKey != "" {
		row.sourceRef = ref("adjust:%s", a.IdempotencyKey)
	}
	if id, err = post(ctx, tx, row); err != nil {
		return "", p, err
	}
	p, err = Balance(ctx, tx, a.CustomerID, now)
	return id, p, err
}
