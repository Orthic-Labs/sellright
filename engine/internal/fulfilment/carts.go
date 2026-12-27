package fulfilment

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cart"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// AbandonedCarts is GET /v1/admin/abandoned-carts: carts that became no order. An empty cart is left out of the page and
// still counts in the total, as the page expects.
func (s *Service) AbandonedCarts(w http.ResponseWriter, r *http.Request) error {
	q, err := reqin.Query(r, reqin.Shape(field("page", reqin.Default(reqin.Coerced(reqin.Int(reqin.AtLeast(1))), int64(1))),
		field("pageSize", reqin.Default(reqin.Coerced(reqin.Int(reqin.AtLeast(1), reqin.AtMost(100))), int64(25)))))
	if err != nil {
		return reqin.AdminError(err)
	}
	_, st, err := s.staff(r, read, "")
	if err != nil {
		return err
	}
	type row struct {
		Token     string  `json:"token"`
		Status    string  `json:"status"`
		UpdatedAt string  `json:"updatedAt"`
		Email     *string `json:"email"`
		Items     int64   `json:"items"`
	}
	out := struct {
		Items    []row `json:"items"`
		Total    int64 `json:"total"`
		Page     int64 `json:"page"`
		PageSize int64 `json:"pageSize"`
	}{Items: []row{}, Page: q.Int("page"), PageSize: q.Int("pageSize")}
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, `SELECT c.token, c.status::text, c.updated_at, coalesce(c.email, u.email), (SELECT coalesce(sum(l.quantity), 0) FROM cart_line l WHERE l.cart_id = c.id)
			FROM cart c LEFT JOIN customer u ON u.id = c.customer_id WHERE c.store_id = $1 AND c.converted_order_id IS NULL ORDER BY c.updated_at DESC LIMIT $2 OFFSET $3`,
			tx.StoreID(), out.PageSize, (out.Page-1)*out.PageSize)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c row
			var at time.Time
			if err := rows.Scan(&c.Token, &c.Status, &at, &c.Email, &c.Items); err != nil {
				return err
			}
			if c.UpdatedAt = iso(at); c.Items > 0 {
				out.Items = append(out.Items, c)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "SELECT count(*) FROM cart WHERE store_id = $1 AND converted_order_id IS NULL", tx.StoreID()).Scan(&out.Total)
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

const quotesPerMinute = 60

func quoteBody() reqin.Type {
	// A code is bounded in UTF-16 units further down. One over the bound in characters too is reported by Max alone.
	fits := reqin.Refine(func(v any) bool {
		s, _ := v.(string)
		return jsnum.Len(s) <= 255 || utf8.RuneCountInString(s) > 255
	}, "coupon code is too long")
	few := reqin.Refine(func(v any) bool { l, _ := v.([]any); return len(l) <= 20 }, "at most 20 coupon codes per request")
	return reqin.Shape(
		field("country", reqin.String(reqin.Exactly(2))),
		field("items", reqin.Array(reqin.Shape(field("sku", reqin.String(reqin.Min(1))), field("quantity", reqin.Int(reqin.AtLeast(1), reqin.AtMost(10000)))), reqin.Min(1), reqin.Max(cart.MaxLines))),
		field("couponCode", reqin.Optional(reqin.String())),
		field("couponCodes", reqin.Optional(reqin.Array(reqin.String(reqin.Min(1), reqin.Max(255), fits), reqin.Max(100), few))),
		field("redeemPoints", reqin.Optional(reqin.Int(reqin.AtLeast(1))))) // accepted and not used: checkout decides shipping before points
}

// QuoteShipping is POST /v1/shop/shipping-methods: what sending these items to a country costs. The shop prices the items
// itself, because a free-shipping threshold counts discounts and tax.
func (s *Service) QuoteShipping(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	b, err := reqin.Body(r, quoteBody())
	if err != nil {
		return reqin.Answer(w, err)
	}
	key, err := jsonx.Marshal([]string{st.ID, ratelimit.IPKey(s.ClientIP(r))})
	if err != nil {
		return err
	}
	retry, err := s.Limiter.Backend().Consume(r.Context(), "shop-shipping-quote", string(key), time.Minute, quotesPerMinute)
	if err != nil {
		return err
	}
	if retry > 0 {
		e := httpx.NewError(http.StatusTooManyRequests, "RATE_LIMITED", "too many requests — try again in "+strconv.Itoa(retry)+"s")
		e.RetryAfter = time.Duration(retry) * time.Second
		return e
	}
	list := items(b.List("items"))
	asked := make([]cart.Item, len(list))
	for i, it := range list {
		asked[i] = cart.Item{SKU: it.SKU, Quantity: it.Quantity}
	}
	var coupons []string
	if b.Has("couponCodes") {
		for _, c := range b.List("couponCodes") {
			coupons = append(coupons, c.(string))
		}
	} else if c := b.Text("couponCode"); c != "" {
		coupons = []string{c}
	}
	var quote *cart.ShippingQuote
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		quote, err = s.Cart.QuoteShipping(ctx, tx, st, asked, b.Text("country"), coupons, auth.CustomerToken(r))
		return err
	})
	var priced *money.StackError
	if errors.As(err, &priced) {
		return cart.StackError(priced)
	}
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, quote)
}
