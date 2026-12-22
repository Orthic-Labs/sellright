// Package checkout turns a cart into an order and lets a lost answer be asked for again.
//
// The whole order is one transaction: the lines are priced again on the server, stock is allocated, the order and its
// proof of price are written, points, credit and gift cards are held or spent, and the cart is retired. Whatever refuses
// after the first write undoes all of it. Payment by a gateway is a later request.
package checkout

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cart"
	"github.com/Orthic-Labs/sellright/engine/internal/checkoutrules"
	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type Store = stores.Store

// Deps is everything checkout needs. Only StockChanged may be nil.
type Deps struct {
	DB         *tenancy.DB
	StoreFor   func(*http.Request) (*Store, error)
	Auth       *auth.Service
	Limiter    *ratelimit.Limiter
	ClientIP   func(*http.Request) string
	Cart       *cart.Service
	Locker     *locks.Locker
	Policies   *policy.Host
	Credit     *credit.Service
	Loyalty    *loyalty.Service
	Settlement *settlement.Service
	// StockChanged regenerates the published availability of a store. It runs after the order that took the stock has
	// committed, and never for one that did not.
	StockChanged func(storeSlug string)
}

// Service serves POST /v1/shop/checkout and GET /v1/shop/cart/{token}/checkout. It keeps no state between requests.
type Service struct{ Deps }

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.StoreFor == nil || d.Auth == nil || d.Limiter == nil || d.ClientIP == nil || d.Cart == nil || d.Locker == nil || d.Policies == nil ||
		d.Credit == nil || d.Loyalty == nil || d.Settlement == nil {
		return nil, errors.New("checkout: a dependency is missing")
	}
	return &Service{d}, nil
}

func nowMS() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// refusal is an answer other than an order. Returned as an error it rolls the transaction back.
type refusal struct {
	answer *httpx.Error
	extras []extra
}

func (r *refusal) Error() string { return r.answer.Message }

func conflict(code, message string, extras ...extra) *refusal {
	return &refusal{httpx.NewError(http.StatusConflict, code, message), extras}
}

// placed is an order as checkout answers it, new or replayed.
type placed struct {
	Code            string `json:"code"`
	State           string `json:"state"`
	GrandTotal      int64  `json:"grandTotal"`
	DiscountTotal   int64  `json:"discountTotal"`
	Currency        string `json:"currency"`
	CouponApplied   bool   `json:"couponApplied"`
	GiftCardApplied int64  `json:"giftCardApplied"`
	ReceiptToken    string `json:"receiptToken"`
	PointsRedeemed  int64  `json:"pointsRedeemed"`
	PointsDiscount  int64  `json:"pointsDiscount"`
}

// outcome is what an attempt committed: an order, an answer that needed no rollback, or an order to replay under its own
// locks.
type outcome struct {
	order        *placed
	refused      *refusal
	replay       *replay
	stockChanged bool
}

// call is one checkout request with what was derived from it before the transaction.
type call struct {
	*request
	st            *Store
	key           string // Idempotency-Key, or ""
	token         string // customer session token, or ""
	ip, userAgent string
	ext           policy.Extensions
	normalized    []byte
	fingerprint   string
}

func (c *call) intent() policy.RequestIntent {
	i := policy.RequestIntent{RedeemPoints: c.redeemPoints}
	if c.couponCode != nil {
		i.CouponCode = *c.couponCode
	}
	if c.giftCardCode != nil {
		i.GiftCardCode = *c.giftCardCode
	}
	return i
}

func (s *Service) sessionCustomerID(ctx context.Context, storeID, token string) (id string, err error) {
	if token == "" {
		return "", nil
	}
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		c, err := s.Auth.ResolveCustomer(ctx, tx, token, auth.RenewInWindow)
		if c != nil {
			id = c.ID
		}
		return err
	})
	return id, err
}

// admit spends one checkout of the caller's budgets: a coarse one per address before any session is looked up, then a
// finer one per customer, so that shoppers behind one address do not use up each other's.
func (s *Service) admit(ctx context.Context, c *call) error {
	limited := func(retry int) error {
		return httpx.NewError(http.StatusTooManyRequests, "RATE_LIMITED", "too many checkouts — try again in "+strconv.Itoa(retry)+"s")
	}
	if retry, err := s.Limiter.CheckoutIPRetryAfter(ctx, c.ip, c.st.ID); err != nil {
		return err
	} else if retry > 0 {
		return limited(retry)
	}
	// This transaction ends before the limiter takes a connection of its own.
	who, err := s.sessionCustomerID(ctx, c.st.ID, c.token)
	if err != nil {
		return err
	}
	if who == "" {
		who = "guest"
	}
	if retry, err := s.Limiter.LoginRetryAfter(ctx, c.ip, "checkout:"+c.st.ID+":"+who); err != nil {
		return err
	} else if retry > 0 {
		return limited(retry)
	}
	return nil
}

func checkAddresses(c *call) *refusal {
	bad := checkoutrules.CheckAddresses(c.shipTo.rules(), c.billTo.rules())
	const phone = "shippingAddress.phone"
	reported := false
	for _, e := range bad {
		reported = reported || e.Field == phone
	}
	// A location without a street is a quote, not an order.
	if c.shipTo != nil && c.shipTo.Line1 != nil && c.shipTo.Phone == nil && !reported && checkoutrules.PhoneRequired(c.st.Config, c.country()) {
		bad = append(bad, checkoutrules.FieldError{Field: phone, Message: checkoutrules.PhoneRequiredMessage})
	}
	if len(bad) == 0 {
		return nil
	}
	e := httpx.NewError(http.StatusBadRequest, "INVALID_ADDRESS", "")
	e.Param, e.Message = bad.First()
	return &refusal{e, []extra{{"fields", bad}}}
}

// errNoBody is a request without any body. The other engine skips its checks for one and fails on the missing items,
// which it answers with a 500.
var errNoBody = errors.New("checkout: the request has no body")

// Checkout is POST /v1/shop/checkout.
func (s *Service) Checkout(w http.ResponseWriter, r *http.Request) error {
	key, err := readKey(r)
	if err != nil {
		return err
	}
	q, err := readRequest(r)
	if err != nil {
		return err
	}
	noBody := q == nil
	if noBody {
		q = &request{}
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	c := &call{request: q, st: st, key: key, token: auth.CustomerToken(r), ip: s.ClientIP(r)}
	c.userAgent, _ = auth.Header(r, "User-Agent")
	if err := s.admit(r.Context(), c); err != nil {
		return err
	}
	var invalid *policy.ExtensionError
	if c.ext, err = s.Policies.ParseExtensions(q.extensions); errors.As(err, &invalid) {
		e := httpx.NewError(http.StatusBadRequest, errRequest.Code, errRequest.Message)
		e.Param = "extensions"
		return e
	} else if err != nil {
		return err
	}
	if bad := checkAddresses(c); bad != nil {
		return refuse(w, r, bad)
	}
	if noBody {
		return errNoBody
	}
	if c.normalized, c.fingerprint, err = fingerprint(q, c.ext); err != nil {
		return err
	}
	out, err := s.run(r.Context(), c)
	var large *cart.TooLargeError
	switch {
	case errors.As(err, &large):
		return cart.WriteTooLarge(w, r, large)
	case err != nil:
		return err
	case out.refused != nil:
		return refuse(w, r, out.refused)
	}
	out.order.Currency = st.Currency
	return httpx.WriteJSON(w, http.StatusOK, out.order)
}
