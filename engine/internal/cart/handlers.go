package cart

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/shipping"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The handlers below serve /v1/shop/cart. Each spends the request budget itself. The path parameter is "token".

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func pathToken(r *http.Request) string {
	v := r.PathValue("token")
	if r.URL.RawPath != "" { // the router matched the escaped path
		if u, err := url.PathUnescape(v); err == nil {
			return u
		}
	}
	return v
}

func (s *Service) options(r *http.Request, q quoteFields) ResponseOptions {
	return ResponseOptions{Token: auth.CustomerToken(r), ShipCountry: q.country, Intent: q.intent, ShippingMethodCode: q.method, RedeemPoints: q.points}
}

func body(r *http.Request, check func(*checker, *object)) error {
	v, err := readBody(r)
	if err != nil {
		return err
	}
	c := &checker{}
	if o, ok := c.object(v, []any{}); ok {
		check(c, o)
	}
	return c.err()
}

// Estimate is POST /v1/shop/cart/estimate: a price for items that are not stored.
func (s *Service) Estimate(w http.ResponseWriter, r *http.Request) error {
	st, err := s.admit(r)
	if err != nil {
		return err
	}
	var items []Item
	var q quoteFields
	var shipping int64
	err = body(r, func(c *checker, o *object) {
		items = c.items(o.get("items"), []any{"items"}, 1, 1)
		if n := c.optionalInteger(o.get("shipping"), []any{"shipping"}, 0, unbounded); n != nil {
			shipping = *n
		}
		q = c.quote(o)
	})
	if err != nil {
		return answer(w, r, err)
	}
	codes := q.stored()
	var out *PricedCart
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		out, err = s.PriceCart(ctx, tx, st, items, PriceOptions{CouponCodes: codes, Intent: q.intent, Shipping: shipping, ShippingMethodCode: q.method,
			RedeemPoints: q.points, Token: auth.CustomerToken(r), ShipCountry: q.country})
		return err
	})
	if err != nil {
		return answer(w, r, err)
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

// Create is POST /v1/shop/cart. With items it answers as adding them to the new cart would, in one request.
func (s *Service) Create(w http.ResponseWriter, r *http.Request) error {
	st, err := s.admit(r)
	if err != nil {
		return err
	}
	var items []Item
	var email *string
	var q quoteFields
	if err := body(r, func(c *checker, o *object) {
		if v := o.get("items"); v != (missing{}) {
			items = c.items(v, []any{"items"}, -1, 0)
		}
		email = c.optionalText(o.get("email"), []any{"email"}, -1, -1, emailFormat)
		q = c.quote(o)
	}); err != nil {
		return answer(w, r, err)
	}
	items = slices.DeleteFunc(items, func(i Item) bool { return i.Quantity <= 0 })
	codes, err := money.CanonicalCouponCodes(q.stored())
	if err != nil {
		return err
	}
	if email != nil {
		n := auth.NormalizeEmail(*email)
		email = &n
	}
	o := s.options(r, q)
	o.CouponCodes = q.quoted()
	var out *Response
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		row, err := s.insert(ctx, tx, st, o.Token, codes, email)
		if err != nil {
			return err
		}
		if len(items) > 0 {
			seeded, err := s.applyLines(ctx, tx, st, row, items, setLines)
			if err != nil {
				return err
			}
			if seeded != nil {
				row = seeded
			}
		}
		out, err = s.CartResponse(ctx, tx, st, row, o)
		return err
	})
	if err != nil {
		return answer(w, r, err)
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) insert(ctx context.Context, tx *tenancy.Tx, st *Store, token string, codes []string, email *string) (*Row, error) {
	var customerID *string
	if token != "" {
		c, err := s.auth.ResolveCustomer(ctx, tx, token, auth.RenewNever)
		if err != nil {
			return nil, err
		}
		if c != nil {
			customerID = &c.ID
		}
	}
	return s.insertFor(ctx, tx, st, customerID, codes, email)
}

func (s *Service) insertFor(ctx context.Context, tx *tenancy.Tx, st *Store, customerID *string, codes []string, email *string) (*Row, error) {
	expires, err := s.expiry(st, s.nowMS())
	if err != nil {
		return nil, err
	}
	return readRow(ctx, tx, "INSERT INTO cart (store_id, token, coupon_codes, customer_id, email, expires_at) VALUES ($1, $2, $3::text[], $4, $5, $6) RETURNING "+rowColumns,
		tx.StoreID(), newUUID(), codes, customerID, email, expires)
}

type quotedShipping struct {
	ShippingQuote
	Country string
}

func (q quotedShipping) MarshalJSON() ([]byte, error) {
	country, err := jsonx.Marshal(q.Country)
	if err != nil {
		return nil, err
	}
	quote, err := q.ShippingQuote.MarshalJSON()
	if err != nil {
		return nil, err
	}
	return slices.Concat([]byte(`{"country":`), country, []byte(","), quote[1:]), nil
}

// Get is GET /v1/shop/cart/{token}. With includeShippingMethods=1 and a two-letter shipCountry the answer also carries
// the shipping quote for that country, and the cart is priced with the method it selects.
func (s *Service) Get(w http.ResponseWriter, r *http.Request) error {
	st, err := s.admit(r)
	if err != nil {
		return err
	}
	c, query := &checker{}, readQuery(r)
	word := func(k string) *string { return c.optionalText(query.get(k), []any{k}, -1, -1, nil) }
	var q quoteFields
	q.couponCode = c.singleCoupon(query.get("couponCode"))
	q.couponCodes = c.queryCouponCodes(query.get("couponCodes"))
	q.intent = Intent(c.choice(query.get("pricingIntent"), []any{"pricingIntent"}, "preview", "checkout"))
	if v := word("shippingMethodCode"); v != nil {
		q.method = *v
	}
	if n := c.optionalInteger(coerced(query.get("redeemPoints")), []any{"redeemPoints"}, 1, unbounded); n != nil {
		q.points = *n
	}
	if v := word("shipCountry"); v != nil {
		q.country = *v
	}
	withShipping := c.choice(query.get("includeShippingMethods"), []any{"includeShippingMethods"}, "0", "1") == "1"
	if err := c.err(); err != nil {
		return answer(w, r, err)
	}
	o := s.options(r, q)
	o.CouponCodes = q.quoted()
	var out struct {
		Response
		ShippingQuote *quotedShipping `json:"shippingQuote,omitempty"`
	}
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		row, err := ByToken(ctx, tx, pathToken(r), false)
		if err != nil {
			return err
		}
		if row == nil {
			return errNotFound
		}
		if withShipping {
			if out.ShippingQuote, err = s.shippingFor(ctx, tx, st, row, o); err != nil {
				return err
			}
			if out.ShippingQuote != nil {
				if m := SelectMethod(out.ShippingQuote.Methods, o.ShippingMethodCode); m != "" {
					o.ShippingMethodCode = m
				}
			}
		}
		response, err := s.CartResponse(ctx, tx, st, row, o)
		if err == nil {
			out.Response = *response
		}
		return err
	})
	if err != nil {
		return answer(w, r, err)
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

// shippingFor is nil when the country is not a two-letter code or the cart's credit cannot be planned: the storefront
// then asks the shipping-methods route, which reports the reason.
func (s *Service) shippingFor(ctx context.Context, tx *tenancy.Tx, st *Store, row *Row, o ResponseOptions) (*quotedShipping, error) {
	if jsnum.Len(o.ShipCountry) != 2 {
		return nil, nil
	}
	out := &quotedShipping{ShippingQuote{Methods: []QuotedMethod{}}, upper(o.ShipCountry)}
	items, err := Items(ctx, tx, row)
	if err != nil || len(items) == 0 {
		return out, err
	}
	codes := o.CouponCodes
	if codes == nil {
		codes = row.CouponCodes
	}
	quote, err := s.QuoteShipping(ctx, tx, st, items, out.Country, codes, o.Token)
	var pricing *money.StackError
	if errors.As(err, &pricing) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out.ShippingQuote = *quote
	return out, nil
}

type expressQuote struct {
	RequiresShipping   bool            `json:"requiresShipping"` // false for a cart without a physical line
	ShippingMethodCode *string         `json:"shippingMethodCode"`
	Methods            []expressMethod `json:"methods"`
	Cart               *Response       `json:"cart"`
}

// ExpressQuote is POST /v1/shop/cart/{token}/express-quote: the total a wallet shows before an order exists. Until the
// shopper approves, a wallet reports only a coarse address, so the country decides tax and shipping, as at checkout. The
// answer's quoteHash is what checkout verifies again.
func (s *Service) ExpressQuote(w http.ResponseWriter, r *http.Request) error {
	st, err := s.admit(r)
	if err != nil {
		return err
	}
	var q quoteFields
	if err := body(r, func(c *checker, o *object) {
		country, _ := c.text(o.get("country"), []any{"country"}, -1, -1, anyCaseCountry)
		q.country = upper(country)
		if v := c.optionalText(o.get("shippingMethodCode"), []any{"shippingMethodCode"}, 1, 255, nil); v != nil {
			q.method = *v
		}
		q.couponCodes = c.couponCodes(o.get("couponCodes"), []any{"couponCodes"}, true)
		if n := c.optionalInteger(o.get("redeemPoints"), []any{"redeemPoints"}, 1, 1_000_000_000); n != nil {
			q.points = *n
		}
	}); err != nil {
		return answer(w, r, err)
	}
	w.Header().Set("Cache-Control", httpx.NoStore)
	o := s.options(r, q)
	o.Intent = Checkout
	out := expressQuote{Methods: []expressMethod{}}
	var blocked []string
	unshippable := ""
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		row, err := ByToken(ctx, tx, pathToken(r), false)
		if err != nil {
			return err
		}
		if row == nil {
			return errNotFound
		}
		invalid := httpx.NewError(http.StatusConflict, "CART_INVALID", "cart is empty, invalid, or already checked out")
		if !live(row) {
			return invalid
		}
		items, err := Items(ctx, tx, row)
		if err != nil {
			return err
		}
		if len(items) == 0 {
			return invalid
		}
		if o.CouponCodes = q.couponCodes; o.CouponCodes == nil {
			o.CouponCodes = row.CouponCodes
		}
		base, err := s.PriceCart(ctx, tx, st, items, PriceOptions{CouponCodes: o.CouponCodes, ShipCountry: q.country, Intent: Checkout, Token: o.Token})
		if err != nil {
			return err
		}
		if blocked = base.Unavailable; len(blocked) > 0 {
			return nil
		}
		skus := make([]string, len(items))
		for i, it := range items {
			skus[i] = it.SKU
		}
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM product_variant WHERE sku = ANY($1::text[]) AND deleted_at IS NULL AND fulfillment_type = 'physical')", skus).
			Scan(&out.RequiresShipping); err != nil {
			return err
		}
		o.ShippingMethodCode = ""
		if out.RequiresShipping {
			enabled, err := shipping.EnabledMethods(ctx, tx)
			if err != nil {
				return err
			}
			if out.Methods, err = offered(enabled, shipping.Context{Country: q.country, Subtotal: base.Subtotal, DiscountedSubtotalWithTax: &base.GrandTotal}); err != nil {
				return err
			}
			if len(out.Methods) == 0 {
				unshippable = "not_eligible"
				if len(enabled) == 0 {
					unshippable = "not_configured"
				}
				return nil
			}
			o.ShippingMethodCode = out.Methods[0].Code
			if slices.ContainsFunc(out.Methods, func(m expressMethod) bool { return m.Code == q.method }) {
				o.ShippingMethodCode = q.method
			}
			out.ShippingMethodCode = &o.ShippingMethodCode
		}
		if out.Cart, err = s.CartResponse(ctx, tx, st, row, o); err != nil {
			return err
		}
		blocked = out.Cart.Unavailable
		return nil
	})
	switch {
	case err != nil:
		return answer(w, r, err)
	case len(blocked) > 0:
		return httpx.WriteErrorExtra(w, r, httpx.NewError(http.StatusConflict, "OUT_OF_STOCK", "unavailable or out of stock"), "skus", blocked)
	case unshippable != "":
		return httpx.WriteErrorExtra(w, r, httpx.NewError(http.StatusConflict, "SHIPPING_UNAVAILABLE", "shipping unavailable"), "reason", unshippable)
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

func offered(enabled []shipping.Method, about shipping.Context) ([]expressMethod, error) {
	out := []expressMethod{}
	for _, m := range enabled {
		ok, err := shipping.Eligible(m.Calculator, about)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		rate, err := shipping.Rate(m.Calculator)
		if err != nil {
			return nil, err
		}
		out = append(out, expressMethod{m.Code, m.Name, rate})
	}
	byPrice(out)
	return out, nil
}

// change runs one mutation under the cart's row lock.
func (s *Service) change(w http.ResponseWriter, r *http.Request, st *Store, fn func(context.Context, *tenancy.Tx, *Row) (changed, error)) error {
	var out changed
	err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		row, err := ByToken(ctx, tx, pathToken(r), true)
		if err != nil {
			return err
		}
		if row == nil {
			return errNotFound
		}
		out, err = fn(ctx, tx, row)
		return err
	})
	if err != nil {
		return answer(w, r, err)
	}
	return out.write(w)
}

// UpdateLines is PATCH /v1/shop/cart/{token}/lines. Lines that only add need no revision and add up, so two tabs cannot
// lose each other's lines. Anything else must name the revision it was based on and sets quantities; 0 removes.
func (s *Service) UpdateLines(w http.ResponseWriter, r *http.Request) error {
	st, err := s.admit(r)
	if err != nil {
		return err
	}
	var lines []Item
	var q quoteFields
	var expected *int64
	err = body(r, func(c *checker, o *object) {
		lines = c.items(o.get("lines"), []any{"lines"}, -1, 0)
		q = c.quote(o)
		expected = c.optionalInteger(o.get("expectedRevision"), []any{"expectedRevision"}, unbounded, unbounded)
	})
	if err != nil {
		return answer(w, r, err)
	}
	couponsSent := q.couponCodes != nil || q.couponCode != nil
	appends := !couponsSent && len(lines) > 0 && !slices.ContainsFunc(lines, func(l Item) bool { return l.Quantity <= 0 })
	mode := setLines
	if expected == nil {
		mode = addLines
	}
	o := s.options(r, q)
	return s.change(w, r, st, func(ctx context.Context, tx *tenancy.Tx, row *Row) (out changed, err error) {
		if code := blocker(row, expected, !appends); code != "" {
			out.conflict, err = s.conflict(ctx, tx, st, row, code, o)
			return out, err
		}
		updated, err := s.applyLines(ctx, tx, st, row, lines, mode)
		if err != nil {
			return out, err
		}
		if updated == nil {
			out.conflict, err = s.conflict(ctx, tx, st, row, Converted, o)
			return out, err
		}
		if couponsSent {
			codes, err := money.CanonicalCouponCodes(q.stored())
			if err != nil {
				return out, err
			}
			if updated, err = setCoupons(ctx, tx, updated.ID, codes); err != nil {
				return out, err
			}
		}
		out.cart, err = s.CartResponse(ctx, tx, st, updated, o)
		return out, err
	})
}

// Identify is PATCH /v1/shop/cart/{token}: it stores the shopper's address for a recovery message. The address
// is not proof of owning the account that has it, so only that account's own session links the cart to it.
func (s *Service) Identify(w http.ResponseWriter, r *http.Request) error {
	st, err := s.admit(r)
	if err != nil {
		return err
	}
	var email string
	var expected *int64
	if err := body(r, func(c *checker, o *object) {
		email, _ = c.text(o.get("email"), []any{"email"}, -1, -1, emailFormat)
		expected = c.optionalInteger(o.get("expectedRevision"), []any{"expectedRevision"}, unbounded, unbounded)
	}); err != nil {
		return answer(w, r, err)
	}
	return s.change(w, r, st, func(ctx context.Context, tx *tenancy.Tx, row *Row) (out changed, err error) {
		if code := blocker(row, expected, true); code != "" {
			out.conflict, err = s.conflict(ctx, tx, st, row, code, ResponseOptions{})
			return out, err
		}
		if _, err := Items(ctx, tx, row); err != nil {
			return out, err
		}
		email := auth.NormalizeEmail(email)
		var owner *string
		if token := auth.CustomerToken(r); token != "" {
			me, err := s.auth.ResolveCustomer(ctx, tx, token, auth.RenewNever)
			if err != nil {
				return out, err
			}
			if me != nil && me.Email == email {
				owner = &me.ID
			}
		}
		updated, err := readRow(ctx, tx, `UPDATE cart SET email = $2, customer_id = coalesce(customer_id, $4::text::uuid),
			updated_at = $3, revision = revision + 1 WHERE id = $1 AND status IN ('active', 'abandoned') RETURNING `+rowColumns, row.ID, email, s.nowMS(), owner)
		if err != nil {
			return out, err
		}
		if updated == nil {
			out.conflict, err = s.conflict(ctx, tx, st, row, Converted, ResponseOptions{})
			return out, err
		}
		out.cart, err = s.CartResponse(ctx, tx, st, updated, ResponseOptions{})
		return out, err
	})
}

// Merge is POST /v1/shop/cart/{token}/merge: after signing in, the guest's cart becomes the customer's and takes over
// the lines of their other active carts. All carts are locked in id order, so that two merges cannot deadlock and no
// checkout can slip in between.
func (s *Service) Merge(w http.ResponseWriter, r *http.Request) error {
	st, err := s.admit(r)
	if err != nil {
		return err
	}
	c := &checker{}
	expected := c.optionalInteger(coerced(readQuery(r).get("expectedRevision")), []any{"expectedRevision"}, unbounded, unbounded)
	if err := c.err(); err != nil {
		return answer(w, r, err)
	}
	o := ResponseOptions{Token: auth.CustomerToken(r)}
	var out changed
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		out, err = s.merge(ctx, tx, st, pathToken(r), expected, o)
		return err
	})
	if err != nil {
		return answer(w, r, err)
	}
	return out.write(w)
}

func (s *Service) merge(ctx context.Context, tx *tenancy.Tx, st *Store, token string, expected *int64, o ResponseOptions) (out changed, err error) {
	var customer *auth.Customer
	if o.Token != "" {
		if customer, err = s.auth.ResolveCustomer(ctx, tx, o.Token, auth.RenewNever); err != nil {
			return out, err
		}
	}
	if customer == nil {
		return out, httpx.NewError(http.StatusUnauthorized, "AUTH_REQUIRED", "authentication required to merge")
	}
	found, err := ByToken(ctx, tx, token, false)
	if err != nil {
		return out, err
	}
	if found == nil {
		return out, errNotFound
	}
	// One more than may be merged is chosen, so that too many carts are refused and never silently left out.
	candidates, err := readRows(ctx, tx, "SELECT "+rowColumns+` FROM cart WHERE id <> $1 AND customer_id = $2 AND status = 'active' AND converted_order_id IS NULL
		ORDER BY id LIMIT $3`, found.ID, customer.ID, MaxLines)
	if err != nil {
		return out, err
	}
	chosen := []string{found.ID}
	for _, c := range candidates {
		chosen = append(chosen, c.ID)
	}
	locked, err := readRows(ctx, tx, "SELECT "+rowColumns+" FROM cart WHERE id = ANY($1::text[]::uuid[]) ORDER BY id FOR UPDATE", chosen)
	if err != nil {
		return out, err
	}
	var row *Row
	var others []*Row
	for _, l := range locked {
		switch {
		case l.ID == found.ID:
			row = l
		case l.CustomerID != nil && *l.CustomerID == customer.ID && l.Status == "active" && l.ConvertedOrderID == nil: // still, after the wait for its lock
			others = append(others, l)
		}
	}
	if row == nil {
		return out, errNotFound
	}
	if code := blocker(row, expected, true); code != "" {
		out.conflict, err = s.conflict(ctx, tx, st, row, code, o)
		return out, err
	}
	if len(chosen) > MaxLines {
		return out, tooLarge(row)
	}
	own, err := Items(ctx, tx, row)
	if err != nil {
		return out, err
	}
	union := map[string]bool{}
	for _, l := range own {
		union[l.SKU] = true
	}
	// Nothing is written until every cart and their union are known to fit.
	var moved []Item
	var donors []string
	for _, other := range others {
		donors = append(donors, other.ID)
		lines, err := Items(ctx, tx, other)
		var large *TooLargeError
		if errors.As(err, &large) {
			return out, tooLarge(row)
		}
		if err != nil {
			return out, err
		}
		for _, l := range lines {
			union[l.SKU] = true
		}
		if moved = append(moved, lines...); len(union) > MaxLines {
			return out, tooLarge(row)
		}
	}
	added := normalize(moved, addLines)
	for i := range added {
		added[i].Quantity = min(added[i].Quantity, MaxLineQuantity)
	}
	if err := writeLines(ctx, tx, row.ID, added, mergeLines); err != nil {
		return out, err
	}
	if _, err := tx.Exec(ctx, "UPDATE cart_line SET quantity = $2 WHERE cart_id = $1 AND quantity > $2", row.ID, MaxLineQuantity); err != nil {
		return out, err
	}
	if len(donors) > 0 {
		if _, err := tx.Exec(ctx, "DELETE FROM cart_line WHERE cart_id = ANY($1::text[]::uuid[])", donors); err != nil {
			return out, err
		}
		if _, err := tx.Exec(ctx, `UPDATE cart SET status = 'merged', updated_at = $2, revision = revision + 1
			WHERE id = ANY($1::text[]::uuid[]) AND status = 'active' AND converted_order_id IS NULL`, donors, s.nowMS()); err != nil {
			return out, err
		}
	}
	updated, err := readRow(ctx, tx, `UPDATE cart SET customer_id = $2, updated_at = $3, revision = revision + 1
		WHERE id = $1 AND status IN ('active', 'abandoned') RETURNING `+rowColumns, row.ID, customer.ID, s.nowMS())
	if err != nil {
		return out, err
	}
	if updated == nil {
		out.conflict, err = s.conflict(ctx, tx, st, row, Converted, o)
		return out, err
	}
	out.cart, err = s.CartResponse(ctx, tx, st, updated, o)
	return out, err
}

func readRows(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) ([]*Row, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Row
	for rows.Next() {
		var r Row
		if err := rows.Scan(r.fields()...); err != nil {
			return nil, err
		}
		out = append(out, &r)
	}
	return out, rows.Err()
}
