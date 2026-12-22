package account

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/orders"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// owns is the predicate for the caller's orders: linked to the account, and not only by an address the account has not
// proven. The first arguments are the store and the customer.
func owns(tx *tenancy.Tx, c *auth.Customer) (where string, args []any) {
	proof, more := auth.OrderProvenanceSQL("o", 3, c)
	return "o.store_id = $1 AND o.customer_id = $2 AND " + proof, append([]any{tx.StoreID(), c.ID}, more...)
}

type orderLine struct {
	Backorder     bool    `json:"backorder"`
	ShipLabel     *string `json:"shipLabel"`
	SKU           string  `json:"sku"`
	Name          string  `json:"name"`
	ProductName   *string `json:"productName"`
	Quantity      int64   `json:"quantity"`
	UnitPrice     int64   `json:"unitPrice"`
	LineTotal     int64   `json:"lineTotal"`
	Image         *string `json:"image"`
	IsPreOrder    bool    `json:"isPreOrder"`
	ShipDate      *string `json:"shipDate"`
	ShipDateLabel *string `json:"shipDateLabel"`
	ProductSlug   *string `json:"productSlug"`
	Reviewed      bool    `json:"reviewed"` // a second review of the product would be refused
}

type orderItem struct {
	Code  string           `json:"code"`
	State orderstate.State `json:"state"`
	orders.StatusFacts
	Currency       string  `json:"currency"`
	GrandTotal     int64   `json:"grandTotal"`
	LineCount      int64   `json:"lines"`
	PlacedAt       *string `json:"placedAt"`
	Subtotal       int64   `json:"subtotal"`
	ShippingTotal  int64   `json:"shippingTotal"`
	TaxTotal       int64   `json:"taxTotal"`
	DiscountTotal  int64   `json:"discountTotal"`
	ShippingMethod *string `json:"shippingMethodName"`
	orders.Summary
	HasBackorder bool        `json:"hasBackorder"`
	Items        []orderLine `json:"items"`

	ref orders.Ref
}

// reviewed returns which products of the lines the customer has reviewed, whatever became of the review.
func reviewed(ctx context.Context, tx *tenancy.Tx, c *auth.Customer, lines map[string][]orders.Line) (map[string]bool, error) {
	var slugs []string
	for _, list := range lines {
		for _, l := range list {
			if l.ProductSlug != nil && *l.ProductSlug != "" {
				slugs = append(slugs, *l.ProductSlug)
			}
		}
	}
	out := map[string]bool{}
	if len(slugs) == 0 {
		return out, nil
	}
	found, err := collect(ctx, tx, func(scan func(...any) error) (s string, err error) { return s, scan(&s) },
		`SELECT p.slug FROM product_review v JOIN product p ON v.product_id = p.id WHERE v.store_id = $1 AND p.slug = ANY($2::text[]) AND (v.customer_id = $3 OR v.author_email = $4)`,
		tx.StoreID(), slugs, c.ID, auth.NormalizeEmail(c.Email))
	for _, s := range found {
		out[s] = true
	}
	return out, err
}

var pageQuery = reqin.Shape(reqin.Field{Name: "limit", Type: reqin.Default(reqin.Coerced(reqin.Int(reqin.AtLeast(1), reqin.AtMost(50))), int64(20))},
	reqin.Field{Name: "offset", Type: reqin.Default(reqin.Coerced(reqin.Int(reqin.AtLeast(0))), int64(0))})

// Orders is GET /v1/shop/account/orders, newest first.
func (s *Service) Orders(w http.ResponseWriter, r *http.Request) error {
	q, err := reqin.Query(r, pageQuery)
	if err != nil {
		return reqin.Answer(w, err)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	out := struct {
		Items  []orderItem `json:"items"`
		Total  int64       `json:"total"`
		Limit  int64       `json:"limit"`
		Offset int64       `json:"offset"`
	}{Limit: q.Int("limit"), Offset: q.Int("offset")}
	if err := s.asCustomer(r, st, func(ctx context.Context, tx *tenancy.Tx, c *auth.Customer) error {
		where, args := owns(tx, c)
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM "order" o WHERE `+where, args...).Scan(&out.Total); err != nil {
			return err
		}
		n := strings.NewReplacer("$L", placeholder(len(args)+1), "$O", placeholder(len(args)+2))
		out.Items, err = collect(ctx, tx, func(scan func(...any) error) (i orderItem, err error) {
			var state string
			var placed *time.Time
			if err = scan(&i.ref.ID, &i.Code, &state, &i.ref.Status, &i.Currency, &i.GrandTotal, &placed, &i.Subtotal, &i.ShippingTotal, &i.TaxTotal, &i.DiscountTotal, &i.ShippingMethod, &i.LineCount); err != nil {
				return i, err
			}
			i.State, err = orderstate.Parse(state)
			i.ref.State, i.PlacedAt = i.State, jsval.ISOOrNil(placed)
			return i, err
		}, n.Replace(`SELECT o.id::text, o.code, o.state::text, o.status, o.currency, o.grand_total, o.placed_at, o.subtotal, o.shipping_total, o.tax_total, o.discount_total, o.shipping_method_name,
			(SELECT count(*) FROM order_line l WHERE l.order_id = o.id) FROM "order" o WHERE `+where+` ORDER BY o.created_at DESC LIMIT $L OFFSET $O`), append(args, out.Limit, out.Offset)...)
		if err != nil {
			return err
		}
		ids, refs := make([]string, len(out.Items)), make([]orders.Ref, len(out.Items))
		for i, o := range out.Items {
			ids[i], refs[i] = o.ref.ID, o.ref
		}
		facts, err := orders.StatusesOf(ctx, tx, refs...)
		if err != nil {
			return err
		}
		lines, err := orders.Lines(ctx, tx, ids...)
		if err != nil {
			return err
		}
		shipments, err := orders.Fulfillments(ctx, tx, ids...)
		if err != nil {
			return err
		}
		seen, err := reviewed(ctx, tx, c, lines)
		if err != nil {
			return err
		}
		for i := range out.Items {
			o := &out.Items[i]
			mine := lines[o.ref.ID]
			o.StatusFacts, o.Summary, o.HasBackorder, o.Items = facts[o.ref.ID], orders.Summarize(mine, shipments[o.ref.ID]), orders.HasBackorder(mine), []orderLine{}
			for _, l := range mine {
				o.Items = append(o.Items, orderLine{l.Backorder, l.ShipLabel, l.SKU, l.Name, l.ProductName, l.Quantity, l.UnitPrice, l.LineTotal, l.Image, l.IsPreOrder, l.ShipDate, l.ShipDateLabel, l.ProductSlug,
					l.ProductSlug != nil && seen[*l.ProductSlug]})
			}
		}
		return nil
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

func placeholder(n int) string { return "$" + jsval.Number(float64(n)) }

type detailLine struct {
	orders.Line
	Reviewed bool `json:"reviewed"`
}

type orderDetail struct {
	Code  string           `json:"code"`
	State orderstate.State `json:"state"`
	orders.StatusFacts
	Currency        string               `json:"currency"`
	ShippingMethod  *string              `json:"shippingMethodName"`
	Subtotal        int64                `json:"subtotal"`
	ShippingTotal   int64                `json:"shippingTotal"`
	TaxTotal        int64                `json:"taxTotal"`
	DiscountTotal   int64                `json:"discountTotal"`
	GrandTotal      int64                `json:"grandTotal"`
	PlacedAt        *string              `json:"placedAt"`
	ShippingAddress json.RawMessage      `json:"shippingAddress"`
	BillingAddress  json.RawMessage      `json:"billingAddress"`
	PromotionCode   *string              `json:"promotionCode"`
	CouponCodes     []string             `json:"couponCodes"`
	Payments        []orders.Payment     `json:"payments"`
	Fulfillments    []orders.Fulfillment `json:"fulfillments"`
	Lines           []detailLine         `json:"lines"`
	HasBackorder    bool                 `json:"hasBackorder"`
}

func errOrder() error { return fail(http.StatusNotFound, "ORDER_NOT_FOUND", "order not found") }

func orEmpty[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}

// Order is GET /v1/shop/account/orders/{code}. Without a session it answers 404, not 401, as the source does.
func (s *Service) Order(w http.ResponseWriter, r *http.Request) error {
	code := shopreq.Param(r, "code")
	if code == "" {
		return shopreq.NoRoute(w)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	var o orderDetail
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		c, err := s.me(ctx, tx, r)
		if err != nil {
			return err
		}
		if c == nil {
			return fail(http.StatusNotFound, "NOT_AUTHENTICATED", "not authenticated")
		}
		where, args := owns(tx, c)
		var id, state string
		var status orders.Status
		var placed *time.Time
		var shipping, billing, promotion *string
		var coupons []string
		err = tx.QueryRow(ctx, `SELECT o.id::text, o.code, o.state::text, o.status, o.currency, o.shipping_method_name, o.subtotal, o.shipping_total, o.tax_total, o.discount_total, o.grand_total, o.placed_at,
			o.shipping_address::text, o.billing_address::text, o.promotion_id::text, o.coupon_codes FROM "order" o WHERE `+where+" AND o.code = "+placeholder(len(args)+1)+" LIMIT 1", append(args, code)...).
			Scan(&id, &o.Code, &state, &status, &o.Currency, &o.ShippingMethod, &o.Subtotal, &o.ShippingTotal, &o.TaxTotal, &o.DiscountTotal, &o.GrandTotal, &placed, &shipping, &billing, &promotion, &coupons)
		if tenancy.NoRows(err) {
			return errOrder()
		}
		if err != nil {
			return err
		}
		o.PlacedAt = jsval.ISOOrNil(placed)
		if o.State, err = orderstate.Parse(state); err != nil {
			return err
		}
		if o.ShippingAddress, err = jsval.Canonical(shipping); err != nil {
			return err
		}
		if o.BillingAddress, err = jsval.Canonical(billing); err != nil {
			return err
		}
		lines, err := orders.Lines(ctx, tx, id)
		if err != nil {
			return err
		}
		seen, err := reviewed(ctx, tx, c, lines)
		if err != nil {
			return err
		}
		o.Lines, o.HasBackorder = []detailLine{}, orders.HasBackorder(lines[id])
		for _, l := range lines[id] {
			o.Lines = append(o.Lines, detailLine{l, l.ProductSlug != nil && seen[*l.ProductSlug]})
		}
		payments, err := orders.Payments(ctx, tx, id)
		if err != nil {
			return err
		}
		shipments, err := orders.Fulfillments(ctx, tx, id)
		if err != nil {
			return err
		}
		o.Payments, o.Fulfillments = orEmpty(payments[id]), orEmpty(shipments[id])
		if o.PromotionCode, err = orders.PromotionCode(ctx, tx, promotion); err != nil {
			return err
		}
		if o.CouponCodes, err = orders.CouponCodes(ctx, tx, coupons, promotion); err != nil {
			return err
		}
		o.CouponCodes = orEmpty(o.CouponCodes)
		facts, err := orders.StatusesOf(ctx, tx, orders.Ref{ID: id, State: o.State, Status: status})
		o.StatusFacts = facts[id]
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, o)
}

type licence struct {
	Key           string  `json:"licenseKey"`
	App           string  `json:"appKey"`
	Status        string  `json:"status"`
	Seats         int64   `json:"seats"`
	UpdatesUntil  *string `json:"updatesUntil"`
	ExpiresAt     *string `json:"expiresAt"`
	CreatedAt     string  `json:"createdAt"`
	OrderCode     *string `json:"orderCode"`
	LatestVersion *string `json:"latestVersion"` // newest stable release of the app
}

// Licenses is GET /v1/shop/account/licenses. A licence of an order the account has not proven stays hidden with it.
func (s *Service) Licenses(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	var items []licence
	if err := s.asCustomer(r, st, func(ctx context.Context, tx *tenancy.Tx, c *auth.Customer) error {
		proof, more := auth.OrderProvenanceSQL("o", 3, c)
		items, err = collect(ctx, tx, func(scan func(...any) error) (l licence, err error) {
			var updates, expires *time.Time
			var at time.Time
			err = scan(&l.Key, &l.App, &l.Status, &l.Seats, &updates, &expires, &at, &l.OrderCode)
			l.UpdatesUntil, l.ExpiresAt, l.CreatedAt = jsval.ISOOrNil(updates), jsval.ISOOrNil(expires), jsval.ISO(at)
			return l, err
		}, `SELECT l.license_key, l.app_key, l.status::text, l.seats, l.updates_until, l.expires_at, l.created_at, o.code FROM license l LEFT JOIN "order" o ON o.id = l.order_id
			WHERE l.store_id = $1 AND l.customer_id = $2 AND `+proof+` ORDER BY l.created_at DESC LIMIT 100`, append([]any{st.ID, c.ID}, more...)...)
		if err != nil || len(items) == 0 {
			return err
		}
		apps := make([]string, len(items))
		for i, l := range items {
			apps[i] = l.App
		}
		type release struct{ app, version string }
		releases, err := collect(ctx, tx, func(scan func(...any) error) (r release, err error) { return r, scan(&r.app, &r.version) },
			"SELECT app_key, version FROM app_release WHERE store_id = $1 AND app_key = ANY($2::text[]) AND channel = 'stable' ORDER BY published_at DESC", st.ID, apps)
		latest := map[string]*string{}
		for _, r := range releases {
			if latest[r.app] == nil {
				latest[r.app] = &r.version
			}
		}
		for i := range items {
			items[i].LatestVersion = latest[items[i].App]
		}
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, itemsOut[licence]{items})
}

type exportedOrder struct {
	Code       string  `json:"code"`
	State      string  `json:"state"`
	GrandTotal int64   `json:"grandTotal"`
	PlacedAt   *string `json:"placedAt"`
}

// Export is GET /v1/shop/account/export: the customer's own data in one document.
func (s *Service) Export(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	var out struct {
		ExportedAt string `json:"exportedAt"`
		Profile    struct {
			ID        string  `json:"id"`
			Email     string  `json:"email"`
			FirstName *string `json:"firstName"`
			LastName  *string `json:"lastName"`
			Phone     *string `json:"phone"`
			CreatedAt string  `json:"createdAt"`
		} `json:"profile"`
		Addresses []addressOut    `json:"addresses"`
		Drafts    []draft         `json:"addressDrafts"`
		Orders    []exportedOrder `json:"orders"`
	}
	if err := s.asCustomer(r, st, func(ctx context.Context, tx *tenancy.Tx, c *auth.Customer) (err error) {
		p := &out.Profile
		p.ID, p.Email, p.FirstName, p.LastName, p.Phone = c.ID, c.Email, c.FirstName, c.LastName, c.Phone
		var at time.Time
		if err = tx.QueryRow(ctx, "SELECT created_at FROM customer WHERE store_id = $1 AND id = $2", st.ID, c.ID).Scan(&at); err != nil {
			return err
		}
		p.CreatedAt = jsval.ISO(at)
		if out.Addresses, err = addresses(ctx, tx, c.ID, ""); err != nil {
			return err
		}
		if out.Drafts, err = drafts(ctx, tx, c.ID); err != nil {
			return err
		}
		where, args := owns(tx, c)
		out.Orders, err = collect(ctx, tx, func(scan func(...any) error) (o exportedOrder, err error) {
			var placed *time.Time
			err = scan(&o.Code, &o.State, &o.GrandTotal, &placed)
			o.PlacedAt = jsval.ISOOrNil(placed)
			return o, err
		}, `SELECT o.code, o.state::text, o.grand_total, o.placed_at FROM "order" o WHERE `+where+" ORDER BY o.created_at DESC", args...)
		return err
	}); err != nil {
		return err
	}
	out.ExportedAt = jsval.ISO(time.Now())
	return httpx.WriteJSON(w, http.StatusOK, out)
}
