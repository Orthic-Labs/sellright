package checkout

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// replay names an order that already answers the request.
type replay struct {
	orderID string
	origin  policy.ReplayOrigin
}

type storedOrder struct {
	id, code, state, currency string
	grandTotal, discountTotal int64
	receiptToken, customerID  *string
	metadata                  json.RawMessage
}

// findOrder reads the live or keyed order that where selects, nil when there is none.
func findOrder(ctx context.Context, tx *tenancy.Tx, where string, args ...any) (*storedOrder, error) {
	var o storedOrder
	err := tx.QueryRow(ctx, `SELECT id::text, code, state::text, currency, grand_total, discount_total, receipt_token, customer_id::text, metadata FROM "order" WHERE `+where+" LIMIT 1", args...).
		Scan(&o.id, &o.code, &o.state, &o.currency, &o.grandTotal, &o.discountTotal, &o.receiptToken, &o.customerID, &o.metadata)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &o, nil
}

// again describes a stored order as its first answer did. What a gift card paid is read from its settled payments.
func again(ctx context.Context, tx *tenancy.Tx, o *storedOrder) (*placed, error) {
	out := &placed{Code: o.code, State: o.state, GrandTotal: o.grandTotal, DiscountTotal: o.discountTotal}
	if err := tx.QueryRow(ctx, "SELECT coalesce(sum(amount), 0)::int AS applied FROM payment WHERE order_id = $1 AND method = 'gift_card' AND state = 'Settled'", o.id).
		Scan(&out.GiftCardApplied); err != nil {
		return nil, err
	}
	if l := loyalty.OrderSnapshot(o.metadata); l != nil {
		out.PointsRedeemed, out.PointsDiscount = l.RedeemPoints, l.PointsDiscount
	}
	out.CouponApplied = o.discountTotal-out.PointsDiscount > 0
	if o.receiptToken != nil {
		out.ReceiptToken = *o.receiptToken
	}
	return out, nil
}

func (s *Service) policyCustomer(ctx context.Context, tx *tenancy.Tx, token string) (*policy.Customer, error) {
	if token == "" {
		return nil, nil
	}
	c, err := s.Auth.ResolveCustomer(ctx, tx, token, auth.RenewInWindow)
	return asPolicyCustomer(c), err
}

func asPolicyCustomer(c *auth.Customer) *policy.Customer {
	if c == nil {
		return nil
	}
	return &policy.Customer{ID: c.ID, Email: c.Email, EmailVerified: c.EmailVerified}
}

var errPayload = conflict("IDEMPOTENCY_PAYLOAD_MISMATCH", "idempotency-key was already used with a different payload", extra{"reason", "payload_mismatch"})

// replayLocked answers with a stored order when the policies allow it. It runs under that order's own locks, in a new
// transaction: the attempt that found the order holds only the locks of the order it wanted to create. A nil order and
// nil refusal mean the order is gone.
func (s *Service) replayLocked(ctx context.Context, c *call, from replay) (order *placed, refused *refusal, err error) {
	err = s.Locker.WithLockedSet(ctx, c.st.ID, []locks.Subject{locks.CheckoutSubject{}, locks.OrderSubject{OrderID: from.orderID}},
		func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) error {
			order, refused = nil, nil
			var o *storedOrder
			var err error
			if from.origin == policy.ConvertedCart {
				o, err = findOrder(ctx, tx, "id = $1 AND deleted_at IS NULL", from.orderID)
			} else {
				o, err = findOrder(ctx, tx, "id = $1 AND idempotency_key = $2", from.orderID, c.key)
			}
			if err != nil || o == nil {
				return err
			}
			state, err := orderstate.Parse(o.state)
			if err != nil {
				return err
			}
			customer, err := s.policyCustomer(ctx, tx, c.token)
			if err != nil {
				return err
			}
			existing := policy.Order{ID: o.id, StoreID: c.st.ID, Code: o.code, State: state, Currency: c.st.Currency, GrandTotal: o.grandTotal, CustomerID: o.customerID, Metadata: o.metadata}
			// The policy decides first, so that a caller it refuses does not learn whether the body matched.
			no, err := s.Policies.CheckoutReplay(ctx, tx, policy.ReplayInput{Existing: existing, Customer: customer, Origin: from.origin, Held: held}, c.ext)
			if err != nil {
				return err
			}
			if no != nil {
				refused = policyRefusal(*no)
				return nil
			}
			if from.origin != policy.ConvertedCart && !matches(o.metadata, c.fingerprint) {
				if customer, err = s.policyCustomer(ctx, tx, c.token); err != nil {
					return err
				}
				legacy, err := s.Policies.LegacyFingerprints(ctx, tx, policy.FingerprintInput{Existing: existing, Customer: customer, Origin: from.origin, Request: c.normalized, Held: held}, c.ext)
				if err != nil {
					return err
				}
				if !matches(o.metadata, c.fingerprint, legacy...) {
					refused = errPayload
					return nil
				}
			}
			order, err = again(ctx, tx, o)
			return err
		})
	return order, refused, err
}

func policyRefusal(r policy.Refusal) *refusal {
	keys := make([]string, 0, len(r.Extra))
	for k := range r.Extra {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := &refusal{answer: httpx.NewError(r.Status, r.Code, r.Message)}
	for _, k := range keys {
		out.extras = append(out.extras, extra{k, r.Extra[k]})
	}
	return out
}

// Recover is GET /v1/shop/cart/{token}/checkout: the order a cart became, for a shopper who lost the answer. The cart's
// token is the permission. It never creates an order.
func (s *Service) Recover(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Cache-Control", httpx.NoStore)
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	var out *placed
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		var status string
		var orderID *string
		err := tx.QueryRow(ctx, "SELECT status::text, converted_order_id::text FROM cart WHERE token = $1 AND store_id = $2 LIMIT 1", pathToken(r), st.ID).Scan(&status, &orderID)
		if tenancy.NoRows(err) || err == nil && (status != "converted" || orderID == nil) {
			return nil
		}
		if err != nil {
			return err
		}
		o, err := findOrder(ctx, tx, "id = $1 AND store_id = $2 AND deleted_at IS NULL", *orderID, st.ID)
		if err != nil || o == nil {
			return err
		}
		if out, err = again(ctx, tx, o); err == nil {
			out.Currency = o.currency
		}
		return err
	})
	if err != nil {
		return err
	}
	if out == nil {
		return httpx.NewError(http.StatusNotFound, "ORDER_NOT_FOUND", "order not found")
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		Code            string `json:"code"`
		State           string `json:"state"`
		GrandTotal      int64  `json:"grandTotal"`
		DiscountTotal   int64  `json:"discountTotal"`
		CouponApplied   bool   `json:"couponApplied"`
		GiftCardApplied int64  `json:"giftCardApplied"`
		Replay          bool   `json:"replay"`
		ReceiptToken    string `json:"receiptToken"`
		PointsRedeemed  int64  `json:"pointsRedeemed"`
		PointsDiscount  int64  `json:"pointsDiscount"`
		Currency        string `json:"currency"`
	}{out.Code, out.State, out.GrandTotal, out.DiscountTotal, out.CouponApplied, out.GiftCardApplied, true, out.ReceiptToken, out.PointsRedeemed, out.PointsDiscount, out.Currency})
}
