package affiliate

import (
	"context"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/affiliate/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type order struct {
	code, state                                    string
	subtotal, discount, refunded, basis, itemCount int64
	placed                                         *time.Time
	created                                        time.Time
}

func (o *order) at() string {
	if o.placed != nil {
		return jsval.ISO(*o.placed)
	}
	return jsval.ISO(o.created)
}

// ordersOf lists the orders that earn, newest first.
func ordersOf(ctx context.Context, tx *tenancy.Tx, promotion string) ([]order, error) {
	return scan(ctx, tx, func(o *order) []any {
		return []any{&o.code, &o.state, &o.subtotal, &o.discount, &o.refunded, &o.basis, &o.itemCount, &o.placed, &o.created}
	}, `select o.code, o.state::text, o.subtotal, o.discount_total, `+refunded+`::bigint, `+basis+`::bigint,
		coalesce((select sum(l.quantity - l.edit_removed_qty) from order_line l where l.order_id = o.id), 0)::int, o.placed_at, o.created_at
		from "order" o where o.promotion_id = $1 and `+counted+` order by `+placed+` desc, o.id desc limit $2`, promotion, maxOrders)
}

type payout struct {
	cents      int64
	from       *time.Time
	to, at     time.Time
	ref, notes *string
}

func payoutsOf(ctx context.Context, tx *tenancy.Tx, promotion string) ([]payout, error) {
	return scan(ctx, tx, func(p *payout) []any { return []any{&p.cents, &p.from, &p.to, &p.at, &p.ref, &p.notes} },
		"select amount_cents, period_start_at, period_end_at, settled_at, tx_ref, notes from affiliate_settle where promotion_id = $1 order by settled_at desc, id desc", promotion)
}

func (p *payout) fields(amount string, value any) obj {
	return obj{kv(amount, value), kv("periodStartAt", jsval.ISOOrNil(p.from)), kv("periodEndAt", jsval.ISO(p.to)), kv("settledAt", jsval.ISO(p.at)), kv("txRef", p.ref)}
}

type seller struct {
	Name    string `json:"name"`
	SKU     string `json:"sku"`
	QtySold int64  `json:"qtySold"`
	Revenue int64  `json:"revenue"`

	product *string
}

// topSellers is the three SKUs that sold most. Revenue is after discounts, like everything else here.
func topSellers(ctx context.Context, tx *tenancy.Tx, promotion string) ([]seller, error) {
	list, err := scan(ctx, tx, func(p *seller) []any { return []any{&p.SKU, &p.product, &p.Name, &p.QtySold, &p.Revenue} },
		`select l.variant_sku, max(l.product_name), max(l.variant_name), sum(l.quantity - l.edit_removed_qty)::int, sum(l.line_subtotal - l.line_discount)::bigint
		from order_line l join "order" o on o.id = l.order_id where o.promotion_id = $1 and `+counted+` group by l.variant_sku order by sum(l.quantity - l.edit_removed_qty) desc, l.variant_sku limit 3`, promotion)
	for i := range list {
		list[i].Name = mail.LineLabel(list[i].product, list[i].Name)
	}
	return list, err
}

// Detail is GET /v1/admin/affiliates/{id}.
func (s *Service) Detail(w http.ResponseWriter, r *http.Request) error {
	id, err := reqin.Param(r, "id", reqin.String())
	if err != nil {
		return reqin.AdminError(err)
	}
	_, st, err := s.admit(r)
	if err != nil {
		return err
	}
	var out obj
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		a, err := find(ctx, tx, "a.id = $1", id)
		if err != nil {
			return err
		}
		if a == nil {
			return errUnknown
		}
		sums, err := amountsOf(ctx, tx, a.promotion)
		if err != nil {
			return err
		}
		orders, err := ordersOf(ctx, tx, a.promotion)
		if err != nil {
			return err
		}
		payouts, err := payoutsOf(ctx, tx, a.promotion)
		if err != nil {
			return err
		}
		top, err := topSellers(ctx, tx, a.promotion)
		if err != nil {
			return err
		}
		rows, settled := make([]obj, len(orders)), make([]obj, len(payouts))
		for i, o := range orders {
			rows[i] = obj{kv("code", o.code), kv("state", o.state), kv("subtotal", o.subtotal), kv("discountTotal", o.discount), kv("refundedMerchandise", o.refunded), kv("basis", o.basis),
				kv("commission", commissionOf(o.basis)), kv("placedAt", jsval.ISOOrNil(o.placed)), kv("createdAt", jsval.ISO(o.created))}
		}
		for i, p := range payouts {
			settled[i] = append(p.fields("amountCents", p.cents), kv("notes", p.notes))
		}
		head := obj{kv("id", a.id), kv("email", a.email), kv("code", a.code), kv("status", a.status()), kv("accessToken", a.token), kv("commissionPct", percent)}
		for _, f := range sums.fields() {
			if f.Key == "orders" { // the list takes the place of the count, where the count stood
				f.Value = rows
			}
			head = append(head, f)
		}
		out = append(head, kv("topSellers", top), kv("settlements", settled))
		return nil
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

func realDay(s string) bool {
	_, err := time.Parse(time.DateOnly, s)
	return err == nil
}

// Stats is GET /v1/admin/affiliates/{id}/stats. from and to are whole UTC days, both included.
func (s *Service) Stats(w http.ResponseWriter, r *http.Request) error {
	text := reqin.Optional(reqin.String())
	q, err := reqin.Query(r, reqin.Shape(field("from", text), field("to", text)))
	if err != nil {
		return reqin.AdminError(err)
	}
	id, err := reqin.Param(r, "id", reqin.String(reqin.UUID()))
	if err != nil {
		return reqin.AdminError(err)
	}
	_, st, err := s.admit(r)
	if err != nil {
		return err
	}
	from, to := q.Ptr("from"), q.Ptr("to")
	switch {
	case from != nil && !realDay(*from):
		return refuse(http.StatusBadRequest, "from must be a real date (YYYY-MM-DD)")
	case to != nil && !realDay(*to):
		return refuse(http.StatusBadRequest, "to must be a real date (YYYY-MM-DD)")
	case from != nil && to != nil && *from > *to:
		return refuse(http.StatusBadRequest, "from must not be after to")
	}
	type row struct {
		SKU        string `json:"sku"`
		Name       string `json:"name"`
		Units      int64  `json:"units"`
		Orders     int64  `json:"orders"`
		Revenue    int64  `json:"revenue"`
		Commission int64  `json:"commission"`
	}
	var skus []row
	var orders, units, revenue, earned int64
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		a, err := find(ctx, tx, "a.id = $1", id)
		if err != nil {
			return err
		}
		if a == nil {
			return errUnknown
		}
		const where = " where o.promotion_id = $1 and " + counted + " and ($2::text is null or " + placed + " >= ($2::text || 'T00:00:00Z')::timestamptz) and ($3::text is null or " + placed +
			" < ($3::text || 'T00:00:00Z')::timestamptz + interval '1 day')"
		if skus, err = scan(ctx, tx, func(r *row) []any { return []any{&r.SKU, &r.Name, &r.Units, &r.Orders, &r.Revenue} },
			`select l.variant_sku, max(l.variant_name), sum(l.quantity - l.edit_removed_qty)::int, count(distinct l.order_id)::int, sum(l.line_subtotal - l.line_discount)::bigint
			from order_line l join "order" o on o.id = l.order_id`+where+` group by l.variant_sku order by sum(l.line_subtotal - l.line_discount) desc, l.variant_sku`, a.promotion, from, to); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select count(*), coalesce(sum(b.basis), 0)::bigint, coalesce(sum(b.commission), 0)::bigint from (select `+basis+` as basis, `+commission+` as commission from "order" o`+where+`) b`,
			a.promotion, from, to).Scan(&orders, &revenue, &earned)
	}); err != nil {
		return err
	}
	for i := range skus {
		units += skus[i].Units
		skus[i].Commission = commissionOf(skus[i].Revenue)
	}
	return httpx.WriteJSON(w, http.StatusOK, obj{kv("range", obj{kv("from", from), kv("to", to)}), kv("totals", obj{kv("orders", orders), kv("units", units), kv("revenue", revenue), kv("commission", earned)}),
		kv("bySku", skus), kv("commissionPct", percent)})
}

var errLink = refuse(http.StatusNotFound, "invalid affiliate link")

// Dashboard is GET /v1/shop/affiliate, the affiliate's own page. Whoever has the token sees it; order codes show their last
// four characters only.
func (s *Service) Dashboard(w http.ResponseWriter, r *http.Request) error {
	q, err := reqin.Query(r, reqin.Shape(field("t", reqin.String())))
	if err != nil {
		return reqin.Answer(w, err)
	}
	wait, err := s.Limiter.Backend().Consume(r.Context(), "aff-stats", s.ClientIP(r), time.Minute, 30)
	if err != nil {
		return err
	}
	if wait > 0 {
		e := httpx.NewError(http.StatusTooManyRequests, "RATE_LIMITED", "Too many requests. Try again in a minute.")
		e.RetryAfter = time.Duration(wait) * time.Second
		return e
	}
	slug := s.DefaultSlug
	if h := r.Header.Values("X-Store-Slug"); len(h) > 0 {
		slug = h[0]
	}
	st, err := s.StoreBySlug(r.Context(), slug)
	if err != nil {
		return err
	}
	token := q.Text("t")
	if jsnum.Len(token) < minToken {
		return errLink
	}
	var out obj
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		a, err := find(ctx, tx, "a.access_token = $1", token)
		if err != nil {
			return err
		}
		if a == nil {
			return errLink
		}
		sums, err := amountsOf(ctx, tx, a.promotion)
		if err != nil {
			return err
		}
		orders, err := ordersOf(ctx, tx, a.promotion)
		if err != nil {
			return err
		}
		payouts, err := payoutsOf(ctx, tx, a.promotion)
		if err != nil {
			return err
		}
		top, err := topSellers(ctx, tx, a.promotion)
		if err != nil {
			return err
		}
		rows, products, settles := make([]obj, len(orders)), make([]obj, len(top)), make([]obj, len(payouts))
		var first, last any
		for i, o := range orders {
			rows[i] = obj{kv("redactedCode", jsval.Upper(tail(o.code, 4))), kv("placedAt", o.at()), kv("itemCount", o.itemCount), kv("subtotalUsd", dollars(o.basis)),
				kv("commissionUsd", dollars(commissionOf(o.basis))), kv("state", o.state)}
		}
		if n := len(orders); n > 0 {
			first, last = orders[n-1].at(), orders[0].at()
		}
		for i, p := range top {
			products[i] = obj{kv("name", p.Name), kv("sku", p.SKU), kv("qtySold", p.QtySold), kv("revenueUsd", dollars(p.Revenue))}
		}
		for i, p := range payouts {
			settles[i] = p.fields("amountUsd", dollars(p.cents))
		}
		out = obj{kv("success", true), kv("email", a.email), kv("couponCode", a.code), kv("rate", percent/100.0), kv("currency", st.Currency),
			kv("totals", obj{kv("earnedUsd", dollars(sums.earned)), kv("paidUsd", dollars(sums.settled)), kv("owedUsd", dollars(sums.earned-sums.settled)), kv("orderCount", sums.orders),
				kv("rangeStart", first), kv("rangeEnd", last)}), kv("orders", rows), kv("topProducts", products), kv("settles", settles)}
		return nil
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

func tail(s string, n int) string {
	r := []rune(s)
	return string(r[max(0, len(r)-n):])
}
