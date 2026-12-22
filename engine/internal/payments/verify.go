package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/nmi"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/sezzle"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds/input"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Verified is the outcome of asking a provider about an attempt: Payment for a charge, Refund for a refund.
type Verified struct {
	AttemptID, Status string
	Payment           *View
	Refund            *refunds.View
}

func (v *Verified) MarshalJSON() ([]byte, error) {
	if v.Refund == nil {
		return v.Payment.MarshalJSON()
	}
	return jsonx.Marshal(struct {
		AttemptID string `json:"attemptId"`
		Status    string `json:"status"`
		*refunds.View
	}{v.AttemptID, v.Status, v.Refund})
}

func (s *Service) attempt(ctx context.Context, storeID, id string) (a *Attempt, err error) {
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		a, err = refunds.FindAttempt(ctx, tx, "id = $2 LIMIT 1", id)
		return err
	})
	return a, err
}

// Verify asks the provider what happened to an attempt and records it. It only reads at the provider: it can settle or
// fail what is there, never charge or refund.
func (s *Service) Verify(ctx context.Context, storeID, id string) (*Verified, error) {
	ctx = context.WithoutCancel(ctx)
	a, err := s.attempt(ctx, storeID, id)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, refuse(http.StatusNotFound, "Payment not found")
	}
	if a.Operation == "refund" {
		return s.verifyRefund(ctx, storeID, a)
	}
	charge := a.Method == string(gateway.NMI) && a.Operation == operation(gateway.NMI)
	session := a.Method == string(gateway.Sezzle) && a.Operation == operation(gateway.Sezzle)
	paid := func(v *View, err error) (*Verified, error) {
		if err != nil {
			return nil, err
		}
		return &Verified{AttemptID: v.AttemptID, Status: v.Status, Payment: v}, nil
	}
	if a.Status == "settled" && (charge || session) {
		return paid(s.finish(ctx, storeID, id, gateway.PaymentResult{State: gateway.Settled, ProviderRef: a.ProviderRef}))
	}
	if session && deref(a.ProviderRef) == "" {
		return nil, refuse(http.StatusNotFound, "Sezzle payment not found")
	}
	if !charge && !session {
		return nil, conflict("This operation requires separate reconciliation")
	}
	var code string
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, `SELECT code FROM "order" WHERE id = $1 AND store_id = $2 LIMIT 1`, a.OrderID, storeID).Scan(&code)
	})
	if tenancy.NoRows(err) {
		return nil, refuse(http.StatusNotFound, "Order not found")
	}
	if err != nil {
		return nil, err
	}
	var out *View
	err = s.locked(ctx, storeID, code, func(ctx context.Context) error {
		account, err := s.Accounts.Named(ctx, storeID, gateway.Method(a.Method), a.AccountID, gateway.Mode(a.Mode))
		if err != nil {
			return err
		}
		if gateway.AssertEnvironment(account, a.Context) != nil {
			return errEnvironment
		}
		reference := text(fields(a.Context)["orderReference"])
		if reference == "" {
			reference = a.ID // attempts from before the reference was stored
		}
		var result gateway.PaymentResult
		var status string
		if session {
			ref, err := jsonx.Marshal(*a.ProviderRef)
			if err != nil {
				return err
			}
			result, status = s.sezzle.Verify(ctx, gateway.PaymentInput{OrderCode: code, StoreID: storeID, AttemptID: reference, Account: &account, Amount: a.Amount, Currency: a.Currency, Token: ref})
		} else {
			result, status = s.NMI.QueryPayment(ctx, nmi.Query{Account: &account, Amount: a.Amount, Currency: a.Currency, OrderReference: reference, ProviderRef: deref(a.ProviderRef)})
		}
		if status != "" {
			s.observe(ctx, storeID, a.ID, status)
		}
		out, err = s.finish(ctx, storeID, a.ID, result)
		return err
	})
	return paid(out, err)
}

// refundFacts is everything a lookup needs, read again under the refund lock.
type refundFacts struct {
	attempt *Attempt
	refund  *refunds.Refund
	payment *string // the original payment's provider reference
	claimed map[string]bool
}

// verifyRefund finds out what became of a refund whose answer was lost. It binds a provider refund only when that refund
// is provably this one; anything ambiguous stays Pending for a person. The refund is never sent again.
func (s *Service) verifyRefund(ctx context.Context, storeID string, a *Attempt) (out *Verified, err error) {
	err = s.DB.WithAdvisoryLocks(ctx, []string{refunds.LockKey(storeID, a.OrderID)}, func(ctx context.Context) error {
		var f refundFacts
		err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			f = refundFacts{claimed: map[string]bool{}}
			if f.attempt, err = refunds.FindAttempt(ctx, tx, "id = $2 LIMIT 1", a.ID); err != nil {
				return err
			}
			if f.refund, err = refunds.FindRefund(ctx, tx, "attempt_id = $2", a.ID); err != nil || f.refund == nil {
				return err
			}
			if err := tx.QueryRow(ctx, "SELECT provider_ref FROM payment WHERE id = $1 AND store_id = $2 LIMIT 1", f.refund.PaymentID, storeID).Scan(&f.payment); err != nil && !tenancy.NoRows(err) {
				return err
			}
			// A provider refund another row already claims can never be this one.
			rows, err := tx.Query(ctx, "SELECT provider_ref FROM refund WHERE store_id = $1 AND payment_id = $2 AND id <> $3 AND provider_ref IS NOT NULL", storeID, f.refund.PaymentID, f.refund.ID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var ref string
				if err := rows.Scan(&ref); err != nil {
					return err
				}
				f.claimed[ref] = true
			}
			return rows.Err()
		})
		if err != nil {
			return err
		}
		if f.attempt == nil || f.refund == nil {
			return conflict("Refund reservation is incomplete")
		}
		result := gateway.RefundResult{State: gateway.Settled, ProviderRef: f.refund.ProviderRef}
		if f.refund.State != gateway.Settled {
			result, err = s.findRefund(ctx, storeID, f)
			var known *Error
			if errors.As(err, &known) {
				return err
			}
			if err != nil {
				s.Log.Warn("refund lookup failed", "attemptId", a.ID, "err", err)
				result = gateway.RefundResult{State: gateway.Pending, ProviderRef: f.bound()}
			}
		}
		var view *refunds.View
		slug := ""
		err = s.Locker.WithLockedSet(ctx, storeID, orderSubject(a.OrderID), func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) (err error) {
			if view, err = s.Refunds.Finalize(ctx, tx, a.ID, result); err != nil {
				return err
			}
			return tx.QueryRow(ctx, "SELECT slug FROM store WHERE id = $1", storeID).Scan(&slug)
		}, locks.MustCommit())
		if err != nil {
			return err
		}
		if view.RefundState == gateway.Settled && s.StockChanged != nil {
			s.StockChanged(slug)
		}
		status := "unknown"
		switch {
		case result.State == gateway.Settled:
			status = "settled"
		case result.State == gateway.Failed:
			status = "failed"
		case deref(result.ProviderRef) != "":
			status = "pending"
		}
		out = &Verified{AttemptID: a.ID, Status: status, Refund: view}
		return nil
	})
	return out, err
}

func (f refundFacts) bound() *string {
	if f.refund.ProviderRef != nil {
		return f.refund.ProviderRef
	}
	return f.attempt.ProviderRef
}

func (s *Service) findRefund(ctx context.Context, storeID string, f refundFacts) (gateway.RefundResult, error) {
	a, bound := f.attempt, f.bound()
	waiting := gateway.RefundResult{State: gateway.Pending, ProviderRef: bound}
	switch gateway.Method(a.Method) {
	case gateway.Stripe:
		if deref(f.payment) == "" {
			return waiting, nil
		}
		mode := gateway.Test
		if a.Mode == string(gateway.Live) {
			mode = gateway.Live
		}
		all, err := s.stripeRefunds(ctx, storeID, mode, *f.payment)
		if err != nil {
			return waiting, err
		}
		return matchStripeRefund(all, a, deref(bound), f.claimed)
	case gateway.NMI:
		account, err := s.Accounts.Named(ctx, storeID, gateway.NMI, a.AccountID, gateway.Mode(a.Mode))
		if err != nil {
			return waiting, err
		}
		if err := gateway.AssertEnvironment(account, a.Context); err != nil {
			return waiting, err
		}
		// The refund was sent with the attempt's id as its order reference.
		r, _ := s.NMI.QueryPayment(ctx, nmi.Query{Account: &account, Amount: a.Amount, Currency: a.Currency, Refund: true, OrderReference: a.ID, ProviderRef: deref(bound)})
		if r.State == gateway.Settled && deref(r.ProviderRef) != "" {
			return gateway.RefundResult{State: gateway.Settled, ProviderRef: r.ProviderRef}, nil
		}
		return waiting, nil
	case gateway.Sezzle:
		if deref(f.payment) == "" {
			return waiting, nil
		}
		account, err := s.Accounts.Named(ctx, storeID, gateway.Sezzle, a.AccountID, gateway.Mode(a.Mode))
		if err != nil {
			return waiting, err
		}
		o, err := s.sezzle.GetOrder(ctx, account, *f.payment)
		if err != nil {
			return waiting, err
		}
		found, err := o.FindRefund(sezzle.Money{Cents: a.Amount, Currency: a.Currency}, deref(bound), f.claimed)
		if err != nil {
			return waiting, conflict(err.Error())
		}
		return found, nil
	}
	// A tender without a provider: the process died between the reservation and the record.
	return gateway.RefundResult{State: gateway.Settled, ProviderRef: bound}, nil
}

func matchStripeRefund(all []stripe.Refund, a *Attempt, bound string, claimed map[string]bool) (gateway.RefundResult, error) {
	outcome := func(r stripe.Refund) gateway.RefundResult {
		return gateway.RefundResult{State: stripe.RefundState(r.Status), ProviderRef: &r.ID}
	}
	exact := func(r stripe.Refund) bool { return r.Amount != nil && *r.Amount == a.Amount }
	var stamped, free []stripe.Refund
	for _, r := range all {
		if bound != "" && r.ID == bound {
			if !exact(r) {
				return gateway.RefundResult{}, conflict("Bound provider refund amount does not match the reservation")
			}
			return outcome(r), nil
		}
		switch stamp := r.Metadata[stripe.RefundAttemptKey]; {
		case stamp == a.ID:
			stamped = append(stamped, r)
		case stamp == "" && !claimed[r.ID] && exact(r):
			free = append(free, r)
		}
	}
	switch {
	case bound != "":
		return gateway.RefundResult{State: gateway.Pending, ProviderRef: &bound}, nil
	case len(stamped) > 1:
		return gateway.RefundResult{}, conflict("Multiple provider refunds claim this attempt")
	case len(stamped) == 1 && claimed[stamped[0].ID]:
		return gateway.RefundResult{}, conflict("Provider refund already bound to another refund row")
	case len(stamped) == 1 && !exact(stamped[0]):
		return gateway.RefundResult{}, conflict("Provider refund amount does not match the reservation")
	case len(stamped) == 1:
		return outcome(stamped[0]), nil
	case len(free) > 1: // refunds from before the stamp existed
		return gateway.RefundResult{}, conflict("Ambiguous provider refunds — bind the provider reference explicitly")
	case len(free) == 1:
		return outcome(free[0]), nil
	}
	return gateway.RefundResult{State: gateway.Pending}, nil
}

// maxRefundPages bounds a lookup. A payment with more refunds than this is an error, never "not found".
const maxRefundPages = 50

// stripeRefunds reads every refund of an intent. The source reads one page, so the refund it looks for can be missed when
// there are more than a hundred. The pages after the first are read here because the Stripe client has no cursor.
func (s *Service) stripeRefunds(ctx context.Context, storeID string, mode gateway.Mode, intentID string) ([]stripe.Refund, error) {
	all, more, err := s.Stripe.ListRefunds(ctx, storeID, mode, intentID)
	for page := 1; err == nil && more; page++ {
		if page == maxRefundPages || len(all) == 0 {
			return nil, errors.New("too many Stripe refunds to search")
		}
		var next []stripe.Refund
		next, more, err = s.refundPage(ctx, storeID, mode, intentID, all[len(all)-1].ID)
		all = append(all, next...)
	}
	return all, err
}

func (s *Service) refundPage(ctx context.Context, storeID string, mode gateway.Mode, intentID, after string) ([]stripe.Refund, bool, error) {
	creds, err := s.Stripe.Resolve(ctx, storeID, mode)
	if err != nil {
		return nil, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, stripe.RequestTimeout)
	defer cancel()
	escape := func(v string) string { return gateway.Escape(v, "-_.~") }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.origin+"/v1/refunds?payment_intent="+escape(intentID)+"&limit=100&starting_after="+escape(after), nil)
	if err != nil {
		return nil, false, err
	}
	for k, v := range map[string]string{"Accept": "application/json", "Authorization": "Bearer " + creds.SecretKey.Reveal(), "Content-Type": "application/x-www-form-urlencoded",
		"Stripe-Version": stripe.APIVersion, "User-Agent": "SellRight-Engine"} {
		req.Header.Set(k, v)
	}
	res, err := s.http.Do(gateway.NoReplay(req))
	if err != nil {
		return nil, false, errors.New("Stripe refund list is unavailable") // the transport's error names the URL
	}
	defer res.Body.Close()
	raw, err := gateway.ReadCapped(res.Body, 8<<20)
	if err != nil {
		return nil, false, errors.New("Stripe refund list is unreadable")
	}
	var list struct {
		Data []struct {
			ID       string            `json:"id"`
			Amount   *int64            `json:"amount"`
			Status   string            `json:"status"`
			Metadata map[string]string `json:"metadata"`
		} `json:"data"`
		HasMore bool `json:"has_more"`
	}
	if res.StatusCode != http.StatusOK || json.Unmarshal(raw, &list) != nil || list.Data == nil {
		return nil, false, errors.New("Stripe refund list is unreadable")
	}
	out := make([]stripe.Refund, len(list.Data))
	for i, d := range list.Data {
		out[i] = stripe.Refund{ID: d.ID, Amount: d.Amount, Status: d.Status, Metadata: d.Metadata, PaymentIntentID: intentID}
	}
	if list.HasMore && len(out) == 0 {
		return nil, false, errors.New("Stripe refund list is unreadable")
	}
	return out, list.HasMore, nil
}

// VerifyGatewayPayment is POST /v1/shop/orders/{code}/gateway-payment/{attempt}/verify.
func (s *Service) VerifyGatewayPayment(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	if err := s.throttle(r, "gateway-verify:", "Too many verification attempts"); err != nil {
		return err
	}
	id := r.PathValue("attempt")
	missing := httpx.NewError(http.StatusNotFound, "PAYMENT_NOT_FOUND", "Payment not found")
	if !input.UUID.MatchString(id) {
		return missing
	}
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		o, err := s.ownedOrder(ctx, tx, r.PathValue("code"), ownerOf(r))
		if err != nil {
			return err
		}
		if o == nil {
			return refuse(http.StatusNotFound, "Order not found")
		}
		a, err := refunds.FindAttempt(ctx, tx, "id = $2 AND order_id = $3 LIMIT 1", id, o.id)
		if err == nil && a == nil {
			err = refuse(http.StatusNotFound, "Payment not found")
		}
		return err
	})
	if err == nil {
		var v *Verified
		if v, err = s.Verify(r.Context(), st.ID, id); err == nil {
			return httpx.WriteJSON(w, http.StatusOK, v)
		}
	}
	return answerGateway(w, r, err)
}
