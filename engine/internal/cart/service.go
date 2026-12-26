package cart

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Deps is everything the cart needs. All fields are required except StockChanged.
type Deps struct {
	DB           *tenancy.DB
	StoreFor     func(*http.Request) (*Store, error)
	Auth         *auth.Service
	Limiter      *ratelimit.Limiter
	ClientIP     func(*http.Request) string
	Lifecycle    Lifecycle // the deployment's defaults
	Locker       *locks.Locker
	Loyalty      *loyalty.Service
	Reservations *reservation.Service
	Stripe       Stripe
	// StockChanged regenerates the published availability of a store after stock was given back.
	StockChanged func(storeSlug string)
}

// Service prices and changes carts. It keeps no state between requests and caches nothing.
type Service struct {
	Deps
	auth *auth.Service
	now  func() time.Time
}

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.StoreFor == nil || d.Auth == nil || d.Limiter == nil || d.ClientIP == nil || d.Locker == nil || d.Loyalty == nil || d.Reservations == nil ||
		d.Stripe == nil || !(d.Lifecycle.TTLDays > 0) {
		return nil, errors.New("cart: a dependency is missing")
	}
	return &Service{Deps: d, auth: d.Auth, now: time.Now}, nil
}

func (s *Service) nowMS() time.Time { return s.now().UTC().Truncate(time.Millisecond) }

func (s *Service) expiry(st *Store, now time.Time) (time.Time, error) {
	return Expiry(now, s.Lifecycle.ForStore(st.Config).TTLDays)
}

// Requests a minute. A cart has its own budget, so that the shoppers of one address (an office, a carrier's shared address)
// do not spend each other's. The address has a ceiling over all its carts, known or made up, and a budget for requests
// without a cart: a new one, an estimate.
const (
	perCart    = 60
	perAddress = 300
	longToken  = 64 // no cart's token is longer
)

// admit resolves the store and spends one request of the caller's budgets for it, before the input is read.
func (s *Service) admit(r *http.Request) (*Store, error) {
	st, err := s.StoreFor(r)
	if err != nil {
		return nil, err
	}
	ip := s.ClientIP(r)
	own := []string{st.ID, "address", ip}
	if token := pathToken(r); token != "" && len(token) <= longToken {
		own = []string{st.ID, "cart", token}
	}
	for _, budget := range []struct {
		bucket string
		key    []string
		limit  int
	}{{"apps-cart-address", []string{st.ID, ip}, perAddress}, {"apps-cart-public", own, perCart}} {
		key, err := jsonx.Marshal(budget.key)
		if err != nil {
			return nil, err
		}
		retry, err := s.Limiter.Backend().Consume(r.Context(), budget.bucket, string(key), time.Minute, budget.limit)
		if err != nil {
			return nil, err
		}
		if retry > 0 {
			return nil, httpx.NewError(http.StatusTooManyRequests, "RATE_LIMITED", "too many attempts — try again in "+jsonInt(retry)+"s")
		}
	}
	return st, nil
}

func jsonInt(n int) string { b, _ := json.Marshal(n); return string(b) }

type errorBody struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"requestId,omitempty"`
}

// answer writes the errors only the cart routes know. The rest is the server's to map.
func answer(w http.ResponseWriter, r *http.Request, err error) error {
	var invalid *invalidError
	var pricing *money.StackError
	var large *TooLargeError
	switch {
	case errors.As(err, &invalid):
		return invalid.write(w)
	case errors.As(err, &pricing):
		return StackError(pricing)
	case errors.As(err, &large):
		return WriteTooLarge(w, r, large)
	}
	return err
}

// WriteTooLarge writes the 409 for a cart that cannot be priced. The checkout routes answer the same.
func WriteTooLarge(w http.ResponseWriter, r *http.Request, e *TooLargeError) error {
	return httpx.WriteJSON(w, http.StatusConflict, struct {
		Status   string       `json:"status"`
		Revision int64        `json:"revision"`
		Code     ConflictCode `json:"code,omitempty"`
		Error    errorBody    `json:"error"`
	}{e.Status, e.Revision, e.Reason, errorBody{"CART_TOO_LARGE", e.Error(), httpx.RequestID(r.Context())}})
}

// StackError is the 409 for a pricing outcome. The checkout routes answer the same.
func StackError(e *money.StackError) *httpx.Error {
	if e.Code == "CREDIT_AMOUNT_CHANGED" {
		return httpx.NewError(http.StatusConflict, e.Code, e.Message)
	}
	return httpx.NewError(http.StatusConflict, "CREDIT_ALLOCATION_INVALID", e.Message)
}

var errNotFound = httpx.NewError(http.StatusNotFound, "CART_NOT_FOUND", "cart not found")

// Conflict is the 409 body of a refused change: why, and the cart as it is now, so that the client can start over from
// it.
type Conflict struct {
	Error    errorBody    `json:"error"`
	Code     ConflictCode `json:"code"`
	Revision int64        `json:"revision"`
	Cart     *Response    `json:"cart"`
}

var conflictText = map[ConflictCode][2]string{
	Converted:        {"CONVERTED", "cart already converted to an order"},
	Merged:           {"MERGED", "cart was merged into another cart"},
	Stale:            {"STALE", "cart changed — refresh and retry"},
	RevisionRequired: {"REVISION_REQUIRED", "expectedRevision is required for this mutation — read the cart and echo its revision"},
}

func (s *Service) conflict(ctx context.Context, tx *tenancy.Tx, st *Store, row *Row, code ConflictCode, o ResponseOptions) (*Conflict, error) {
	text, ok := conflictText[code]
	if !ok {
		return nil, errors.New("cart: unknown conflict " + string(code))
	}
	o.CouponCodes, o.Conflict = nil, code
	current, err := s.CartResponse(ctx, tx, st, row, o)
	if err != nil {
		return nil, err
	}
	return &Conflict{Error: errorBody{text[0], text[1], httpx.RequestID(ctx)}, Code: code, Revision: row.Revision, Cart: current}, nil
}

// changed is the outcome of a change: the cart, or the conflict that stopped it.
type changed struct {
	cart     *Response
	conflict *Conflict
}

func (c changed) write(w http.ResponseWriter) error {
	if c.conflict != nil {
		return httpx.WriteJSON(w, http.StatusConflict, c.conflict)
	}
	return httpx.WriteJSON(w, http.StatusOK, c.cart)
}
