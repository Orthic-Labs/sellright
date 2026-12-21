package settlement

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

var errMismatch = errors.New("Payment reference does not match the order and amount")

// PaymentApplication is one provider answer for one order.
type PaymentApplication struct {
	OrderID, Method  string
	Result           gateway.PaymentResult
	Amount           *int64 // what was charged; nil means the order's whole total
	EditID           string // the order edit this payment settles, if it was taken for one
	PaymentAttemptID *string
}

type PaymentApplied struct {
	Order   orderstate.State
	Payment gateway.State
}

// ApplyPayment records a provider's answer and, when settled money covers the order, pays it. The browser's
// confirmation and the provider's webhook both end here, in either order, any number of times: the same payment is
// recorded once and fulfilled once. It takes the order's lock set unless the caller holds it. The caller owns the
// transaction and must roll it back on an error; use locks.MustCommit when the provider has moved money.
func (s *Service) ApplyPayment(ctx context.Context, tx *tenancy.Tx, in PaymentApplication) (out PaymentApplied, err error) {
	if _, err := in.Result.State.Outcome(); err != nil {
		return out, err
	}
	err = s.Locker.WithLockedSetInTx(ctx, tx, []locks.Subject{orderSubject(in.OrderID)}, func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) error {
		out, err = s.applyPayment(ctx, tx, in)
		return err
	})
	return out, err
}

type storedPayment struct {
	id, orderID             string
	amount                  int64
	state                   gateway.State
	account, mode, currency *string
}

func (s *Service) applyPayment(ctx context.Context, tx *tenancy.Tx, in PaymentApplication) (PaymentApplied, error) {
	if _, err := lockMetadata(ctx, tx, in.OrderID); err != nil {
		return PaymentApplied{}, err
	}
	order, err := loadOrder(ctx, tx, in.OrderID)
	if err != nil {
		return PaymentApplied{}, errors.Join(errors.New("Payment order is missing"), err)
	}
	quarantined := orderstate.ReconciliationRequired(order.Metadata)
	amount := order.GrandTotal
	if in.Amount != nil {
		amount = *in.Amount
	}
	account, mode := gatewayIdentity(in.Result.Metadata)
	result := func(p gateway.State) PaymentApplied { return PaymentApplied{order.State, p} }

	paymentID, err := newID()
	if err != nil {
		return PaymentApplied{}, err
	}
	var mutation Mutation = InsertPayments{[]Payment{{ID: paymentID, OrderID: order.ID, Method: in.Method, Amount: amount, State: in.Result.State, ProviderRef: in.Result.ProviderRef,
		GatewayAccount: account, GatewayMode: mode, Currency: &order.Currency, ErrorMessage: in.Result.ErrorMessage, Metadata: in.Result.Metadata}}}
	if ref := in.Result.ProviderRef; ref != nil && *ref != "" {
		known, err := findPayment(ctx, tx, in.Method, *ref, account, mode)
		if err != nil {
			return PaymentApplied{}, err
		}
		if known != nil {
			if known.orderID != order.ID || known.amount != amount || differ(known.currency, &order.Currency) || differ(known.mode, mode) || differ(known.account, account) {
				return PaymentApplied{}, errMismatch
			}
			if mode != nil && known.mode == nil || account != nil && known.account == nil {
				if _, err := s.Record(ctx, tx, Operation{Kind: PaymentStateProgress, ID: known.id, Mutations: []Mutation{IdentifyPayment{known.id, mode, account}}}); err != nil {
					return PaymentApplied{}, err
				}
			}
			// A late or repeated answer must not take back captured money or a held authorization.
			if known.state == gateway.Settled || known.state == gateway.Authorized && in.Result.State == gateway.Pending ||
				known.state != gateway.Pending && in.Result.State != gateway.Settled && known.state == in.Result.State {
				if known.state == gateway.Settled && !quarantined {
					activated, err := s.Edits.ActivatePreparedOrderEdit(ctx, tx, EditActivation{order.ID, known.id, in.PaymentAttemptID})
					if err != nil {
						return PaymentApplied{}, err
					}
					if activated {
						return s.live(ctx, tx, order.ID, known.state)
					}
				}
				return result(known.state), nil
			}
			paymentID = known.id
			mutation = AdvancePayment{PaymentID: known.id, State: in.Result.State, Metadata: in.Result.Metadata, ErrorMessage: in.Result.ErrorMessage}
		}
	}
	settled := in.Result.State == gateway.Settled
	op := Operation{Kind: PaymentSettled, ID: paymentID, Mutations: []Mutation{mutation}}
	if !settled || quarantined { // recorded, and nothing follows from it
		op.OrderID = order.ID
		if !settled {
			op.Kind = PaymentStateProgress
		}
		r, err := s.Record(ctx, tx, op)
		if err == nil && r.PaymentID == "" {
			err = errMismatch
		}
		return result(in.Result.State), err
	}

	// A staged edit still shows the order's old economics. Record the money first, then let activation publish the edit
	// and its effects.
	if staged, err := orderstate.HasPendingEdit(ctx, tx, order.ID); err != nil {
		return PaymentApplied{}, err
	} else if staged {
		if err := s.mustRecord(ctx, tx, op); err != nil {
			return PaymentApplied{}, err
		}
		if _, err := s.Edits.ActivatePreparedOrderEdit(ctx, tx, EditActivation{order.ID, paymentID, in.PaymentAttemptID}); err != nil {
			return PaymentApplied{}, err
		}
		return s.live(ctx, tx, order.ID, gateway.Settled)
	}

	// Paid only once the settled tenders together cover the total: a gift card may have paid a part before this.
	due, err := orderstate.AmountDue(ctx, tx, order.ID, order.GrandTotal)
	if err != nil {
		return PaymentApplied{}, err
	}
	remaining := due - amount
	payable, err := orderstate.CanTransition(order.State, orderstate.Paid)
	if err != nil {
		return PaymentApplied{}, err
	}
	balance := !payable && order.State.InPaidLifecycle() && remaining >= 0
	if balance && remaining == 0 { // the edit is paid for: licences and held-back points follow
		if in.EditID != "" {
			op.Kind, op.ID = OrderEditBalanceSettled, in.EditID
		}
		op.Effects = EditBalanceEffects(order.ID, order.CustomerID, true, "", effects.Now())
	}
	if err := s.mustRecord(ctx, tx, op); err != nil {
		return PaymentApplied{}, err
	}
	switch {
	case payable && remaining <= 0:
		paidAt := effects.Now()
		_, err := s.Record(ctx, tx, Operation{Kind: OrderPaidTransition, ID: order.ID, OrderID: order.ID, Mutations: []Mutation{PayOrder{OrderID: order.ID, PlacedAt: paidAt}},
			Effects: PaidOrderEffects(PaidOrder{OrderID: order.ID, CustomerID: order.CustomerID, PaidAt: paidAt, Variant: Settle})})
		return PaymentApplied{orderstate.Paid, gateway.Settled}, err
	case payable: // still owed
		return result(gateway.Settled), nil
	case balance:
		return result(gateway.Settled), auditTransition(ctx, tx, order.ID, "balance_payment", order.State,
			map[string]any{"amount": amount, "method": in.Method, "providerRef": in.Result.ProviderRef})
	}
	return result(in.Result.State), s.RecordLatePayment(ctx, tx, effects.LatePayment{OrderID: order.ID, OrderCode: order.Code, OrderState: order.State,
		Method: in.Method, Currency: order.Currency, ProviderRef: in.Result.ProviderRef, Amount: amount})
}

func (s *Service) mustRecord(ctx context.Context, tx *tenancy.Tx, op Operation) error {
	r, err := s.Record(ctx, tx, op)
	if err == nil && !r.Created && !r.Replayed {
		err = errMismatch
	}
	return err
}

// live reads the state after an edit was activated.
func (s *Service) live(ctx context.Context, tx *tenancy.Tx, orderID string, payment gateway.State) (PaymentApplied, error) {
	state, found, err := orderState(ctx, tx, orderID, false)
	if err == nil && !found {
		err = errors.New("Payment order is missing")
	}
	return PaymentApplied{state, payment}, err
}

// findPayment locks the payment with this reference. A Stripe id belongs to one account and mode for good, so a row
// written before its mode was known must still be found. NMI and Sezzle ids can repeat across accounts, so for them the
// account and mode are part of the match.
func findPayment(ctx context.Context, tx *tenancy.Tx, method, ref string, account, mode *string) (*storedPayment, error) {
	var p storedPayment
	var state string
	err := tx.QueryRow(ctx, `SELECT id::text, order_id::text, amount, state::text, gateway_account, gateway_mode, currency FROM payment
		WHERE store_id = $1 AND method = $2 AND provider_ref = $3
		  AND ($2 = 'stripe' OR coalesce(gateway_account, '') = coalesce($4, '') AND coalesce(gateway_mode, '') = coalesce($5, ''))
		LIMIT 1 FOR UPDATE`, tx.StoreID(), method, ref, account, mode).Scan(&p.id, &p.orderID, &p.amount, &state, &p.account, &p.mode, &p.currency)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p.state = gateway.State(state)
	_, err = p.state.Outcome()
	return &p, err
}

// differ is true when both are known and unequal.
func differ(a, b *string) bool { return a != nil && b != nil && *a != "" && *a != *b }

func gatewayIdentity(metadata json.RawMessage) (account, mode *string) {
	var m struct {
		Gateway struct {
			AccountID *string `json:"accountId"`
			Mode      *string `json:"mode"`
		} `json:"gateway"`
	}
	if json.Unmarshal(metadata, &m) != nil {
		return nil, nil
	}
	return m.Gateway.AccountID, m.Gateway.Mode
}

func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}

func auditTransition(ctx context.Context, tx *tenancy.Tx, orderID, action string, state orderstate.State, data map[string]any) error {
	b, err := marshal(data)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_log (store_id, actor, entity, entity_id, action, from_state, to_state, data)
		VALUES ($1, 'system:settle', 'order', $2, $3, $4, $4, $5::text::jsonb)`, tx.StoreID(), orderID, action, string(state), b)
	return err
}

// RecordLatePayment flags money that settled on an order that can no longer be paid, for instance a capture that landed
// after the order was cancelled. The payment row exists already; this makes sure a person hears of it.
func (s *Service) RecordLatePayment(ctx context.Context, tx *tenancy.Tx, p effects.LatePayment) error {
	if err := auditTransition(ctx, tx, p.OrderID, "payment_after_cancel", p.OrderState, map[string]any{"reason": "settled_payment_on_non_payable_order",
		"needsReconciliation": true, "amount": p.Amount, "method": p.Method, "providerRef": p.ProviderRef}); err != nil {
		return err
	}
	return s.Effects.AlertLatePayment(ctx, tx, p)
}

// EditMatch narrows RetryPreparedEdit to one attempt; an empty field does not narrow.
type EditMatch struct{ PaymentAttemptID, ProviderRef, IdempotencyKey, Method string }

// RecoveredEdit is a staged edit whose payment had settled without the edit going live.
type RecoveredEdit struct {
	PaymentAttemptID, PaymentID string
	Order                       orderstate.State
}

// RetryPreparedEdit activates a staged edit when its payment is settled and agrees with the attempt in every field. It
// is the recovery path. The caller holds the order's lock set. nil means there was nothing to recover.
func (s *Service) RetryPreparedEdit(ctx context.Context, tx *tenancy.Tx, orderID string, match EditMatch) (*RecoveredEdit, error) {
	var metadata json.RawMessage
	err := tx.QueryRow(ctx, `SELECT metadata FROM "order" WHERE store_id = $1 AND id = $2 LIMIT 1`, tx.StoreID(), orderID).Scan(&metadata)
	if err != nil && !tenancy.NoRows(err) || orderstate.ReconciliationRequired(metadata) {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT e.settlement, a.id::text, p.id::text
		FROM order_edit e
		JOIN payment_attempt a ON a.store_id = e.store_id AND a.order_id = e.order_id AND a.id::text = e.settlement->>'paymentAttemptId'
		JOIN LATERAL (
		  SELECT * FROM payment x WHERE x.store_id = e.store_id AND x.order_id = e.order_id AND x.state = 'Settled'
		    AND CASE WHEN a.payment_id IS NOT NULL THEN x.id = a.payment_id ELSE x.method = a.method AND x.provider_ref = a.provider_ref
		      AND (a.method = 'stripe' OR x.gateway_account = a.account_id AND x.gateway_mode = a.mode) END LIMIT 1) p ON true
		WHERE e.store_id = $1 AND e.order_id = $2 AND a.operation IN ('intent', 'charge', 'session')
		  AND ($3 = '' OR a.id::text = $3) AND ($4 = '' OR a.provider_ref = $4) AND ($5 = '' OR a.method = $5)
		  AND ($6 = '' OR a.idempotency_key IN ($6, $6 || ':edit:' || e.id::text))
		  AND p.method = a.method AND p.amount = a.amount AND p.currency = a.currency AND a.provider_ref <> '' AND p.provider_ref = a.provider_ref
		  AND (a.method = 'stripe' OR p.gateway_account = a.account_id AND p.gateway_mode = a.mode)`,
		tx.StoreID(), orderID, match.PaymentAttemptID, match.ProviderRef, match.Method, match.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found *RecoveredEdit
	for rows.Next() {
		var settlement json.RawMessage
		var r RecoveredEdit
		if err := rows.Scan(&settlement, &r.PaymentAttemptID, &r.PaymentID); err != nil {
			return nil, err
		}
		if found == nil && orderstate.PendingEditStage(settlement) {
			found = &r
		}
	}
	if err := rows.Err(); err != nil || found == nil {
		return nil, err
	}
	if _, err := s.Edits.ActivatePreparedOrderEdit(ctx, tx, EditActivation{orderID, found.PaymentID, &found.PaymentAttemptID}); err != nil {
		return nil, err
	}
	live, err := s.live(ctx, tx, orderID, gateway.Settled)
	found.Order = live.Order
	return found, err
}
