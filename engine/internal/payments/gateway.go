package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	labels "github.com/Orthic-Labs/sellright/engine/internal/fulfilment/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/nmi"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/sezzle"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds/input"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Attempt is a payment_attempt row.
type Attempt = refunds.Attempt

// View is an attempt as a client sees it: its id and status, then whatever its stored result holds, in stored order.
type View struct {
	AttemptID, Status string
	result            json.RawMessage
}

func viewOf(a *Attempt) *View { return &View{a.ID, a.Status, a.Result} }

func (v *View) MarshalJSON() ([]byte, error) {
	head, err := jsonx.Marshal(struct {
		AttemptID string `json:"attemptId"`
		Status    string `json:"status"`
	}{v.AttemptID, v.Status})
	if err != nil || len(fields(v.result)) == 0 {
		return head, err
	}
	rest, err := jsonx.Marshal(v.result)
	if err != nil {
		return nil, err
	}
	return append(append(head[:len(head)-1], ','), rest[1:]...), nil
}

// operation is what an attempt of a method does: NMI charges a card, Sezzle opens a page the shopper pays on.
func operation(m gateway.Method) string {
	if m == gateway.Sezzle {
		return "session"
	}
	return "charge"
}

// Charge asks for one gateway payment.
type Charge struct {
	Method               gateway.Method // nmi or sezzle
	Code, IdempotencyKey string
	Token                json.RawMessage // the tokenized card, never card data
	Card                 json.RawMessage // brand and last four digits for the receipt, already checked
	By                   owner
}

func policyError(err error) error {
	var veto *policy.VetoError
	var unavailable *policy.UnavailableError
	switch {
	case errors.As(err, &veto):
		code := veto.Veto.Code
		if code == "" {
			code = "PAYMENT_POLICY_VETO"
		}
		return &Error{http.StatusConflict, veto.Veto.Message, code, veto.Veto.State}
	case errors.As(err, &unavailable):
		return &Error{Status: http.StatusServiceUnavailable, Message: unavailableMessage, Code: "PAYMENT_POLICY_UNAVAILABLE"}
	}
	return err
}

// StartCharge charges a card once for what the order owes, or opens a Sezzle page for it. The attempt row is committed
// before the provider is called, and while it is unresolved no other attempt can start.
func (s *Service) StartCharge(ctx context.Context, st *tenancy.StoreRow, in Charge) (out *View, err error) {
	err = s.locked(context.WithoutCancel(ctx), st.ID, in.Code, func(ctx context.Context) (err error) {
		out, err = s.startCharge(ctx, st, in)
		return err
	})
	return out, err
}

func (s *Service) startCharge(ctx context.Context, st *tenancy.StoreRow, in Charge) (*View, error) {
	orderID, found, err := locks.OrderIDByCode(ctx, s.DB, st.ID, in.Code)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, refuse(http.StatusNotFound, "Order not found")
	}
	var attempt, existing *Attempt
	var session sezzle.SessionInput
	var o *order
	var account gateway.Account
	err = s.Locker.WithLockedSet(ctx, st.ID, orderSubject(orderID), func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) (err error) {
		attempt, existing = nil, nil
		if o, err = s.ownedOrder(ctx, tx, in.Code, in.By); err != nil {
			return err
		}
		if o == nil {
			return refuse(http.StatusNotFound, "Order not found")
		}
		if err := assertReconciled(o); err != nil {
			return err
		}
		// Asked before the replay lookup: a policy that refuses now refuses a repeated request too.
		if err := s.Policies.CheckAttempt(ctx, tx, held, policy.Provider(in.Method), o.purpose(), o.policy(st.ID)); err != nil {
			return policyError(err)
		}
		attempt, existing, session, account, err = s.prepareCharge(ctx, tx, st, o, in)
		return err
	})
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return viewOf(existing), nil
	}
	if in.Method == gateway.Sezzle {
		return s.openSession(ctx, st.ID, attempt.ID, session)
	}
	billing := o.billing
	if len(billing) == 0 || string(billing) == "null" {
		billing = o.shippingAddress
	}
	var address map[string]any
	_ = json.Unmarshal(billing, &address)
	result := s.NMI.CreatePayment(ctx, gateway.PaymentInput{OrderCode: in.Code, StoreID: st.ID, AttemptID: attempt.ID, Account: &account, BillingAddress: address,
		Amount: attempt.Amount, Currency: attempt.Currency, Token: in.Token})
	if len(in.Card) > 0 && result.State == gateway.Settled {
		if m, err := with(result.Metadata, "card", in.Card); err == nil { // the receipt's card label never costs the record of a charge
			result.Metadata = m
		}
	}
	return s.finish(ctx, st.ID, attempt.ID, result)
}

func (s *Service) prepareCharge(ctx context.Context, tx *tenancy.Tx, st *tenancy.StoreRow, o *order, in Charge) (created, existing *Attempt, session sezzle.SessionInput, account gateway.Account, err error) {
	none, no := gateway.Account{}, sezzle.SessionInput{}
	durable, err := s.Settlement.RetryPreparedEdit(ctx, tx, o.id, settlement.EditMatch{Method: string(in.Method), IdempotencyKey: in.IdempotencyKey})
	if err != nil {
		return nil, nil, no, none, err
	}
	if durable != nil {
		existing, err = refunds.FindAttempt(ctx, tx, "id = $2", durable.PaymentAttemptID)
		return nil, existing, no, none, err
	}
	if !gateway.Enabled(st.Config, string(in.Method)) {
		return nil, nil, no, none, conflict("Payment method disabled")
	}
	if account, err = s.Accounts.ForStore(ctx, st.ID, in.Method, st.Config); err != nil {
		return nil, nil, no, none, refuse(http.StatusServiceUnavailable, "Payment account is not configured")
	}
	tender, err := s.tender(ctx, tx, o)
	var pending *refunds.PendingEditError
	if errors.As(err, &pending) {
		return nil, nil, no, none, &Error{Status: http.StatusConflict, Message: err.Error(), Code: refunds.PendingEditCode}
	}
	if err != nil {
		return nil, nil, no, none, err
	}
	// A balance is a second payment, so its key carries the count of settled payments. The bare key is looked up as well:
	// a repeated checkout request must get its old answer, not a charge for the balance.
	balance := o.state.InPaidLifecycle()
	key, keys := in.IdempotencyKey, []string{in.IdempotencyKey}
	switch {
	case tender != nil:
		key += ":edit:" + tender.EditID
		keys = []string{key}
	case balance:
		n, err := settledTenders(ctx, tx, o.id)
		if err != nil {
			return nil, nil, no, none, err
		}
		key += ":balance:" + strconv.FormatInt(n, 10)
		keys = append(keys, key)
	}
	for _, k := range keys {
		if existing, err = refunds.FindAttempt(ctx, tx, "idempotency_key = $2", k); err != nil {
			return nil, nil, no, none, err
		}
		if existing != nil {
			err = s.checkReplay(ctx, tx, o, existing, in.Method, account)
			if err == nil && tender != nil && existing.Status != "settled" {
				err = s.Edits.BindTender(ctx, tx, o.id, tender.EditID, existing.ID)
			}
			return nil, existing, no, account, err
		}
	}
	if o.state != orderstate.PendingPayment && !balance {
		return nil, nil, no, none, conflict("Order is not payable")
	}
	var active bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM payment_attempt WHERE store_id = $1 AND order_id = $2 AND status IN ('processing', 'unknown', 'pending'))", st.ID, o.id).Scan(&active); err != nil {
		return nil, nil, no, none, err
	}
	if active {
		return nil, nil, no, none, conflict("Resolve the existing payment before starting another")
	}
	var amount int64
	if tender != nil {
		amount = tender.Amount
		if tender.Currency != o.currency {
			return nil, nil, no, none, conflict("Order edit tender currency differs")
		}
	} else if amount, err = orderstate.AmountDue(ctx, tx, o.id, o.grandTotal); err != nil {
		return nil, nil, no, none, err
	}
	if amount <= 0 {
		return nil, nil, no, none, conflict("Order is already paid")
	}
	if in.Method == gateway.NMI && len(in.Token) == 0 {
		return nil, nil, no, none, refuse(http.StatusBadRequest, "Payment token required")
	}
	id := newID()
	identity := account.Identity()
	if in.Method == gateway.Sezzle {
		if session, err = sessionOf(ctx, tx, st.Config, o, account, id, amount, tender != nil); err != nil {
			return nil, nil, no, none, err
		}
	} else if identity, err = with(identity, "orderReference", nmi.OrderReference(o.code, id)); err != nil {
		return nil, nil, no, none, err
	}
	fingerprint, err := chargeFingerprint(o.id, amount, o.currency, account)
	if err != nil {
		return nil, nil, no, none, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO payment_attempt (id, store_id, order_id, operation, method, account_id, mode, amount, currency, idempotency_key, fingerprint, context)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::text::jsonb)`, id, st.ID, o.id, operation(in.Method), string(in.Method), account.AccountID, string(account.Mode), amount, o.currency, key, fingerprint, string(identity)); err != nil {
		return nil, nil, no, none, err
	}
	if tender != nil {
		if err := s.Edits.BindTender(ctx, tx, o.id, tender.EditID, id); err != nil {
			return nil, nil, no, none, err
		}
	}
	created, err = refunds.FindAttempt(ctx, tx, "id = $2", id)
	return created, nil, session, account, err
}

// chargeFingerprint hashes what is charged and through which account, in the source's field order.
func chargeFingerprint(orderID string, amount int64, currency string, account gateway.Account) (string, error) {
	b, err := jsonx.Marshal(struct {
		OrderID   string `json:"orderId"`
		Operation string `json:"operation"`
		Amount    int64  `json:"amount"`
		Currency  string `json:"currency"`
	}{orderID, operation(account.Method), amount, currency})
	if err != nil {
		return "", err
	}
	return hashHex(string(b[:len(b)-1]) + "," + string(account.Identity()[1:])), nil
}

func (s *Service) checkReplay(ctx context.Context, tx *tenancy.Tx, o *order, a *Attempt, method gateway.Method, account gateway.Account) error {
	other := conflict("Idempotency key belongs to a different payment")
	if a.OrderID != o.id || a.Method != string(method) || a.Operation != operation(method) {
		return other
	}
	if a.Status == "settled" {
		_, err := s.Settlement.RetryPreparedEdit(ctx, tx, o.id, settlement.EditMatch{PaymentAttemptID: a.ID})
		return err
	}
	if a.AccountID != account.AccountID || a.Mode != string(account.Mode) {
		return other
	}
	if gateway.AssertEnvironment(account, a.Context) != nil {
		return errEnvironment
	}
	return nil
}

var errEnvironment = &Error{Status: http.StatusConflict, Message: "Payment gateway environment changed; restore the original account configuration"}

// sessionOf describes the order to Sezzle: its lines as they are billed, or one line when an edit waits for its payment.
func sessionOf(ctx context.Context, tx *tenancy.Tx, config json.RawMessage, o *order, account gateway.Account, attemptID string, amount int64, edit bool) (out sezzle.SessionInput, err error) {
	in := sezzle.Snapshot{Account: account, AttemptID: attemptID, Amount: amount, Balance: o.state.InPaidLifecycle(), Code: o.code, Currency: o.currency, ReceiptToken: deref(o.receipt), GrandTotal: o.grandTotal,
		ShippingAddress: o.shippingAddress, BillingAddress: o.billing, StorefrontURL: text(fields(config)["storefrontUrl"]), Email: text(fields(fields(o.metadata)["contact"])["email"])}
	if o.customerID != nil {
		var email string
		err := tx.QueryRow(ctx, "SELECT email, first_name, last_name FROM customer WHERE store_id = $1 AND id = $2 LIMIT 1", tx.StoreID(), *o.customerID).Scan(&email, &in.FirstName, &in.LastName)
		if err != nil && !tenancy.NoRows(err) {
			return out, err
		}
		in.Named = err == nil
		if in.Email == "" {
			in.Email = email
		}
	}
	if edit {
		in.Subtotal, in.GrandTotal = amount, amount
		in.Lines = []sezzle.Line{{Name: "Order " + o.code + " balance", SKU: "order-edit-balance", Quantity: 1, UnitPrice: amount}}
	} else {
		if err := tx.QueryRow(ctx, `SELECT subtotal, discount_total, shipping_total, tax_total FROM "order" WHERE store_id = $1 AND id = $2`, tx.StoreID(), o.id).
			Scan(&in.Subtotal, &in.DiscountTotal, &in.ShippingTotal, &in.TaxTotal); err != nil {
			return out, err
		}
		rows, err := tx.Query(ctx, "SELECT product_name, variant_name, variant_sku, quantity - edit_removed_qty, unit_price FROM order_line WHERE store_id = $1 AND order_id = $2", tx.StoreID(), o.id)
		if err != nil {
			return out, err
		}
		defer rows.Close()
		for rows.Next() {
			var product *string
			var variant string
			var l sezzle.Line
			if err := rows.Scan(&product, &variant, &l.SKU, &l.Quantity, &l.UnitPrice); err != nil {
				return out, err
			}
			l.Name = labels.LineLabel(product, variant)
			in.Lines = append(in.Lines, l)
		}
		if err := rows.Err(); err != nil {
			return out, err
		}
		changes, err := tx.Query(ctx, "SELECT label, amount FROM order_adjustment WHERE store_id = $1 AND order_id = $2", tx.StoreID(), o.id)
		if err != nil {
			return out, err
		}
		defer changes.Close()
		for changes.Next() {
			var a sezzle.Adjustment
			if err := changes.Scan(&a.Label, &a.Amount); err != nil {
				return out, err
			}
			in.Adjustments = append(in.Adjustments, a)
		}
		if err := changes.Err(); err != nil {
			return out, err
		}
	}
	if out, err = sezzle.Prepare(in); err != nil {
		return out, refuse(http.StatusBadRequest, err.Error())
	}
	return out, nil
}

// openSession asks Sezzle for the page. A session whose answer was lost is held as unknown: the shopper never saw it, and
// Sezzle's webhooks name the attempt.
func (s *Service) openSession(ctx context.Context, storeID, attemptID string, in sezzle.SessionInput) (out *View, err error) {
	status, ref := "pending", (*string)(nil)
	var stored any
	session, failed := s.sezzle.CreateSession(ctx, in)
	if failed != nil {
		s.Log.Error("Sezzle session failed", "attemptId", attemptID, "err", failed)
		status, stored = "unknown", map[string]string{"error": "Sezzle session requires reconciliation"}
	} else {
		ref, stored = &session.ProviderRef, map[string]string{"checkoutUrl": session.CheckoutURL}
	}
	b, err := jsonx.Marshal(stored)
	if err != nil {
		return nil, err
	}
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE payment_attempt SET status = $3, provider_ref = coalesce($4, provider_ref), result = $5::text::jsonb, updated_at = $6 WHERE id = $1 AND store_id = $2`,
			attemptID, storeID, status, ref, string(b), effects.Now()); err != nil {
			return err
		}
		a, err := refunds.FindAttempt(ctx, tx, "id = $2", attemptID)
		if err == nil && a != nil {
			out = viewOf(a)
		}
		return err
	})
	if err == nil && failed != nil {
		err = conflict("Sezzle session could not be confirmed; contact the store")
	}
	return out, err
}

// Finish records what a provider says about an attempt, for a caller that asked it: the Sezzle capture, release and
// expiry. The caller holds the order's payment lock (LockKey).
func (s *Service) Finish(ctx context.Context, storeID, attemptID string, result gateway.PaymentResult) (*View, error) {
	return s.finish(ctx, storeID, attemptID, result)
}

// finish records a provider's answer on the attempt and the order. It runs after money may have moved, so it waits for
// its locks however long that takes. An attempt that settled before is left alone.
func (s *Service) finish(ctx context.Context, storeID, attemptID string, result gateway.PaymentResult) (out *View, err error) {
	ctx = context.WithoutCancel(ctx)
	var orderID string
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "SELECT order_id::text FROM payment_attempt WHERE id = $1 AND store_id = $2 LIMIT 1", attemptID, storeID).Scan(&orderID)
	})
	if tenancy.NoRows(err) {
		return nil, refuse(http.StatusNotFound, "Payment not found")
	}
	if err != nil {
		return nil, err
	}
	err = s.Locker.WithLockedSet(ctx, storeID, orderSubject(orderID), func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) (err error) {
		out, err = s.finishLocked(ctx, tx, attemptID, result)
		return err
	}, locks.MustCommit())
	return out, err
}

func (s *Service) finishLocked(ctx context.Context, tx *tenancy.Tx, attemptID string, result gateway.PaymentResult) (*View, error) {
	a, err := refunds.FindAttempt(ctx, tx, "id = $2 LIMIT 1 FOR UPDATE", attemptID)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, refuse(http.StatusNotFound, "Payment not found")
	}
	if a.Status == "settled" {
		_, err := s.Settlement.RetryPreparedEdit(ctx, tx, a.OrderID, settlement.EditMatch{PaymentAttemptID: a.ID})
		return viewOf(a), err
	}
	o, err := findOrder(ctx, tx, "id = $2 LIMIT 1 FOR UPDATE", a.OrderID)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return nil, refuse(http.StatusNotFound, "Order not found")
	}
	// NMI's test mode is a switch on their side. A charge proven to be a test is recorded as one, whatever mode the store is
	// set to, so it can never pass for money.
	mode := a.Mode
	source := ""
	if a.Method == string(gateway.NMI) && a.Mode == string(gateway.Live) && result.State == gateway.Settled {
		if source = testMark(result.Metadata); source != "" {
			mode = string(gateway.Test)
		}
	}
	identity := map[string]any{"accountId": a.AccountID, "storeId": tx.StoreID(), "method": a.Method, "mode": mode}
	if a.Method == string(gateway.NMI) {
		env, err := gateway.RecordedEnvironment(a.Context, gateway.Mode(a.Mode))
		if err != nil {
			return nil, err
		}
		identity["nmiEnvironment"] = env
	}
	pairs := []any{"gateway", identity}
	if source != "" {
		pairs = append(pairs, "testMode", map[string]any{"detected": true, "source": source, "configuredMode": a.Mode})
	}
	reconcile := result.NeedsReconciliation()
	if result.Metadata, err = with(result.Metadata, pairs...); err != nil {
		return nil, err
	}
	ref := deref(result.ProviderRef)
	applied := o.state
	var paymentID *string
	if ref != "" {
		out, err := s.Settlement.ApplyPayment(ctx, tx, settlement.PaymentApplication{OrderID: o.id, Method: a.Method, Result: result, Amount: &a.Amount, PaymentAttemptID: &a.ID})
		if err != nil {
			return nil, err
		}
		applied = out.Order
		err = tx.QueryRow(ctx, `SELECT id::text FROM payment WHERE store_id = $1 AND order_id = $2 AND method = $3 AND provider_ref = $4 AND coalesce(gateway_account, '') = $5
			AND coalesce(gateway_mode, '') = $6 LIMIT 1`, tx.StoreID(), o.id, a.Method, ref, a.AccountID, mode).Scan(&paymentID)
		if err != nil && !tenancy.NoRows(err) {
			return nil, err
		}
	}
	status := "pending"
	switch result.State {
	case gateway.Settled:
		status = "settled"
	case gateway.Failed, gateway.Declined:
		status = "failed"
	case gateway.Pending, gateway.Authorized:
		if reconcile {
			status = "unknown"
		}
	}
	stored := map[string]any{"state": applied, "payment": result.State}
	if status == "unknown" {
		stored["error"] = "Payment requires reconciliation"
	}
	if (status == "failed" || status == "unknown") && deref(result.ErrorMessage) != "" {
		stored["message"] = *result.ErrorMessage // written for the shopper; the gateway's own words are never in it
	}
	b, err := jsonx.Marshal(stored)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE payment_attempt SET status = $3, provider_ref = $4, mode = $5, payment_id = coalesce($6, payment_id), result = $7::text::jsonb, updated_at = $8
		WHERE id = $1 AND store_id = $2`, a.ID, tx.StoreID(), status, result.ProviderRef, mode, paymentID, string(b), effects.Now()); err != nil {
		return nil, err
	}
	if a, err = refunds.FindAttempt(ctx, tx, "id = $2", a.ID); err != nil {
		return nil, err
	}
	return viewOf(a), nil
}

// testMark is what proved an NMI transaction to be a test, or "".
func testMark(metadata json.RawMessage) string {
	m := fields(fields(metadata)["testMode"])
	if string(m["detected"]) != "true" {
		return ""
	}
	return text(m["source"])
}

var (
	brandShape = regexp.MustCompile(`^[A-Za-z][A-Za-z ]{0,19}$`)
	last4Shape = regexp.MustCompile(`^[0-9]{4}$`)
)

// chargeBody checks the request strictly: an unknown field, such as a card number, refuses it.
func chargeBody(raw json.RawMessage) (method string, token, card json.RawMessage, ok bool) {
	var o map[string]json.RawMessage
	if json.Unmarshal(raw, &o) != nil || o == nil {
		return "", nil, nil, false
	}
	known := 0
	method = text(o["method"])
	if method != string(gateway.NMI) && method != string(gateway.Sezzle) {
		return "", nil, nil, false
	}
	known++
	if t, sent := o["token"]; sent {
		v := text(t)
		if n := jsnum.Len(v); n < 1 || n > 4096 {
			return "", nil, nil, false
		}
		token = t
		known++
	}
	if c, sent := o["card"]; sent {
		m := fields(c)
		if len(m) != 2 || !brandShape.MatchString(text(m["brand"])) || !last4Shape.MatchString(text(m["last4"])) {
			return "", nil, nil, false
		}
		card = c
		known++
	}
	return method, token, card, known == len(o)
}

// writeError answers a refused gateway payment.
func (e *Error) write(w http.ResponseWriter, r *http.Request) error {
	code := e.Code
	if code == "" {
		code = httpx.SlugifyCode(e.Message)
	}
	if e.State != nil {
		return failWith(w, r, e.Status, code, e.Message, state(*e.State))
	}
	return failWith(w, r, e.Status, code, e.Message)
}

// StartGatewayPayment is POST /v1/shop/orders/{code}/gateway-payment.
func (s *Service) StartGatewayPayment(w http.ResponseWriter, r *http.Request) error {
	key, _ := auth.Header(r, "Idempotency-Key")
	if key == "" || jsnum.Len(key) > 200 {
		return httpx.WriteJSON(w, http.StatusBadRequest, struct {
			Error struct {
				Code      string `json:"code"`
				Message   string `json:"message"`
				Param     string `json:"param"`
				RequestID string `json:"requestId,omitempty"`
			} `json:"error"`
		}{struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			Param     string `json:"param"`
			RequestID string `json:"requestId,omitempty"`
		}{"IDEMPOTENCY_KEY_REQUIRED", "Idempotency-Key required (maximum 200 characters)", "idempotency-key", httpx.RequestID(r.Context())}})
	}
	raw, err := input.Raw(r)
	if err != nil {
		return err
	}
	method, token, card, ok := chargeBody(raw)
	if !ok {
		return httpx.NewError(http.StatusBadRequest, "INVALID_PAYMENT_REQUEST", "Invalid payment request")
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	if err := s.throttle(r, "gateway:", "Too many payment attempts"); err != nil {
		return err
	}
	v, err := s.StartCharge(r.Context(), st, Charge{Method: gateway.Method(method), Code: r.PathValue("code"), IdempotencyKey: key, Token: token, Card: card, By: ownerOf(r)})
	if err != nil {
		return answerGateway(w, r, err)
	}
	return httpx.WriteJSON(w, http.StatusOK, v)
}

func (s *Service) throttle(r *http.Request, bucket, message string) error {
	ip := ratelimit.IPKey(s.ClientIP(r))
	retry, err := s.Limiter.AttemptRetryAfter(r.Context(), ip, bucket+ip)
	if err != nil {
		return err
	}
	if retry > 0 {
		return httpx.TooMany(retry, message)
	}
	return nil
}

func answerGateway(w http.ResponseWriter, r *http.Request, err error) error {
	var known *Error
	if errors.As(err, &known) {
		return known.write(w, r)
	}
	return unreconciled(err)
}
