package shopper

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/ordernumber"
	"github.com/Orthic-Labs/sellright/engine/internal/orders"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

var trackQuery = reqin.Shape(reqin.Field{Name: "code", Type: reqin.String(reqin.Min(1), reqin.Max(128))}, reqin.Field{Name: "email", Type: reqin.String(reqin.Trim(), reqin.Email(), reqin.Max(254))},
	reqin.Field{Name: "turnstileToken", Type: reqin.Optional(reqin.String(reqin.Max(2048)))}, reqin.Field{Name: "rt", Type: reqin.Optional(reqin.String(reqin.Max(256)))})

// trackKey is a throttle key: a JSON list, so that no part can imitate a separator.
func trackKey(parts ...string) string {
	b, _ := jsonx.Marshal(parts) // strings always encode
	return string(b)
}

func errTracking(retry int) error {
	return &httpx.Error{Status: http.StatusTooManyRequests, Code: "RATE_LIMITED", Message: "too many tracking attempts", RetryAfter: time.Duration(retry) * time.Second}
}

type trackedLine struct {
	SKU           string  `json:"sku"`
	Name          string  `json:"name"`
	ProductName   *string `json:"productName"`
	Quantity      int64   `json:"quantity"`
	UnitPrice     int64   `json:"unitPrice"`
	LineTotal     int64   `json:"lineTotal"`
	IsPreOrder    bool    `json:"isPreOrder"`
	ShipDate      *string `json:"shipDate"`
	ShipDateLabel *string `json:"shipDateLabel"`
	Image         *string `json:"image"`
	Backorder     bool    `json:"backorder"`
	ShipLabel     *string `json:"shipLabel"`
}

type tracked struct {
	Code  string           `json:"code"`
	State orderstate.State `json:"state"`
	orders.StatusFacts
	PlacedAt        *string              `json:"placedAt"`
	Currency        string               `json:"currency"`
	Subtotal        int64                `json:"subtotal"`
	ShippingTotal   int64                `json:"shippingTotal"`
	TaxTotal        int64                `json:"taxTotal"`
	DiscountTotal   int64                `json:"discountTotal"`
	GrandTotal      int64                `json:"grandTotal"`
	ShippingAddress any                  `json:"shippingAddress"`
	Payments        []orders.Payment     `json:"payments"`
	Fulfillments    []orders.Fulfillment `json:"fulfillments"`
	Lines           []trackedLine        `json:"lines"`
	HasBackorder    bool                 `json:"hasBackorder"`
}

type region struct {
	City     *string `json:"city"`
	Province *string `json:"province"`
	Country  *string `json:"country"`
}

// redact leaves city, region and country. An order's code and address are not secrets, so they do not open a home address;
// the receipt token does.
func redact(address json.RawMessage) any {
	v := jsval.Parse(address)
	switch v.(type) {
	case map[string]any, []any:
	default:
		return nil
	}
	pick := func(keys ...string) *string {
		for _, k := range keys {
			if s, _ := jsval.Text(jsval.Get(v, k)); s != "" {
				return &s
			}
		}
		return nil
	}
	return region{pick("city"), pick("province", "region", "state"), pick("country")}
}

// Track is GET /v1/shop/track: an order by its code and the buyer's address. Three budgets apply per network: over all
// codes, over failures for one address, and over one code. So neither codes nor addresses can be swept.
func (s *Service) Track(w http.ResponseWriter, r *http.Request) error {
	q, err := reqin.Query(r, trackQuery)
	if err != nil {
		return reqin.Answer(w, err)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	ctx, ip, code, email := r.Context(), s.ClientIP(r), q.Text("code"), q.Text("email")
	network := ratelimit.IPKey(ip)
	limits := s.Limiter.Backend()
	retry, err := limits.Consume(ctx, "tracking-ip", trackKey(st.ID, network), time.Hour, 30)
	if err != nil {
		return err
	}
	emailKey := trackKey(st.ID, network, jsval.Slice(jsnum.Lower(jsnum.Trim(email)), 254))
	if retry == 0 {
		if retry, err = limits.Check(ctx, "tracking-email-fail", emailKey, time.Hour, 5); err != nil {
			return err
		}
	}
	codeKey := trackKey(st.ID, network, jsval.Slice(jsnum.Lower(strings.TrimPrefix(jsnum.Trim(code), "#")), 100))
	if retry == 0 {
		if retry, err = limits.Consume(ctx, "tracking", codeKey, time.Hour, 10); err != nil {
			return err
		}
	}
	if retry > 0 {
		return errTracking(retry)
	}
	if !s.botPassed(r, st, q.Text("turnstileToken"), ip) {
		return fail(http.StatusForbidden, "BOT_CHECK_FAILED", "verification failed")
	}
	receipt := q.Text("rt")
	if !q.Has("rt") {
		receipt, _ = auth.Header(r, "X-Receipt-Token")
	}
	var out *tracked
	if err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		out, err = track(ctx, tx, code, email, receipt)
		return err
	}); err != nil {
		return err
	}
	if out == nil {
		if err := limits.RecordFailure(ctx, "tracking-email-fail", emailKey, time.Hour); err != nil {
			return err
		}
		return fail(http.StatusNotFound, "ORDER_NOT_FOUND", "order not found for that code + email")
	}
	if err := limits.Clear(ctx, "tracking", codeKey); err != nil {
		return err
	}
	if err := limits.Clear(ctx, "tracking-email-fail", emailKey); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

type found struct {
	tracked
	id            string
	status        orders.Status
	owner, secret *string
	metadata      json.RawMessage
	address       *string
}

// track returns nil for an order that is not there or not this buyer's.
func track(ctx context.Context, tx *tenancy.Tx, code, email, receipt string) (*tracked, error) {
	candidates := ordernumber.Candidates(code) // "#1001" and "1001" name one order; the exact spelling wins
	list, err := collect(ctx, tx, func(scan func(...any) error) (o found, err error) {
		var state string
		var placed *time.Time
		if err = scan(&o.id, &o.Code, &state, &o.status, &placed, &o.Currency, &o.Subtotal, &o.ShippingTotal, &o.TaxTotal, &o.DiscountTotal, &o.GrandTotal, &o.address, &o.owner, &o.secret, &o.metadata); err != nil {
			return o, err
		}
		o.PlacedAt = jsval.ISOOrNil(placed)
		o.State, err = orderstate.Parse(state)
		return o, err
	}, `SELECT id::text, code, state::text, status, placed_at, currency, subtotal, shipping_total, tax_total, discount_total, grand_total, shipping_address::text, customer_id::text, receipt_token, metadata
		FROM "order" WHERE store_id = $1 AND code = ANY($2::text[]) AND deleted_at IS NULL`, tx.StoreID(), candidates)
	if err != nil {
		return nil, err
	}
	var o *found
	for _, c := range candidates {
		if i := slices.IndexFunc(list, func(f found) bool { return f.Code == c }); i >= 0 {
			o = &list[i]
			break
		}
	}
	if o == nil {
		return nil, nil
	}
	contact, given := jsval.Text(jsval.Get(jsval.Parse(o.metadata), "contact", "email"))
	want := jsnum.Lower(email)
	if (!given || jsnum.Lower(contact) != want) && o.owner == nil {
		return nil, nil
	}
	if !given || jsnum.Lower(contact) != want {
		var own string
		err := tx.QueryRow(ctx, "SELECT email FROM customer WHERE store_id = $1 AND id = $2 LIMIT 1", tx.StoreID(), *o.owner).Scan(&own)
		if tenancy.NoRows(err) || err == nil && jsnum.Lower(own) != want {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
	}
	facts, err := orders.StatusesOf(ctx, tx, orders.Ref{ID: o.id, State: o.State, Status: o.status})
	if err != nil {
		return nil, err
	}
	lines, err := orders.Lines(ctx, tx, o.id)
	if err != nil {
		return nil, err
	}
	payments, err := orders.Payments(ctx, tx, o.id)
	if err != nil {
		return nil, err
	}
	shipments, err := orders.Fulfillments(ctx, tx, o.id)
	if err != nil {
		return nil, err
	}
	o.StatusFacts, o.HasBackorder, o.Lines = facts[o.id], orders.HasBackorder(lines[o.id]), []trackedLine{}
	for _, l := range lines[o.id] {
		o.Lines = append(o.Lines, trackedLine{l.SKU, l.Name, l.ProductName, l.Quantity, l.UnitPrice, l.LineTotal, l.IsPreOrder, l.ShipDate, l.ShipDateLabel, l.Image, l.Backorder, l.ShipLabel})
	}
	o.Payments, o.Fulfillments = append([]orders.Payment{}, payments[o.id]...), append([]orders.Fulfillment{}, shipments[o.id]...)
	full, err := jsval.Canonical(o.address)
	if err != nil {
		return nil, err
	}
	o.ShippingAddress = any(full)
	if o.secret == nil || !orders.TokensMatch(receipt, *o.secret) {
		o.ShippingAddress = redact(full)
	}
	return &o.tracked, nil
}

// GiftCard is GET /v1/shop/gift-card/{code}. A balance tells that a code exists, so lookups, and unknown codes even more, are
// bounded per store and network.
func (s *Service) GiftCard(w http.ResponseWriter, r *http.Request) error {
	if shopreq.Param(r, "code") == "" {
		return shopreq.NoRoute(w)
	}
	code, err := reqin.Param(r, "code", reqin.String(reqin.Min(1), reqin.Max(128)))
	if err != nil {
		return reqin.Answer(w, err)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	ctx, ip := r.Context(), s.ClientIP(r)
	retry, err := s.Limiter.GiftCardLookupRetryAfter(ctx, ip, st.ID)
	if err != nil {
		return err
	}
	if retry > 0 {
		e := tooMany("attempts")(retry).(*httpx.Error)
		e.RetryAfter = time.Duration(retry) * time.Second
		return e
	}
	var card struct {
		Code     string `json:"code"`
		Balance  int64  `json:"balance"`
		Currency string `json:"currency"`
		Valid    bool   `json:"valid"`
	}
	err = s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "SELECT code, balance, currency, enabled AND balance > 0 AND (expires_at IS NULL OR expires_at > $3) FROM gift_card WHERE store_id = $1 AND code = $2 LIMIT 1", st.ID, code, now()).
			Scan(&card.Code, &card.Balance, &card.Currency, &card.Valid)
	})
	if tenancy.NoRows(err) {
		if err := s.Limiter.RecordGiftCardMiss(ctx, ip, st.ID); err != nil {
			return err
		}
		return fail(http.StatusNotFound, "GIFT_CARD_NOT_FOUND", "gift card not found")
	}
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, card)
}
