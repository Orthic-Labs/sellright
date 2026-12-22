package orders

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Deps is everything the reads need. All of it is required except Claim.
type Deps struct {
	DB       *tenancy.DB
	StoreFor func(*http.Request) (*stores.Store, error)
	Auth     *auth.Service
	// Reconcile asks Stripe about an unpaid order's payment intents and records what it learns, for the case that the
	// webhook is late. It is called with no transaction open, and its failure never fails the read.
	Reconcile func(ctx context.Context, storeID, orderID string) error
	// Claim reports whether the order may be asked about now. Payment refreshes share the window, so both take it from one
	// place; nil keeps a window for these reads alone.
	Claim func(storeID, orderID string) bool
	Log   *slog.Logger
}

// Service serves the shopper's order reads.
type Service struct{ Deps }

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.StoreFor == nil || d.Auth == nil || d.Reconcile == nil || d.Log == nil {
		return nil, errors.New("orders: a dependency is missing")
	}
	if d.Claim == nil {
		d.Claim = (&slots{last: map[string]time.Time{}, now: time.Now}).claim
	}
	return &Service{d}, nil
}

// slots limits the calls to Stripe to one per order and window. It remembers when it asked, never what the answer was:
// every permitted call reads live state.
type slots struct {
	mu   sync.Mutex
	last map[string]time.Time
	now  func() time.Time
}

const reconcileWindow = 5 * time.Second

func (s *slots) claim(storeID, orderID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	key, now := storeID+":"+orderID, s.now()
	if last, seen := s.last[key]; seen && now.Sub(last) < reconcileWindow {
		return false
	}
	if len(s.last) > 10_000 {
		for k, t := range s.last {
			if now.Sub(t) >= reconcileWindow {
				delete(s.last, k)
			}
		}
	}
	s.last[key] = now
	return true
}

func (s *Service) reconcile(ctx context.Context, storeID, orderID, code string) {
	if err := s.Reconcile(ctx, storeID, orderID); err != nil {
		s.Log.Warn("stripe reconcile on order read failed", "err", err, "code", code)
	}
}

// TokensMatch compares a receipt token without telling how much of it was right. A missing token never matches.
func TokensMatch(sent, stored string) bool {
	return sent != "" && stored != "" && subtle.ConstantTimeCompare([]byte(sent), []byte(stored)) == 1
}

type row struct {
	ID, Code, Currency                                           string
	State                                                        orderstate.State
	Status                                                       Status
	CustomerID, PromotionID, ReceiptToken, ShippingMethodName    *string
	Subtotal, ShippingTotal, TaxTotal, DiscountTotal, GrandTotal int64
	CouponCodes                                                  []string
	ShippingAddress, BillingAddress, Metadata                    json.RawMessage
	PlacedAt                                                     *time.Time
}

func find(ctx context.Context, tx *tenancy.Tx, code string) (*row, error) {
	var o row
	var state string
	err := tx.QueryRow(ctx, `SELECT id::text, code, currency, state::text, status, customer_id::text, promotion_id::text, receipt_token, shipping_method_name, subtotal, shipping_total, tax_total,
		discount_total, grand_total, coupon_codes, shipping_address, billing_address, metadata, placed_at FROM "order" WHERE code = $1 AND store_id = $2 LIMIT 1`, code, tx.StoreID()).
		Scan(&o.ID, &o.Code, &o.Currency, &state, &o.Status, &o.CustomerID, &o.PromotionID, &o.ReceiptToken, &o.ShippingMethodName, &o.Subtotal, &o.ShippingTotal, &o.TaxTotal,
			&o.DiscountTotal, &o.GrandTotal, &o.CouponCodes, &o.ShippingAddress, &o.BillingAddress, &o.Metadata, &o.PlacedAt)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	o.State, err = orderstate.Parse(state)
	return &o, err
}

func (o *row) unpaid() bool {
	return o.State == orderstate.PendingPayment || o.State == orderstate.Cancelled
}

// reader is who asks. Order codes can be guessed, so an order is shown only to the holder of its receipt token or to
// the customer who owns it. Everybody else gets the answer of an order that does not exist.
type reader struct {
	code, receipt, session string
}

func (s *Service) owns(ctx context.Context, tx *tenancy.Tx, who reader, o *row) (bool, error) {
	if who.session == "" || o.CustomerID == nil {
		return false, nil
	}
	c, err := s.Auth.ResolveCustomer(ctx, tx, who.session, auth.RenewInWindow)
	return err == nil && auth.CustomerOwnsOrder(c, o.CustomerID, o.Metadata), err
}

func (o *row) receiptMatches(who reader) bool {
	return o.ReceiptToken != nil && TokensMatch(who.receipt, *o.ReceiptToken)
}

// visible finds the order if who may see it. The session is looked up only when the receipt does not already allow it.
func (s *Service) visible(ctx context.Context, tx *tenancy.Tx, who reader) (*row, error) {
	o, err := find(ctx, tx, who.code)
	if err != nil || o == nil || o.receiptMatches(who) {
		return o, err
	}
	if ok, err := s.owns(ctx, tx, who, o); err != nil || !ok {
		return nil, err
	}
	return o, nil
}

var errNotFound = httpx.NewError(http.StatusNotFound, "ORDER_NOT_FOUND", "order not found")

// repeatedToken is the other engine's schema answer to more than one rt parameter.
const repeatedToken = `[
  {
    "expected": "string",
    "code": "invalid_type",
    "path": [
      "rt"
    ],
    "message": "Invalid input: expected string, received array"
  }
]`

func unescape(s string) string {
	s = strings.ReplaceAll(s, "+", " ")
	if u, err := url.PathUnescape(s); err == nil {
		return u
	}
	return s
}

// request reads who asks for what. ok is false when it has already answered.
func (s *Service) request(w http.ResponseWriter, r *http.Request) (st *stores.Store, who reader, ok bool, err error) {
	var tokens []string
	for _, part := range strings.Split(r.URL.RawQuery, "&") {
		if k, v, _ := strings.Cut(part, "="); unescape(k) == "rt" {
			tokens = append(tokens, unescape(v))
		}
	}
	if len(tokens) > 1 {
		type issue struct {
			Name    string `json:"name"`
			Message string `json:"message"`
		}
		return nil, who, false, httpx.WriteJSON(w, http.StatusBadRequest, struct {
			Success bool  `json:"success"`
			Error   issue `json:"error"`
		}{false, issue{"ZodError", repeatedToken}})
	}
	if st, err = s.StoreFor(r); err != nil {
		return nil, who, false, err
	}
	who = reader{code: r.PathValue("code"), session: auth.CustomerToken(r)}
	if r.URL.RawPath != "" { // the router matched the escaped path
		if u, err := url.PathUnescape(who.code); err == nil {
			who.code = u
		}
	}
	if len(tokens) == 1 {
		who.receipt = tokens[0]
	}
	return st, who, true, nil
}

type loyaltyFacts struct {
	EarnPoints     int64 `json:"earnPoints"`
	RedeemPoints   int64 `json:"redeemPoints"`
	PointsDiscount int64 `json:"pointsDiscount"`
}

// Order is the confirmation page's order. The fields are declared in the order they are sent.
type Order struct {
	Code  string           `json:"code"`
	State orderstate.State `json:"state"`
	StatusFacts
	Currency           string          `json:"currency"`
	ShippingMethodName *string         `json:"shippingMethodName"`
	Subtotal           int64           `json:"subtotal"`
	ShippingTotal      int64           `json:"shippingTotal"`
	TaxTotal           int64           `json:"taxTotal"`
	DiscountTotal      int64           `json:"discountTotal"`
	GrandTotal         int64           `json:"grandTotal"`
	PlacedAt           *string         `json:"placedAt"`
	ShippingAddress    json.RawMessage `json:"shippingAddress"`
	BillingAddress     json.RawMessage `json:"billingAddress"`
	CustomerEmail      *string         `json:"customerEmail"`
	ContactEmail       *string         `json:"contactEmail"` // where the order's mail goes
	PromotionCode      *string         `json:"promotionCode"`
	CouponCodes        []string        `json:"couponCodes"`
	Payments           []Payment       `json:"payments"`
	Fulfillments       []Fulfillment   `json:"fulfillments"`
	Lines              []Line          `json:"lines"`
	AmountDue          *int64          `json:"amountDue"` // owed after an edit; nil when an import left it unknown
	BalanceChange      *BalanceChange  `json:"balanceChange"`
	TestMode           bool            `json:"testMode"` // every settled gateway payment was a test: no conversion to report
	HasBackorder       bool            `json:"hasBackorder"`
	Loyalty            *loyaltyFacts   `json:"loyalty"`
}

func contactEmail(metadata json.RawMessage) string {
	var m, contact map[string]json.RawMessage
	var email string
	_ = json.Unmarshal(metadata, &m)
	_ = json.Unmarshal(m["contact"], &contact)
	_ = json.Unmarshal(contact["email"], &email)
	return email
}

// Get is GET /v1/shop/orders/{code}.
func (s *Service) Get(w http.ResponseWriter, r *http.Request) error {
	st, who, ok, err := s.request(w, r)
	if err != nil || !ok {
		return err
	}
	unpaid := ""
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		o, err := find(ctx, tx, who.code)
		if err != nil || o == nil || !o.unpaid() {
			return err
		}
		ok := o.receiptMatches(who)
		if !ok {
			ok, err = s.owns(ctx, tx, who, o)
		}
		if ok {
			unpaid = o.ID
		}
		return err
	}); err != nil {
		return err
	}
	if unpaid != "" && s.Claim(st.ID, unpaid) {
		s.reconcile(r.Context(), st.ID, unpaid, who.code)
	}
	var out *Order
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		out, err = s.read(ctx, tx, who)
		return err
	}); err != nil {
		return err
	}
	if out == nil {
		return errNotFound
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) read(ctx context.Context, tx *tenancy.Tx, who reader) (*Order, error) {
	o, err := find(ctx, tx, who.code)
	if err != nil || o == nil {
		return nil, err
	}
	owner, err := s.owns(ctx, tx, who, o)
	if err != nil || !owner && !o.receiptMatches(who) {
		return nil, err
	}
	out := &Order{Code: o.Code, State: o.State, Currency: o.Currency, ShippingMethodName: o.ShippingMethodName, Subtotal: o.Subtotal, ShippingTotal: o.ShippingTotal, TaxTotal: o.TaxTotal,
		DiscountTotal: o.DiscountTotal, GrandTotal: o.GrandTotal, PlacedAt: iso(o.PlacedAt)}
	if out.ShippingAddress, err = stored(o.ShippingAddress); err != nil {
		return nil, err
	}
	if out.BillingAddress, err = stored(o.BillingAddress); err != nil {
		return nil, err
	}
	// An old receipt link shows the address given at checkout. The account's present one is for its owner only.
	if email := contactEmail(o.Metadata); email != "" {
		out.CustomerEmail, out.ContactEmail = &email, &email
	}
	if owner {
		var account string
		err := tx.QueryRow(ctx, "SELECT email FROM customer WHERE id = $1 LIMIT 1", *o.CustomerID).Scan(&account)
		if err != nil && !tenancy.NoRows(err) {
			return nil, err
		}
		if out.CustomerEmail = nil; err == nil {
			out.CustomerEmail = &account
		}
		to := contactEmail(o.Metadata)
		if to == "" {
			to = account
		}
		if to = auth.NormalizeEmail(to); to == "" {
			out.ContactEmail = nil
		} else {
			out.ContactEmail = &to
		}
	}
	lines, err := Lines(ctx, tx, o.ID)
	if err != nil {
		return nil, err
	}
	payments, err := Payments(ctx, tx, o.ID)
	if err != nil {
		return nil, err
	}
	shipments, err := Fulfillments(ctx, tx, o.ID)
	if err != nil {
		return nil, err
	}
	out.Lines, out.Payments, out.Fulfillments = list(lines[o.ID]), list(payments[o.ID]), list(shipments[o.ID])
	out.HasBackorder = HasBackorder(out.Lines)
	if out.PromotionCode, err = PromotionCode(ctx, tx, o.PromotionID); err != nil {
		return nil, err
	}
	if out.CouponCodes, err = CouponCodes(ctx, tx, o.CouponCodes, o.PromotionID); err != nil {
		return nil, err
	}
	facts, err := StatusesOf(ctx, tx, Ref{o.ID, o.State, o.Status})
	if err != nil {
		return nil, err
	}
	out.StatusFacts = facts[o.ID]
	if err := tx.QueryRow(ctx, "SELECT coalesce(bool_and(mode = 'test'), false) FROM payment_attempt WHERE order_id = $1 AND status = 'settled'", o.ID).Scan(&out.TestMode); err != nil {
		return nil, err
	}
	if err := balance(ctx, tx, o, out); err != nil {
		return nil, err
	}
	if l := loyalty.OrderSnapshot(o.Metadata); l != nil {
		out.Loyalty = &loyaltyFacts{l.EarnPoints, l.RedeemPoints, l.PointsDiscount}
	}
	return out, nil
}

// balance fills in what a paid order owes after an edit, and which edit that was.
func balance(ctx context.Context, tx *tenancy.Tx, o *row, out *Order) error {
	if orderstate.ReconciliationRequired(o.Metadata) {
		return nil
	}
	due := int64(0)
	out.AmountDue = &due
	if !o.State.InPaidLifecycle() {
		return nil
	}
	owed, err := orderstate.AmountDue(ctx, tx, o.ID, o.GrandTotal)
	if due = max(0, owed); err != nil || due == 0 {
		return err
	}
	var before, after json.RawMessage
	var at *time.Time
	err = tx.QueryRow(ctx, "SELECT before, after, created_at FROM order_edit WHERE order_id = $1 AND balance > 0 ORDER BY created_at DESC LIMIT 1", o.ID).Scan(&before, &after, &at)
	if tenancy.NoRows(err) {
		return nil
	}
	if err == nil {
		out.BalanceChange = SummarizeEdit(before, after, at)
	}
	return err
}

func list[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return v
}

// State is what a confirmation page polls for.
type State struct {
	Code  string           `json:"code"`
	State orderstate.State `json:"state"`
	StatusFacts
	GrandTotal int64 `json:"grandTotal"`
}

// GetState is GET /v1/shop/orders/{code}/state. An unpaid order is reconciled as in Get and read again; any other takes
// one transaction.
func (s *Service) GetState(w http.ResponseWriter, r *http.Request) error {
	st, who, ok, err := s.request(w, r)
	if err != nil || !ok {
		return err
	}
	var o *row
	var out State
	read := func() error {
		return s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			if o, err = s.visible(ctx, tx, who); err != nil {
				return err
			}
			if o == nil {
				return errNotFound
			}
			facts, err := StatusesOf(ctx, tx, Ref{o.ID, o.State, o.Status})
			out = State{o.Code, o.State, facts[o.ID], o.GrandTotal}
			return err
		})
	}
	if err := read(); err != nil {
		return err
	}
	if o.unpaid() && s.Claim(st.ID, o.ID) {
		s.reconcile(r.Context(), st.ID, o.ID, who.code)
		if err := read(); err != nil {
			return err
		}
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}
