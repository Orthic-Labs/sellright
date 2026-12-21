package settlement

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Payment is a new payment row. An empty ID or a nil CreatedAt takes the database's value.
type Payment struct {
	ID, OrderID, Method                                              string
	Amount                                                           int64
	State                                                            gateway.State
	ProviderRef, GatewayAccount, GatewayMode, Currency, ErrorMessage *string
	Metadata                                                         json.RawMessage
	CreatedAt                                                        *time.Time
}

// NewOrder is a new order row.
type NewOrder struct {
	ID, Code, Currency                                           string
	State                                                        orderstate.State
	CustomerID, IdempotencyKey, PromotionID, ReceiptToken        *string
	ShippingMethodCode, ShippingMethodName                       *string
	Subtotal, DiscountTotal, ShippingTotal, TaxTotal, GrandTotal int64
	IsPreOrder, IsDemo, ShippingOverride                         bool
	ShippingAddress, BillingAddress, Metadata, PricingSnapshot   json.RawMessage
	CouponCodes                                                  []string
	PlacedAt, CreatedAt, UpdatedAt                               *time.Time // nil PlacedAt is NULL; the others default to now
}

// InvoicePayment is money from a subscription invoice that no payment row can hold, because a payment needs an order.
type InvoicePayment struct {
	OrderID                                          *string
	AccountID                                        string
	Mode                                             gateway.Mode
	SubscriptionID, InvoiceID, ProviderRef           string
	Amount                                           int64
	Currency, BillingReason, Disposition, FrontierID *string
	State                                            gateway.State
	PaidAt                                           *time.Time
	Origin                                           string // live | historical_backfill
	Metadata                                         json.RawMessage
}

// Mutation is one write of an operation. The set is closed.
type Mutation interface{ Type() MutationType }

type (
	// InsertPayments adds payment rows; one whose provider reference exists already is left alone.
	InsertPayments struct{ Rows []Payment }
	// AdvancePayment changes a payment that has not settled. A settled payment is never rewritten.
	AdvancePayment struct {
		PaymentID                      string
		State                          gateway.State
		Metadata                       json.RawMessage
		ErrorMessage                   *string
		KeepMetadata, KeepErrorMessage bool
	}
	// IdentifyPayment fills in the gateway account and mode where they are missing.
	IdentifyPayment struct {
		PaymentID     string
		Mode, Account *string
	}
	// PayOrder moves the order to Paid. A nil UpdatedAt is now.
	PayOrder struct {
		OrderID   string
		PlacedAt  time.Time
		UpdatedAt *time.Time
	}
	InsertOrders         struct{ Rows []NewOrder }
	RecordInvoicePayment struct{ Row InvoicePayment }
	// PurgeOrder copies the order's payments onto the operation row, then deletes them and the order.
	PurgeOrder struct{ OrderID string }
)

func (InsertPayments) Type() MutationType       { return PaymentInsertType }
func (AdvancePayment) Type() MutationType       { return PaymentStateType }
func (IdentifyPayment) Type() MutationType      { return PaymentIdentityType }
func (PayOrder) Type() MutationType             { return OrderPaidType }
func (InsertOrders) Type() MutationType         { return OrderInsertType }
func (RecordInvoicePayment) Type() MutationType { return InvoicePaymentRecordType }
func (PurgeOrder) Type() MutationType           { return OrderPurgeType }

type ProviderFact struct {
	Account string
	Mode    gateway.Mode
	Ref     string
}

type ResolutionAction string

const (
	Apply ResolutionAction = "apply"
	Skip  ResolutionAction = "skip"
)

// OperatorDecision is a person's answer to an operation that was held.
type OperatorDecision struct {
	TargetKind    Kind
	TargetID      string
	Action        ResolutionAction
	Actor, Reason string
}

// Operation is one business fact and what it changes.
type Operation struct {
	Kind        Kind
	ID          string // see Policy.Identity
	Provider    *ProviderFact
	Class       Classification    // required for StripeInvoicePaid and OperatorResolution, else ""
	Decision    *OperatorDecision // required for OperatorResolution, else nil
	Disposition string
	OrderID     string // kept on the operation row
	Mutations   []Mutation
	Effects     []EffectRequest
	// Deferred leaves the effects to the worker. Otherwise they run now, inside this transaction; one that fails is undone
	// alone and left to the worker, with those after it, and the settlement commits.
	Deferred bool
}

// Recorded is the result of Record. Created and Replayed are both false when a payment insert found its reference taken.
type Recorded struct {
	Created, Replayed           bool
	OperationRowID              string
	PaymentID, InvoicePaymentID string
	EffectIDs                   []string // on a replay, the effects of the first time
	Class                       *Classification
	Credit                      *CreditReconciliation // set when store credit still needs a person
}

type applied struct{ paymentID, invoicePaymentID, orderID string }

// Record applies one operation in the caller's transaction. An error must roll that transaction back.
func (s *Service) Record(ctx context.Context, tx *tenancy.Tx, op Operation) (Recorded, error) {
	table, err := PolicyOf(op.Kind)
	if err != nil {
		return Recorded{}, err
	}
	authorized, err := authorize(op, table)
	if err != nil {
		return Recorded{}, err
	}
	quarantined, err := lockOrders(ctx, tx, op)
	if err != nil {
		return Recorded{}, err
	}
	if quarantined { // the money is still recorded; the order does not move and nothing is fulfilled
		op.Disposition = "imported_financial_reconciliation_required"
		op.Mutations = slices.DeleteFunc(slices.Clone(op.Mutations), func(m Mutation) bool { return m.Type() == OrderPaidType })
		op.Effects, authorized = nil, nil
	}
	id, resolved, err := resolveIdentity(ctx, tx, op)
	if err != nil {
		return Recorded{}, err
	}
	if table.Monotone {
		a, err := apply(ctx, tx, op, resolved)
		return Recorded{Created: true, PaymentID: a.paymentID}, err
	}
	var held []string
	if op.Kind == OperatorResolution {
		if held, err = checkDecision(ctx, tx, op, id, len(authorized) > 0); err != nil {
			return Recorded{}, err
		}
	}
	rowID, err := insertOperation(ctx, tx, op, id, authorized)
	if err != nil {
		return Recorded{}, err
	}
	if rowID == "" {
		return replay(ctx, tx, op, id)
	}
	a, err := apply(ctx, tx, op, resolved)
	if err != nil {
		return Recorded{}, err
	}
	inserts := slices.ContainsFunc(op.Mutations, func(m Mutation) bool { return m.Type() == PaymentInsertType })
	if op.Kind.paymentIdentity() && inserts && a.paymentID == "" { // the reference was taken: not a new fact
		_, err := tx.Exec(ctx, "DELETE FROM settlement_operation WHERE id = $1 AND store_id = $2", rowID, tx.StoreID())
		return Recorded{}, err
	}
	if _, err := tx.Exec(ctx, "UPDATE settlement_operation SET payment_id = $3, order_id = $4, invoice_payment_id = $5 WHERE id = $1 AND store_id = $2",
		rowID, tx.StoreID(), null(a.paymentID), null(or(a.orderID, op.OrderID)), null(a.invoicePaymentID)); err != nil {
		return Recorded{}, err
	}
	if len(held) > 0 && op.Decision.Action == Apply {
		if _, err := tx.Exec(ctx, "UPDATE order_pending_effect SET resolved_by = $3 WHERE store_id = $1 AND id = ANY($2::text[]::uuid[])", tx.StoreID(), held, rowID); err != nil {
			return Recorded{}, err
		}
	}
	out := Recorded{Created: true, OperationRowID: rowID, PaymentID: a.paymentID, InvoicePaymentID: a.invoicePaymentID}
	if op.Class != "" {
		out.Class = &op.Class
	}
	var consumed []string
	if op.Kind.consumes() {
		if consumed, out.Credit, err = s.consume(ctx, tx, op, id, a); err != nil {
			return Recorded{}, err
		}
	}
	requests := slices.Clone(op.Effects)
	for i, r := range requests {
		if p, ok := r.Payload.(LicenseIssuePayload); ok && len(consumed) > 0 {
			p.ReservationIDs = consumed
			requests[i].Payload = p
		}
	}
	created, err := s.enqueue(ctx, tx, op.Kind, id, requests)
	if err != nil {
		return Recorded{}, err
	}
	for _, e := range created {
		out.EffectIDs = append(out.EffectIDs, e.ID)
	}
	if !op.Deferred {
		err = s.runSettled(ctx, tx, out.EffectIDs)
	}
	return out, err
}

// authorize refuses what the operation table does not allow and returns the effects to store as authorized.
func authorize(op Operation, table Policy) ([]EffectKind, error) {
	for _, m := range op.Mutations {
		if !slices.Contains(table.Mutations, m.Type()) {
			return nil, fmt.Errorf("settlement operation %q may not perform mutation %q", op.Kind, m.Type())
		}
	}
	if (op.Kind == OperatorResolution) != (op.Decision != nil) {
		return nil, errors.New(`settlement operation "operator_resolution" requires (only it takes) a resolution`)
	}
	allowed, stored := table.Effects, []EffectKind(nil)
	if op.Kind == StripeInvoicePaid || op.Kind == OperatorResolution {
		if op.Class == "" {
			return nil, fmt.Errorf("settlement operation %q requires a classification", op.Kind)
		}
		var err error
		if stored, err = AuthorizedEffects(op.Class); err != nil {
			return nil, err
		}
		if op.Kind == OperatorResolution {
			if _, err := PolicyOf(op.Decision.TargetKind); err != nil {
				return nil, err
			}
			switch op.Decision.Action {
			case Apply:
				stored = slices.DeleteFunc(stored, func(k EffectKind) bool { return k == AdminReview })
			case Skip:
				stored = nil
				if len(op.Mutations)+len(op.Effects) > 0 {
					return nil, errors.New("a skipped resolution records the decision only")
				}
			default:
				return nil, fmt.Errorf("unknown resolution action %q", op.Decision.Action)
			}
		}
		allowed = stored
	}
	for _, e := range op.Effects {
		if e.Payload == nil {
			return nil, errors.New("settlement effect has no payload")
		}
		if k := e.Payload.Kind(); !slices.Contains(table.Effects, k) {
			return nil, fmt.Errorf("settlement operation %q is not eligible for effect %q", op.Kind, k)
		} else if !slices.Contains(allowed, k) {
			return nil, fmt.Errorf("effect %q is not authorized for classification %q", k, op.Class)
		}
	}
	return stored, nil
}

// lockOrders locks every order the operation names and reports whether one of them is an unreconciled import. Purging
// such an order is refused: its payments are the evidence.
func lockOrders(ctx context.Context, tx *tenancy.Tx, op Operation) (quarantined bool, err error) {
	ids := map[string]bool{op.OrderID: true}
	purged := map[string]bool{}
	for _, m := range op.Mutations {
		payment := ""
		switch m := m.(type) {
		case PayOrder:
			ids[m.OrderID] = true
		case PurgeOrder:
			ids[m.OrderID], purged[m.OrderID] = true, true
		case InsertPayments:
			for _, r := range m.Rows {
				ids[r.OrderID] = true
			}
		case RecordInvoicePayment:
			if m.Row.OrderID != nil {
				ids[*m.Row.OrderID] = true
			}
		case AdvancePayment:
			payment = m.PaymentID
		case IdentifyPayment:
			payment = m.PaymentID
		case InsertOrders: // the order does not exist yet
		default:
			return false, fmt.Errorf("unknown settlement mutation %T", m)
		}
		if payment != "" {
			id, err := paymentOrder(ctx, tx, payment)
			if err != nil {
				return false, err
			}
			ids[id] = true
		}
	}
	for _, e := range op.Effects {
		ids[e.Payload.order()] = true
	}
	delete(ids, "")
	for _, id := range sorted(ids) {
		metadata, err := lockMetadata(ctx, tx, id)
		if err != nil {
			return false, err
		}
		if orderstate.ReconciliationRequired(metadata) {
			if purged[id] {
				return false, &reservation.ReconciliationRequiredError{}
			}
			quarantined = true
		}
	}
	return quarantined, nil
}

// lockMetadata locks the order row; a missing order has none.
func lockMetadata(ctx context.Context, tx *tenancy.Tx, orderID string) (metadata json.RawMessage, err error) {
	err = tx.QueryRow(ctx, `SELECT metadata FROM "order" WHERE store_id = $1 AND id = $2 LIMIT 1 FOR UPDATE`, tx.StoreID(), orderID).Scan(&metadata)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	return metadata, err
}

func paymentOrder(ctx context.Context, tx *tenancy.Tx, paymentID string) (id string, err error) {
	err = tx.QueryRow(ctx, "SELECT order_id::text FROM payment WHERE id = $1 AND store_id = $2 LIMIT 1", paymentID, tx.StoreID()).Scan(&id)
	if tenancy.NoRows(err) {
		return "", nil
	}
	return id, err
}

// resolvedInsert is the payment insert that resolveIdentity already did.
type resolvedInsert struct {
	index     int
	paymentID string
}

// resolveIdentity serialises observations of one fact. A payment with a provider reference is keyed by the reference:
// two first observations must agree on one payment, and so on one operation, before the operation row exists.
func resolveIdentity(ctx context.Context, tx *tenancy.Tx, op Operation) (id string, done *resolvedInsert, err error) {
	if op.Kind == PaymentSettled || op.Kind == PaymentStateProgress {
		for i, m := range op.Mutations {
			insert, ok := m.(InsertPayments)
			if !ok || len(insert.Rows) != 1 || insert.Rows[0].ProviderRef == nil || *insert.Rows[0].ProviderRef == "" {
				continue
			}
			row := insert.Rows[0]
			if err := advisory(ctx, tx, "settle:"+tx.StoreID()+":payref:"+row.Method+":"+*row.ProviderRef); err != nil {
				return "", nil, err
			}
			paymentID, err := insertPayment(ctx, tx, row)
			if err != nil {
				return "", nil, err
			}
			if paymentID == "" {
				err = tx.QueryRow(ctx, "SELECT id::text FROM payment WHERE store_id = $1 AND method = $2 AND provider_ref = $3 LIMIT 1 FOR UPDATE",
					tx.StoreID(), row.Method, *row.ProviderRef).Scan(&paymentID)
				if tenancy.NoRows(err) {
					return "", nil, errMismatch
				}
				if err != nil {
					return "", nil, err
				}
			}
			if id = op.ID; op.Kind == PaymentSettled {
				id = paymentID
			}
			return id, &resolvedInsert{i, paymentID}, nil
		}
	}
	return op.ID, nil, advisory(ctx, tx, "settle:"+tx.StoreID()+":"+string(op.Kind)+":"+op.ID)
}

func advisory(ctx context.Context, tx *tenancy.Tx, key string) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", key)
	return err
}

func apply(ctx context.Context, tx *tenancy.Tx, op Operation, done *resolvedInsert) (out applied, err error) {
	for i, m := range op.Mutations {
		switch m := m.(type) {
		case InsertPayments:
			if done != nil && done.index == i {
				out.paymentID = or(out.paymentID, done.paymentID)
				continue
			}
			first := ""
			for _, row := range m.Rows {
				id, err := insertPayment(ctx, tx, row)
				if err != nil {
					return out, err
				}
				first = or(first, id)
			}
			if first == "" && len(m.Rows) == 1 && op.Kind == StripeInvoicePaid && op.Class == FirstCycle {
				if first, err = adoptPending(ctx, tx, m.Rows[0]); err != nil {
					return out, err
				}
			}
			out.paymentID = or(out.paymentID, first)
		case AdvancePayment:
			if _, err := m.State.Outcome(); err != nil {
				return out, err
			}
			if _, err := tx.Exec(ctx, `UPDATE payment SET state = $3, metadata = CASE WHEN $6 THEN metadata ELSE $4::text::jsonb END,
				error_message = CASE WHEN $7 THEN error_message ELSE $5 END
				WHERE id = $1 AND store_id = $2 AND state <> 'Settled'`, m.PaymentID, tx.StoreID(), string(m.State), jsonText(m.Metadata), m.ErrorMessage,
				m.KeepMetadata, m.KeepErrorMessage); err != nil {
				return out, err
			}
			out.paymentID = or(out.paymentID, m.PaymentID)
		case IdentifyPayment:
			if _, err := tx.Exec(ctx, `UPDATE payment SET gateway_mode = coalesce(gateway_mode, $3), gateway_account = coalesce(gateway_account, $4)
				WHERE id = $1 AND store_id = $2`, m.PaymentID, tx.StoreID(), m.Mode, m.Account); err != nil {
				return out, err
			}
			out.paymentID = or(out.paymentID, m.PaymentID)
		case PayOrder:
			if err := payOrder(ctx, tx, m); err != nil {
				return out, err
			}
			out.orderID = m.OrderID
		case InsertOrders:
			for _, row := range m.Rows {
				if err := insertOrder(ctx, tx, row); err != nil {
					return out, err
				}
			}
			if len(m.Rows) > 0 {
				out.orderID = or(out.orderID, m.Rows[0].ID)
			}
		case PurgeOrder:
			if err := purgeOrder(ctx, tx, m.OrderID); err != nil {
				return out, err
			}
			out.orderID = m.OrderID
		case RecordInvoicePayment:
			id, err := insertInvoicePayment(ctx, tx, m.Row)
			if err != nil {
				return out, err
			}
			out.invoicePaymentID = or(id, out.invoicePaymentID)
		default:
			return out, fmt.Errorf("unknown settlement mutation %T", m)
		}
	}
	return out, nil
}

// insertPayment returns "" when a row with the same reference exists.
func insertPayment(ctx context.Context, tx *tenancy.Tx, p Payment) (id string, err error) {
	if _, err := p.State.Outcome(); err != nil {
		return "", err
	}
	err = tx.QueryRow(ctx, `INSERT INTO payment (id, store_id, order_id, amount, method, provider_ref, state, metadata, error_message, created_at,
		gateway_account, gateway_mode, currency)
		VALUES (coalesce($1::uuid, gen_random_uuid()), $2, $3, $4, $5, $6, $7, $8::text::jsonb, $9, coalesce($10, now()), $11, $12, $13)
		ON CONFLICT DO NOTHING RETURNING id::text`, null(p.ID), tx.StoreID(), p.OrderID, p.Amount, p.Method, p.ProviderRef, string(p.State),
		jsonText(p.Metadata), p.ErrorMessage, p.CreatedAt, p.GatewayAccount, p.GatewayMode, p.Currency).Scan(&id)
	if tenancy.NoRows(err) {
		return "", nil
	}
	return id, err
}

// adoptPending settles the pending payment that already holds a first invoice's reference, instead of leaving captured
// money marked pending. "" means there is none for this order.
func adoptPending(ctx context.Context, tx *tenancy.Tx, row Payment) (id string, err error) {
	if row.State != gateway.Settled || row.ProviderRef == nil {
		return "", nil
	}
	err = tx.QueryRow(ctx, `UPDATE payment SET state = 'Settled', metadata = $5::text::jsonb, error_message = NULL WHERE id = (
		SELECT id FROM payment WHERE store_id = $1 AND method = $2 AND provider_ref = $3 LIMIT 1 FOR UPDATE)
		AND order_id = $4 AND state = 'Pending' RETURNING id::text`, tx.StoreID(), row.Method, *row.ProviderRef, row.OrderID, jsonText(row.Metadata)).Scan(&id)
	if tenancy.NoRows(err) {
		return "", nil
	}
	return id, err
}

// orderState reads the state, locked when lock is set. found is false when the order is missing.
func orderState(ctx context.Context, tx *tenancy.Tx, orderID string, lock bool) (state orderstate.State, found bool, err error) {
	sql := `SELECT state::text FROM "order" WHERE id = $1 AND store_id = $2 LIMIT 1`
	if lock {
		sql += " FOR UPDATE"
	}
	var raw string
	err = tx.QueryRow(ctx, sql, orderID, tx.StoreID()).Scan(&raw)
	if tenancy.NoRows(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	state, err = orderstate.Parse(raw)
	return state, true, err
}

func payOrder(ctx context.Context, tx *tenancy.Tx, m PayOrder) error {
	state, found, err := orderState(ctx, tx, m.OrderID, true)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("settlement order is missing")
	}
	if ok, err := orderstate.CanTransition(state, orderstate.Paid); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("order cannot transition %s -> Paid", state)
	}
	updated := effects.Now()
	if m.UpdatedAt != nil {
		updated = *m.UpdatedAt
	}
	_, err = tx.Exec(ctx, `UPDATE "order" SET state = 'Paid', placed_at = $3, updated_at = $4 WHERE id = $1 AND store_id = $2`, m.OrderID, tx.StoreID(), m.PlacedAt, updated)
	return err
}

func insertOrder(ctx context.Context, tx *tenancy.Tx, o NewOrder) error {
	if _, err := orderstate.Parse(string(o.State)); err != nil {
		return err
	}
	if o.ID == "" {
		return errors.New("a new order needs an id")
	}
	coupons := o.CouponCodes
	if coupons == nil {
		coupons = []string{}
	}
	_, err := tx.Exec(ctx, `INSERT INTO "order" (id, store_id, code, customer_id, state, currency, subtotal, discount_total, shipping_total, tax_total, grand_total,
		is_pre_order, shipping_address, billing_address, placed_at, created_at, updated_at, idempotency_key, promotion_id, metadata, receipt_token, is_demo,
		shipping_override, shipping_method_code, shipping_method_name, coupon_codes, pricing_snapshot)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::text::jsonb, $14::text::jsonb, $15, coalesce($16, now()), coalesce($17, now()), $18, $19,
		$20::text::jsonb, $21, $22, $23, $24, $25, $26, $27::text::jsonb)`,
		o.ID, tx.StoreID(), o.Code, o.CustomerID, string(o.State), o.Currency, o.Subtotal, o.DiscountTotal, o.ShippingTotal, o.TaxTotal, o.GrandTotal,
		o.IsPreOrder, jsonText(o.ShippingAddress), jsonText(o.BillingAddress), o.PlacedAt, o.CreatedAt, o.UpdatedAt, o.IdempotencyKey, o.PromotionID,
		jsonText(o.Metadata), o.ReceiptToken, o.IsDemo, o.ShippingOverride, o.ShippingMethodCode, o.ShippingMethodName, coupons, jsonText(o.PricingSnapshot))
	return err
}

// purgeOrder deletes the order and its payments. Effects still waiting for it are marked done as cancelled, or they
// would fail against the missing order and ask a person to review a deliberate purge. A claimed one is its worker's.
func purgeOrder(ctx context.Context, tx *tenancy.Tx, orderID string) error {
	for _, sql := range []string{
		`UPDATE order_pending_effect SET status = 'done', result = jsonb_build_object('cancelled', 'order_purged', 'orderId', $2::uuid::text), updated_at = now()
			WHERE store_id = $1 AND status = 'pending' AND (payload->>'orderId' = $2::uuid::text
			   OR (operation_kind, operation_id) IN (SELECT operation_kind, operation_id FROM settlement_operation WHERE store_id = $1 AND order_id = $2::uuid))`,
		`DELETE FROM payment WHERE store_id = $1 AND order_id = $2::uuid`,
		`DELETE FROM "order" WHERE store_id = $1 AND id = $2::uuid`,
	} {
		if _, err := tx.Exec(ctx, sql, tx.StoreID(), orderID); err != nil {
			return err
		}
	}
	return nil
}

// insertInvoicePayment returns "" when the invoice, or a payment with its reference, is recorded already. No index can
// span the two tables, hence the look first.
func insertInvoicePayment(ctx context.Context, tx *tenancy.Tx, p InvoicePayment) (id string, err error) {
	if _, err := p.State.Outcome(); err != nil {
		return "", err
	}
	err = tx.QueryRow(ctx, `INSERT INTO subscription_invoice_payment (store_id, order_id, stripe_account_id, mode, stripe_subscription_id, invoice_id, provider_ref,
		amount, currency, state, paid_at, billing_reason, origin, disposition, frontier_id, metadata)
		SELECT $1, $2::uuid, $3, $4, $5, $6, $7, $8::int, $9, $10::payment_state, $11::timestamptz, $12, $13, $14, $15::uuid, $16::text::jsonb
		WHERE NOT EXISTS (SELECT 1 FROM payment WHERE store_id = $1 AND provider_ref = $7)
		ON CONFLICT DO NOTHING RETURNING id::text`, tx.StoreID(), p.OrderID, p.AccountID, string(p.Mode), p.SubscriptionID, p.InvoiceID, p.ProviderRef,
		p.Amount, p.Currency, string(p.State), p.PaidAt, p.BillingReason, p.Origin, p.Disposition, p.FrontierID, jsonText(p.Metadata)).Scan(&id)
	if tenancy.NoRows(err) {
		return "", nil
	}
	return id, err
}

// checkDecision verifies an operator's target exists and has no other decision that grants something. It returns the
// target's terminal effects, which this decision settles.
func checkDecision(ctx context.Context, tx *tenancy.Tx, op Operation, id string, grants bool) ([]string, error) {
	var target, repeat, prior bool
	err := tx.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM settlement_operation WHERE store_id = $1 AND operation_kind = $2 AND operation_id = $3),
		EXISTS (SELECT 1 FROM settlement_operation WHERE store_id = $1 AND operation_kind = 'operator_resolution' AND operation_id = $4),
		EXISTS (SELECT 1 FROM settlement_operation WHERE store_id = $1 AND operation_kind = 'operator_resolution' AND target_kind = $2 AND target_id = $3
		  AND authorized_effects <> '{}')`, tx.StoreID(), string(op.Decision.TargetKind), op.Decision.TargetID, id).Scan(&target, &repeat, &prior)
	switch {
	case err != nil:
		return nil, err
	case !target:
		return nil, errors.New("operator resolution target operation does not exist")
	case grants && !repeat && prior:
		return nil, errors.New("an entitlement-bearing resolution already exists for this target")
	}
	return column(ctx, tx, "SELECT id::text FROM order_pending_effect WHERE store_id = $1 AND operation_kind = $2 AND operation_id = $3 AND status = 'terminal'",
		tx.StoreID(), string(op.Decision.TargetKind), op.Decision.TargetID)
}

// insertOperation returns "" when the fact is recorded already.
func insertOperation(ctx context.Context, tx *tenancy.Tx, op Operation, id string, authorized []EffectKind) (rowID string, err error) {
	var snapshot *string
	for _, m := range op.Mutations {
		if p, ok := m.(PurgeOrder); ok {
			if err := tx.QueryRow(ctx, `SELECT coalesce(jsonb_agg(jsonb_build_object('id', id, 'method', method, 'provider_ref', provider_ref, 'amount', amount, 'state', state)), '[]')::text
				FROM payment WHERE store_id = $1 AND order_id = $2`, tx.StoreID(), p.OrderID).Scan(&snapshot); err != nil {
				return "", err
			}
		}
	}
	kinds := make([]string, len(authorized))
	for i, k := range authorized {
		kinds[i] = string(k)
	}
	var target, targetID, actor, reason, account, mode, ref string
	if d := op.Decision; d != nil {
		target, targetID, actor, reason = string(d.TargetKind), d.TargetID, d.Actor, d.Reason
	}
	if p := op.Provider; p != nil {
		account, mode, ref = p.Account, string(p.Mode), p.Ref
	}
	err = tx.QueryRow(ctx, `INSERT INTO settlement_operation (store_id, operation_kind, operation_id, target_kind, target_id, actor, reason, snapshot, classification,
		authorized_effects, disposition, payment_intent, provider_account, provider_mode)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::text::jsonb, $9, $10, $11, $12, $13, $14)
		ON CONFLICT (store_id, operation_kind, operation_id) DO NOTHING RETURNING id::text`, tx.StoreID(), string(op.Kind), id, null(target), null(targetID),
		null(actor), null(reason), snapshot, null(string(op.Class)), kinds, null(op.Disposition), null(ref), null(account), null(mode)).Scan(&rowID)
	if tenancy.NoRows(err) {
		return "", nil
	}
	return rowID, err
}

// replay reports a fact recorded before. It first checks that what the operation would have changed is in place: the
// operation row alone does not prove it, and calling an unpaid order settled would hide it for good.
func replay(ctx context.Context, tx *tenancy.Tx, op Operation, id string) (Recorded, error) {
	for _, m := range op.Mutations {
		switch m := m.(type) {
		case PayOrder:
			state, found, err := orderState(ctx, tx, m.OrderID, false)
			if err != nil {
				return Recorded{}, err
			}
			payable := false
			if found {
				if payable, err = orderstate.CanTransition(state, orderstate.Paid); err != nil {
					return Recorded{}, err
				}
			}
			if !found || payable {
				return Recorded{}, fmt.Errorf("settlement replay of %q would skip an unapplied order_paid (order %s is %s)", op.Kind, m.OrderID, or(string(state), "missing"))
			}
		case InsertOrders:
			if len(m.Rows) == 0 {
				continue
			}
			if _, found, err := orderState(ctx, tx, m.Rows[0].ID, false); err != nil {
				return Recorded{}, err
			} else if !found {
				return Recorded{}, fmt.Errorf("settlement replay of %q would skip an unapplied order_insert (order %s is missing)", op.Kind, m.Rows[0].ID)
			}
		}
	}
	out := Recorded{Replayed: true}
	var class, paymentID, invoicePaymentID *string
	err := tx.QueryRow(ctx, `SELECT id::text, classification, payment_id::text, invoice_payment_id::text FROM settlement_operation
		WHERE store_id = $1 AND operation_kind = $2 AND operation_id = $3 LIMIT 1`, tx.StoreID(), string(op.Kind), id).Scan(&out.OperationRowID, &class, &paymentID, &invoicePaymentID)
	if err != nil {
		return Recorded{}, err
	}
	if out.Class, err = parseClassification(class); err != nil {
		return Recorded{}, err
	}
	if paymentID != nil {
		out.PaymentID = *paymentID
	}
	if invoicePaymentID != nil {
		out.InvoicePaymentID = *invoicePaymentID
	}
	if out.EffectIDs, err = column(ctx, tx, "SELECT id::text FROM order_pending_effect WHERE store_id = $1 AND operation_kind = $2 AND operation_id = $3",
		tx.StoreID(), string(op.Kind), id); err != nil {
		return Recorded{}, err
	}
	if op.Class != "" && out.Class != nil && *out.Class != op.Class { // the first answer stands
		err = effects.Audit(ctx, tx, "system:settlement", "settlement_operation", out.OperationRowID, "settlement_classification_replayed",
			map[string]any{"operationKind": op.Kind, "operationId": op.ID, "stored": *out.Class, "observed": op.Class})
	}
	return out, err
}

// consume uses up what the paid order had reserved and accepted: its store credit and its holds. Both do nothing unless
// the order is paid now; money on a cancelled order leaves its hold in place.
func (s *Service) consume(ctx context.Context, tx *tenancy.Tx, op Operation, id string, a applied) (consumed []string, credit *CreditReconciliation, err error) {
	orderID := or(a.orderID, op.OrderID)
	if orderID == "" && a.paymentID != "" {
		if orderID, err = paymentOrder(ctx, tx, a.paymentID); err != nil {
			return nil, nil, err
		}
	}
	if orderID == "" {
		return nil, nil, nil
	}
	paymentID := null(a.paymentID)
	if paymentID == nil { // a Paid transition has no payment of its own: the latest settled one paid it
		ids, err := column(ctx, tx, "SELECT id::text FROM payment WHERE store_id = $1 AND order_id = $2 AND state = 'Settled' ORDER BY created_at DESC LIMIT 1", tx.StoreID(), orderID)
		if err != nil {
			return nil, nil, err
		}
		if len(ids) == 1 {
			paymentID = &ids[0]
		}
	}
	metadata, err := lockMetadata(ctx, tx, orderID)
	if err != nil || orderstate.ReconciliationRequired(metadata) {
		return nil, nil, err
	}
	if credit, err = s.postCredit(ctx, tx, orderID); err != nil {
		return nil, nil, err
	}
	rows, err := s.Reservations.ConsumeForSettlement(ctx, tx, reservation.Settlement{OrderID: orderID, PaymentID: paymentID, OperationID: id})
	for _, r := range rows {
		consumed = append(consumed, r.ID)
	}
	return consumed, credit, err
}

// postCredit redeems the store credit the shopper accepted. Any failure is undone and reported, never returned: the
// provider has the money, so the settlement must commit even when the accepted snapshot no longer proves.
func (s *Service) postCredit(ctx context.Context, tx *tenancy.Tx, orderID string) (out *CreditReconciliation, err error) {
	err = locks.Savepoint(ctx, tx, func(ctx context.Context, tx *tenancy.Tx) error {
		in, err := acceptedCredit(ctx, tx, orderID)
		if err != nil || in == nil {
			return err
		}
		out, err = s.Credit.RedeemAfterSettlement(ctx, tx, *in)
		return err
	})
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	s.Log.Error("Account credit requires reconciliation", "event", "account_credit.reconciliation_required", "operation", "redeem",
		"storeId", tx.StoreID(), "orderId", orderID, "errorCode", "accepted_snapshot_invalid")
	return &CreditReconciliation{OrderID: orderID, ErrorCode: "accepted_snapshot_invalid"}, nil
}

// acceptedCredit proves the order's pricing snapshot and returns the credit in it; nil when the order holds none or is
// not paid.
func acceptedCredit(ctx context.Context, tx *tenancy.Tx, orderID string) (*CreditRedemption, error) {
	hold, err := column(ctx, tx, "SELECT id::text FROM account_credit_transaction WHERE store_id = $1 AND order_id = $2 AND kind = 'RESERVE' AND status = 'PENDING' LIMIT 1", tx.StoreID(), orderID)
	if err != nil || len(hold) == 0 {
		return nil, err
	}
	var state, currency string
	var snapshot, metadata json.RawMessage
	var t money.MoneyTotals
	err = tx.QueryRow(ctx, `SELECT state::text, currency, pricing_snapshot, metadata, subtotal, discount_total, shipping_total, tax_total, grand_total FROM "order"
		WHERE store_id = $1 AND id = $2 LIMIT 1`, tx.StoreID(), orderID).
		Scan(&state, &currency, &snapshot, &metadata, &t.Subtotal, &t.DiscountTotal, &t.ShippingTotal, &t.TaxTotal, &t.GrandTotal)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	switch st, err := orderstate.Parse(state); {
	case err != nil:
		return nil, err
	case !st.InPaidLifecycle() && st != orderstate.Refunded:
		return nil, nil
	}
	var m struct {
		Loyalty struct {
			PointsDiscount int64 `json:"pointsDiscount"`
		} `json:"loyalty"`
	}
	if len(metadata) > 0 && metadata[0] == '{' {
		if err := json.Unmarshal(metadata, &m); err != nil {
			return nil, err
		}
	}
	t.PointsDiscount = m.Loyalty.PointsDiscount
	in := money.SnapshotContext{Currency: currency, Mode: money.ModeSettlement, Totals: &t}
	rows, err := tx.Query(ctx, "SELECT id::text, quantity - edit_removed_qty FROM order_line WHERE store_id = $1 AND order_id = $2", tx.StoreID(), orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var l money.LineQuantity
		if err := rows.Scan(&l.ID, &l.Quantity); err != nil {
			return nil, err
		}
		in.OrderLines = append(in.OrderLines, l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	proven, err := money.ReadOrderPricingSnapshot(snapshot, in)
	if err != nil {
		return nil, err
	}
	if proven == nil || proven.SelectedCredit == nil {
		return nil, errors.New("Accepted credit allocation is unavailable")
	}
	return &CreditRedemption{OrderID: orderID, AppliedAmount: proven.SelectedCredit.AppliedAmount, Allocation: proven.SelectedCredit.Allocation}, nil
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func null(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// jsonText binds JSON as text; an absent value and a JSON null are both SQL NULL.
func jsonText(raw json.RawMessage) *string {
	if s := strings.TrimSpace(string(raw)); s != "" && s != "null" {
		return &s
	}
	return nil
}

func marshal(v any) (string, error) {
	b, err := jsonx.Marshal(v)
	return string(b), err
}

func sorted(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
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
