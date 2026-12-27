package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds/input"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// answer is what a payment route says. status 0 is success.
type answer struct {
	status        int
	code, message string
	state         string
	payment       string
}

func notFound() *answer {
	return &answer{status: http.StatusNotFound, code: "ORDER_NOT_FOUND", message: "order not found"}
}
func notPayable(st orderstate.State) *answer {
	return &answer{status: http.StatusConflict, code: "ORDER_NOT_PAYABLE", message: "order is not payable", state: string(st)}
}
func nothingDue(st orderstate.State) *answer {
	return &answer{status: http.StatusBadRequest, code: "ORDER_ALREADY_PAID", message: "order already fully paid", state: string(st)}
}
func busy() *answer {
	return &answer{status: http.StatusConflict, code: "PAYMENT_RETRY", message: "payment is busy, retry shortly", state: "Retry"}
}

func (a *answer) write(w http.ResponseWriter, r *http.Request, more ...extra) error {
	if a.state != "" {
		more = append([]extra{state(a.state)}, more...)
	}
	return failWith(w, r, a.status, a.code, a.message, more...)
}

// zodIssue is the shop API's body for input that fails its schema: the schema library's own text.
func zodIssue(w http.ResponseWriter, issues string) error {
	return httpx.WriteJSON(w, http.StatusBadRequest, struct {
		Success bool `json:"success"`
		Error   struct {
			Name    string `json:"name"`
			Message string `json:"message"`
		} `json:"error"`
	}{Error: struct {
		Name    string `json:"name"`
		Message string `json:"message"`
	}{"ZodError", issues}})
}

func intentToken(token json.RawMessage) string {
	if s := text(token); s != "" {
		return s
	}
	return text(fields(token)["paymentIntentId"])
}

// Pay is POST /v1/shop/orders/{code}/pay: the browser says the card was confirmed, and the engine reads the intent at
// Stripe to see for itself. It never charges. Only Stripe can be named here; offline tenders are not a shopper's to use.
func (s *Service) Pay(w http.ResponseWriter, r *http.Request) error {
	key, keyed := auth.Header(r, "Idempotency-Key")
	if keyed && key == "" {
		return zodIssue(w, "[\n  {\n    \"origin\": \"string\",\n    \"code\": \"too_small\",\n    \"minimum\": 1,\n    \"inclusive\": true,\n    \"path\": [\n      \"idempotency-key\"\n    ],\n    \"message\": \"Too small: expected string to have >=1 characters\"\n  }\n]")
	}
	if jsnum.Len(key) > 200 {
		return zodIssue(w, "[\n  {\n    \"origin\": \"string\",\n    \"code\": \"too_big\",\n    \"maximum\": 200,\n    \"inclusive\": true,\n    \"path\": [\n      \"idempotency-key\"\n    ],\n    \"message\": \"Too big: expected string to have <=200 characters\"\n  }\n]")
	}
	raw, err := input.Raw(r)
	if err != nil {
		return err
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(raw, &body) != nil || body == nil {
		return zodIssue(w, "[\n  {\n    \"expected\": \"object\",\n    \"code\": \"invalid_type\",\n    \"path\": [],\n    \"message\": \"Invalid input: expected object, received "+typeName(raw)+"\"\n  }\n]")
	}
	if text(body["method"]) != string(gateway.Stripe) {
		return zodIssue(w, "[\n  {\n    \"code\": \"invalid_value\",\n    \"values\": [\n      \"stripe\"\n    ],\n    \"path\": [\n      \"method\"\n    ],\n    \"message\": \"Invalid input: expected \\\"stripe\\\"\"\n  }\n]")
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	code, ip := r.PathValue("code"), s.ClientIP(r)
	retry, err := s.Limiter.LoginRetryAfter(r.Context(), ip, "pay:"+ratelimit.IPKey(ip)+":stripe")
	if err != nil {
		return err
	}
	if retry > 0 {
		return httpx.TooMany(retry, "too many payment attempts — try again in "+strconv.Itoa(retry)+"s")
	}
	claim := "pay:" + st.ID + ":" + code + ":stripe"
	if key != "" {
		claim += ":" + key
	}
	var out *answer
	err = s.locked(context.WithoutCancel(r.Context()), st.ID, code, func(ctx context.Context) (err error) {
		out, err = s.pay(ctx, st, code, claim, key != "", body["token"], ownerOf(r))
		return err
	})
	var pending *refunds.PendingEditError
	switch {
	case errors.Is(err, locks.ErrUnstable):
		out = busy()
	case errors.As(err, &pending):
		out = &answer{status: http.StatusConflict, code: refunds.PendingEditCode, message: err.Error(), state: refunds.PendingEditCode}
	case err != nil:
		return unreconciled(err)
	}
	if out.status != 0 {
		return out.write(w, r)
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		Code    string `json:"code"`
		State   string `json:"state"`
		Payment string `json:"payment"`
	}{code, out.state, out.payment})
}

func typeName(raw json.RawMessage) string {
	switch raw := string(raw); {
	case raw == "null":
		return "null"
	case raw == "true", raw == "false":
		return "boolean"
	case raw[0] == '"':
		return "string"
	case raw[0] == '[':
		return "array"
	}
	return "number"
}

func already(st orderstate.State) *answer {
	return &answer{state: string(st), payment: "already-processed"}
}

type prepared struct {
	order     *order
	amount    int64
	claim     string
	attemptID *string
}

func (s *Service) pay(ctx context.Context, st *tenancy.StoreRow, code, claim string, keyed bool, token json.RawMessage, by owner) (*answer, error) {
	orderID, found, err := locks.OrderIDByCode(ctx, s.DB, st.ID, code)
	if err != nil {
		return nil, err
	}
	if !found {
		return notFound(), nil
	}
	var out *answer
	var p *prepared
	err = s.Locker.WithLockedSet(ctx, st.ID, orderSubject(orderID), func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) (err error) {
		out, p, err = s.preparePay(ctx, tx, st, code, claim, token, by)
		return err
	})
	if err != nil || out != nil {
		return out, err
	}
	// Nothing is open while Stripe is read.
	result := s.Stripe.CreatePayment(ctx, gateway.PaymentInput{OrderCode: code, StoreID: st.ID, Amount: p.amount, Currency: p.order.currency, Token: token, StripeMode: stripe.ModeFromConfig(st.Config)})
	err = s.Locker.WithLockedSet(ctx, st.ID, orderSubject(orderID), func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) (err error) {
		out, err = s.recordPay(ctx, tx, held, st, p, keyed, result)
		return err
	}, locks.MustCommit())
	return out, err
}

func (s *Service) preparePay(ctx context.Context, tx *tenancy.Tx, st *tenancy.StoreRow, code, claim string, token json.RawMessage, by owner) (*answer, *prepared, error) {
	o, err := s.ownedOrder(ctx, tx, code, by)
	if err != nil {
		return nil, nil, err
	}
	if o == nil {
		return notFound(), nil, nil
	}
	if err := assertReconciled(o); err != nil {
		return nil, nil, err
	}
	intent := intentToken(token)
	durable, err := s.Settlement.RetryPreparedEdit(ctx, tx, o.id, settlement.EditMatch{Method: string(gateway.Stripe), ProviderRef: intent})
	if err != nil {
		return nil, nil, err
	}
	if durable != nil {
		return already(durable.Order), nil, nil
	}
	if !gateway.Enabled(st.Config, string(gateway.Stripe)) {
		return &answer{status: http.StatusConflict, code: "PAYMENT_METHOD_DISABLED", message: "payment method disabled: stripe", state: "Disabled"}, nil, nil
	}
	balance := o.state.InPaidLifecycle()
	if o.state != orderstate.PendingPayment && !balance {
		return notPayable(o.state), nil, nil
	}
	tender, err := s.tender(ctx, tx, o)
	if err != nil {
		return nil, nil, err
	}
	p := &prepared{order: o, claim: claim}
	if tender != nil {
		p.amount = tender.Amount
		if p.attemptID, err = boundAttempt(ctx, tx, o.id, tender.EditID, intent); err != nil {
			return nil, nil, err
		}
		if p.attemptID == nil {
			return notPayable(o.state), nil, nil
		}
	} else if p.amount, err = orderstate.AmountDue(ctx, tx, o.id, o.grandTotal); err != nil {
		return nil, nil, err
	}
	if p.amount <= 0 {
		if balance {
			return notPayable(o.state), nil, nil
		}
		return nothingDue(o.state), nil, nil
	}
	if balance {
		if tender != nil {
			p.claim += ":edit:" + tender.EditID
		} else {
			n, err := settledTenders(ctx, tx, o.id)
			if err != nil {
				return nil, nil, err
			}
			p.claim += ":balance:" + strconv.FormatInt(n, 10)
		}
	}
	var claimed bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM processed_event WHERE id = $1 AND type = 'payment')", p.claim).Scan(&claimed); err != nil {
		return nil, nil, err
	}
	if claimed {
		out, err := s.replayPay(ctx, tx, o, settlement.EditMatch{Method: string(gateway.Stripe), PaymentAttemptID: deref(p.attemptID)})
		return out, nil, err
	}
	return nil, p, nil
}

// tender returns the amount a staged edit waits for, and refuses when another edit is staged.
func (s *Service) tender(ctx context.Context, tx *tenancy.Tx, o *order) (*Tender, error) {
	t, err := s.Edits.PreparedTender(ctx, tx, o.id)
	if err != nil {
		return nil, err
	}
	allow := ""
	if t != nil {
		allow = t.EditID
	}
	return t, refunds.AssertNoPendingEdit(ctx, tx, o.id, allow)
}

// boundAttempt is the attempt for intent when the staged edit is bound to exactly that one.
func boundAttempt(ctx context.Context, tx *tenancy.Tx, orderID, editID, intent string) (*string, error) {
	if intent == "" {
		return nil, nil
	}
	var id string
	err := tx.QueryRow(ctx, `SELECT a.id::text FROM payment_attempt a JOIN order_edit e ON e.store_id = a.store_id AND e.order_id = a.order_id AND e.settlement->>'paymentAttemptId' = a.id::text
		WHERE a.store_id = $1 AND a.order_id = $2 AND a.method = 'stripe' AND a.operation = 'intent' AND a.provider_ref = $3 AND e.id = $4 LIMIT 1`, tx.StoreID(), orderID, intent, editID).Scan(&id)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	return &id, err
}

func (s *Service) replayPay(ctx context.Context, tx *tenancy.Tx, o *order, match settlement.EditMatch) (*answer, error) {
	replay, err := s.Settlement.RetryPreparedEdit(ctx, tx, o.id, match)
	if err != nil {
		return nil, err
	}
	if replay != nil {
		return already(replay.Order), nil
	}
	return already(o.state), nil
}

func (s *Service) recordPay(ctx context.Context, tx *tenancy.Tx, held *locks.Held, st *tenancy.StoreRow, p *prepared, keyed bool, result gateway.PaymentResult) (*answer, error) {
	o, err := findOrder(ctx, tx, "id = $2 LIMIT 1 FOR UPDATE", p.order.id)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return notFound(), nil
	}
	// The order can have been cancelled while Stripe was read. Settled money is recorded all the same.
	lateMoney := o.state == orderstate.Cancelled && result.State == gateway.Settled
	if o.state != orderstate.PendingPayment && !lateMoney && !o.state.InPaidLifecycle() {
		return notPayable(o.state), nil
	}
	n, err := tx.Exec(ctx, "INSERT INTO processed_event (id, store_id, type) VALUES ($1, $2, 'payment') ON CONFLICT DO NOTHING", p.claim, st.ID)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return s.replayPay(ctx, tx, o, settlement.EditMatch{Method: string(gateway.Stripe), PaymentAttemptID: deref(p.attemptID), ProviderRef: deref(result.ProviderRef)})
	}
	applied, err := s.Settlement.ApplyPayment(ctx, tx, settlement.PaymentApplication{OrderID: o.id, Method: string(gateway.Stripe), Result: result, Amount: &p.amount, PaymentAttemptID: p.attemptID})
	if err != nil {
		return nil, err
	}
	if applied.Payment == gateway.Settled && applied.Order != orderstate.Cancelled {
		var recorded *string
		if deref(result.ProviderRef) != "" {
			err := tx.QueryRow(ctx, "SELECT id::text FROM payment WHERE store_id = $1 AND order_id = $2 AND provider_ref = $3 LIMIT 1", st.ID, o.id, result.ProviderRef).Scan(&recorded)
			if err != nil && !tenancy.NoRows(err) {
				return nil, err
			}
		}
		// The money is recorded. A policy may only change what the shopper is told.
		override, err := s.Policies.ShapeResponse(ctx, tx, policy.ResponseInput{Order: o.policy(st.ID), RecordedPaymentID: recorded, Held: held})
		if err != nil {
			return nil, err
		}
		if override != nil {
			a := &answer{status: http.StatusConflict, code: override.Code, message: override.Message, state: override.Code}
			if override.State != nil {
				a.state = *override.State
			}
			return a, nil
		}
	}
	if applied.Order == orderstate.Paid && applied.Payment == gateway.Settled {
		return &answer{state: string(orderstate.Paid), payment: string(gateway.Settled)}, nil
	}
	if outcome, err := result.State.Outcome(); err != nil {
		return nil, err
	} else if outcome == gateway.NotCharged && !keyed { // without a client key the order's only claim has to stay free
		if _, err := tx.Exec(ctx, "DELETE FROM processed_event WHERE id = $1 AND type = 'payment'", p.claim); err != nil {
			return nil, err
		}
	}
	if lateMoney {
		return notPayable(orderstate.Cancelled), nil
	}
	// A balance lands on an order that is Paid already, so the order's state alone must not read as success.
	return &answer{state: string(applied.Order), payment: string(result.State)}, nil
}

var amountShape = regexp.MustCompile(`^[0-9]{1,12}$`)

// CreateIntent is POST /v1/shop/orders/{code}/payment-intent. The amount is the order's, never the client's.
func (s *Service) CreateIntent(w http.ResponseWriter, r *http.Request) error {
	var expected *int64
	if v, sent := auth.Header(r, "X-Expected-Amount"); sent {
		if !amountShape.MatchString(v) {
			return zodIssue(w, "[\n  {\n    \"origin\": \"string\",\n    \"code\": \"invalid_format\",\n    \"format\": \"regex\",\n    \"pattern\": \"/^\\\\d{1,12}$/\",\n    \"path\": [\n      \"x-expected-amount\"\n    ],\n    \"message\": \"Invalid string: must match pattern /^\\\\d{1,12}$/\"\n  }\n]")
		}
		n, _ := strconv.ParseInt(v, 10, 64)
		expected = &n
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	code := r.PathValue("code")
	if !gateway.Enabled(st.Config, string(gateway.Stripe)) {
		return failWith(w, r, http.StatusConflict, "PAYMENT_METHOD_DISABLED", "payment method disabled: stripe", state("Disabled"))
	}
	mode := stripe.ModeFromConfig(st.Config)
	creds, err := s.Stripe.Resolve(r.Context(), st.ID, mode)
	if err != nil {
		return err
	}
	if !creds.Usable(mode) {
		return failWith(w, r, http.StatusServiceUnavailable, "STRIPE_NOT_CONFIGURED", "stripe is not configured ("+string(mode)+" mode)")
	}
	var out *answer
	var more []extra
	minted := struct {
		ClientSecret string `json:"clientSecret"`
		IntentID     string `json:"intentId"`
	}{}
	// An order edit commits under the same lock, so the amount cannot change between being read and being minted.
	err = s.locked(context.WithoutCancel(r.Context()), st.ID, code, func(ctx context.Context) (err error) {
		minted.ClientSecret, minted.IntentID, out, more, err = s.mint(ctx, st.ID, code, mode, expected, ownerOf(r))
		return err
	})
	var pending *refunds.PendingEditError
	var refused *Error
	var veto *policy.VetoError
	var unavailable *policy.UnavailableError
	var held *reservation.ConflictError
	switch {
	case err == nil:
	case errors.As(err, &pending):
		return failWith(w, r, http.StatusConflict, refunds.PendingEditCode, err.Error(), state("OrderEditPending"))
	case errors.As(err, &refused):
		if refused.Code != "" {
			return refused.write(w, r)
		}
		return failWith(w, r, refused.Status, "ORDER_NOT_PAYABLE", refused.Message, state("OrderEditPending"))
	case errors.Is(err, locks.ErrUnstable):
		out = busy()
	case errors.As(err, &veto):
		st := "PolicyVeto"
		if veto.Veto.State != nil {
			st = *veto.Veto.State
		}
		return failWith(w, r, http.StatusConflict, veto.Veto.Code, veto.Veto.Message, state(st))
	case errors.As(err, &unavailable):
		return failWith(w, r, http.StatusServiceUnavailable, "PAYMENT_POLICY_UNAVAILABLE", unavailableMessage)
	case errors.As(err, &held):
		return failWith(w, r, http.StatusConflict, "RESERVATION_CONFLICT", "an item in this order is reserved by another order", state("ReservationConflict"))
	default:
		return unreconciled(err)
	}
	if out != nil {
		return out.write(w, r, more...)
	}
	return httpx.WriteJSON(w, http.StatusOK, minted)
}

// mintTries bounds how often a replayed intent that can no longer be paid is passed over for a new one.
const mintTries = 5

func (s *Service) mint(ctx context.Context, storeID, code string, mode gateway.Mode, expected *int64, by owner) (secret, intent string, out *answer, more []extra, err error) {
	orderID, found, err := locks.OrderIDByCode(ctx, s.DB, storeID, code)
	if err != nil {
		return "", "", nil, nil, err
	}
	if !found {
		return "", "", notFound(), nil, nil
	}
	var o *order
	var tender *Tender
	var amount, tenders int64
	err = s.Locker.WithLockedSet(ctx, storeID, orderSubject(orderID), func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) (err error) {
		if o, err = s.ownedOrder(ctx, tx, code, by); err != nil || o == nil {
			return err
		}
		// The policy is asked before an amount is read or a row written, so a vetoed request leaves nothing behind.
		if err := s.Policies.CheckAttempt(ctx, tx, held, policy.Stripe, o.purpose(), o.policy(storeID)); err != nil {
			return err
		}
		if tender, err = s.tender(ctx, tx, o); err != nil {
			return err
		}
		if tender != nil {
			amount = tender.Amount
			if tender.Currency != o.currency {
				return conflict("Order edit tender currency differs")
			}
		} else if amount, err = orderstate.AmountDue(ctx, tx, o.id, o.grandTotal); err != nil {
			return err
		}
		if o.state.InPaidLifecycle() {
			tenders, err = settledTenders(ctx, tx, o.id)
		}
		return err
	})
	if err != nil {
		return "", "", nil, nil, err
	}
	balance := o != nil && o.state.InPaidLifecycle()
	switch {
	case o == nil:
		return "", "", notFound(), nil, nil
	case o.state != orderstate.PendingPayment && !balance:
		return "", "", notPayable(o.state), nil, nil
	case expected != nil && amount != *expected: // a wallet must not confirm a total the shopper did not see
		return "", "", &answer{status: http.StatusConflict, code: "AMOUNT_MISMATCH", message: "the amount due differs from the authorized amount", state: string(o.state)}, []extra{{"amountDue", amount}}, nil
	case amount <= 0 && balance:
		return "", "", notPayable(o.state), nil, nil
	case amount <= 0:
		return "", "", nothingDue(o.state), nil, nil
	}
	// The key names what is being paid: this order, this amount and, for a balance, the payments before it. A repeated
	// request gets the same intent back from Stripe; one that was cancelled, or already paid an earlier balance, is passed
	// over with a numbered key.
	base := "pi:" + o.id + ":" + strconv.FormatInt(amount, 10)
	if tender != nil {
		base = "pi:" + o.id + ":edit:" + tender.EditID + ":" + strconv.FormatInt(amount, 10)
	} else if balance {
		base += ":bal" + strconv.FormatInt(tenders, 10)
	}
	for n := range mintTries {
		key := base
		if n > 0 {
			key += ":" + strconv.Itoa(n)
		}
		row := ""
		err := s.Locker.WithLockedSet(ctx, storeID, orderSubject(o.id), func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) (err error) {
			row, err = s.preMint(ctx, tx, o, tender, key, amount, mode)
			return err
		})
		if err != nil {
			return "", "", nil, nil, err
		}
		if row == "" {
			return "", "", notPayable(o.state), nil, nil
		}
		secret, intent, err := s.Stripe.CreateIntent(ctx, stripe.NewIntent{OrderCode: code, StoreID: storeID, Amount: amount, Currency: o.currency, Mode: mode, IdempotencyKey: key})
		if err != nil {
			return "", "", nil, nil, err
		}
		status := ""
		err = s.Locker.WithLockedSet(ctx, storeID, orderSubject(o.id), func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) error {
			tracked, err := bindPreMint(ctx, tx, row, o.id, intent)
			if err != nil {
				return err
			}
			status = tracked.Status
			if tender != nil {
				return s.Edits.BindTender(ctx, tx, o.id, tender.EditID, tracked.ID)
			}
			return nil
		})
		if err != nil {
			return "", "", nil, nil, err
		}
		if status != "cancelled" && !(balance && status == "settled") {
			return secret, intent, nil, nil, nil
		}
	}
	return "", "", notPayable(o.state), nil, nil
}

// assertNoOpenCharge refuses a second way to pay while a card charge of the order has no clear answer yet: it may have gone
// through. A page opened at another provider and left is not such a charge.
func assertNoOpenCharge(ctx context.Context, tx *tenancy.Tx, orderID string) error {
	var open bool
	err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM payment_attempt WHERE store_id = $1 AND order_id = $2 AND operation = 'charge' AND status IN ('processing', 'unknown', 'pending'))",
		tx.StoreID(), orderID).Scan(&open)
	if err == nil && open {
		err = &Error{Status: http.StatusConflict, Code: "PAYMENT_IN_PROGRESS", Message: "An earlier card payment for this order is still being checked. Please do not pay again yet."}
	}
	return err
}

// preMint commits the attempt row an intent will belong to, so that a crash after the mint leaves something the sweep can
// match to it. "" means the order stopped being payable.
func (s *Service) preMint(ctx context.Context, tx *tenancy.Tx, o *order, tender *Tender, key string, amount int64, mode gateway.Mode) (string, error) {
	now, err := findOrder(ctx, tx, "id = $2 LIMIT 1 FOR UPDATE", o.id)
	if err != nil || now == nil || now.state != orderstate.PendingPayment && !now.state.InPaidLifecycle() {
		return "", err
	}
	if err := assertReconciled(now); err != nil {
		return "", err
	}
	if err := assertNoOpenCharge(ctx, tx, o.id); err != nil {
		return "", err
	}
	current, err := s.Edits.PreparedTender(ctx, tx, o.id)
	if err != nil {
		return "", err
	}
	allow := ""
	if tender != nil {
		allow = tender.EditID
	}
	if err := refunds.AssertNoPendingEdit(ctx, tx, o.id, allow); err != nil {
		return "", err
	}
	if tender != nil && (current == nil || current.EditID != tender.EditID || current.Amount != amount || current.Currency != o.currency) {
		return "", nil
	}
	a, err := openPreMint(ctx, tx, o.id, key, amount, o.currency, mode)
	if err != nil {
		return "", err
	}
	if tender != nil {
		err = s.Edits.BindTender(ctx, tx, o.id, tender.EditID, a.ID)
	}
	return a.ID, err
}

// Refresh is POST /v1/shop/orders/{code}/payment/refresh: the confirmation page asks whether the money arrived, for when
// the webhook is late or lost.
func (s *Service) Refresh(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	code := r.PathValue("code")
	var o *order
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		o, err = s.ownedOrder(ctx, tx, code, ownerOf(r))
		return err
	})
	if err != nil {
		return err
	}
	if o == nil {
		return notFound().write(w, r)
	}
	type intent struct {
		IntentID string        `json:"intentId"`
		Outcome  IntentOutcome `json:"outcome"`
	}
	out := struct {
		Code    string           `json:"code"`
		State   orderstate.State `json:"state"`
		Intents []intent         `json:"intents"`
	}{code, o.state, []intent{}}
	if s.ClaimReconcileSlot(st.ID, o.id) {
		res, err := s.ReconcileOrder(context.WithoutCancel(r.Context()), st.ID, OrderRef{ID: o.id}, "shopper:refresh", true)
		if err != nil {
			return err
		}
		if res.State != "" {
			out.State = res.State
		}
		for _, i := range res.Intents {
			out.Intents = append(out.Intents, intent{i.IntentID, i.Outcome})
		}
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}
