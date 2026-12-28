package fulfilment

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/orders"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The tabs of the order page. One predicate per tab serves the list and the counts, so a tab's count is always the number
// of rows it shows.

func orderTabs() []string {
	return []string{"tofulfil", "pre", "partial", "unpaid", "shipped", "refunded", "cancelled"}
}

// stateTab reports a tab that the order's state alone decides. Such a tab needs no sums over the store's lines and payments.
func stateTab(tab string) bool { return tab == "refunded" || tab == "cancelled" }

// tabSQL is a tab's predicate over the columns of t in tabSums. state is the state's column: a stateTab can ask the order.
func tabSQL(tab, state string) string {
	paid, live := state+` IN ('Paid', 'PartiallyRefunded')`, state+` <> 'Cancelled'`
	switch tab {
	case "tofulfil":
		return `(` + paid + ` AND open_qty - open_pre > 0)`
	case "pre":
		return `(` + live + ` AND open_pre > 0)`
	case "partial":
		return `(` + paid + ` AND shipped > 0 AND open_qty > 0)`
	case "unpaid":
		return `(` + live + ` AND payment_status IN ('pending', 'authorized', 'balance_due'))`
	case "shipped":
		return `(` + live + ` AND shipped > 0 AND open_qty = 0)`
	case "refunded":
		return `(` + state + ` IN ('Refunded', 'PartiallyRefunded'))`
	case "cancelled":
		return `(` + state + ` = 'Cancelled')`
	}
	panic("fulfilment: unknown tab " + tab)
}

// tabSums defines t: one row per order that matches, with its units and its payment and shipping status, which are
// orders.PaymentStatusWithBalanceSQL and orders.FulfillmentStatusSQL; a test holds them against each other. Each child table is
// summed once per order, not once per row of the page, and not at all for a column that the query does not read. With narrow, the sums leave out orders that no count can include: every tab over
// units is false for a cancelled order, and a refunded one needs no payment to be told from an unpaid one. The payment
// status of a cancelled order means nothing then.
func tabSums(match string, narrow bool) string {
	scope := func(child, states string) string {
		if !narrow {
			return "true"
		}
		return child + `.order_id IN (SELECT "order".id FROM "order" WHERE ` + match + ` AND ` + states + `)`
	}
	const live, open = `"order".state <> 'Cancelled'`, `"order".state NOT IN ('Cancelled', 'Refunded')`
	return `ol AS (
			SELECT ol.order_id, sum(greatest(ol.quantity - ol.fulfilled_qty - ol.cancelled_qty, 0))::int AS open_qty,
				coalesce(sum(greatest(ol.quantity - ol.fulfilled_qty - ol.cancelled_qty, 0)) FILTER (WHERE pv.is_pre_order), 0)::int AS open_pre, sum(ol.fulfilled_qty)::int AS shipped,
				sum(greatest(ol.quantity - ol.cancelled_qty, 0))::int AS units
			FROM order_line ol LEFT JOIN product_variant pv ON pv.id = ol.variant_id WHERE ` + scope("ol", live) + ` GROUP BY ol.order_id),
		pay AS (
			SELECT p.order_id, sum(p.amount) FILTER (WHERE ` + orderstate.UsableTenderSQL("p") + `) AS settled, bool_or(p.state = 'Settled') AS any_settled,
				bool_or(p.state = 'Authorized') AS any_auth, bool_or(p.state IN ('Declined', 'Failed')) AS any_failed, (array_agg(p.state ORDER BY p.created_at DESC))[1] AS latest
			FROM payment p WHERE ` + scope("p", open) + ` GROUP BY p.order_id),
		back AS (
			SELECT r.order_id, sum(r.amount) AS edited FROM refund r WHERE ` + orderstate.CountedEditRefundSQL("r") + ` AND ` + scope("r", open) + ` GROUP BY r.order_id),
		ship AS (
			SELECT f.order_id, bool_or(f.state = 'Delivered') AS arrived, bool_or(f.state NOT IN ('Cancelled', 'Delivered')) AS under_way
			FROM fulfillment f WHERE ` + scope("f", live) + ` GROUP BY f.order_id),
		t AS (
			SELECT "order".id AS id, "order".state AS state, coalesce(ol.open_qty, 0) AS open_qty, coalesce(ol.open_pre, 0) AS open_pre, coalesce(ol.shipped, 0) AS shipped,
				-- The inner CASE reads the large metadata only for a paid order that still owes money.
				CASE WHEN "order".state IN ('Paid', 'PartiallyRefunded') AND ("order".grand_total - coalesce(pay.settled, 0) + coalesce(back.edited, 0)) > 0
						AND CASE WHEN ("order".metadata #> '{vendure,financialReconciliationV1}'::text[]) IS NULL THEN true ELSE false END THEN 'balance_due'
					WHEN "order".state = 'Refunded' THEN 'refunded'
					WHEN "order".state = 'PartiallyRefunded' THEN 'partially_refunded'
					WHEN "order".state = 'Paid' THEN 'paid'
					WHEN "order".state = 'Cancelled' THEN (CASE WHEN pay.any_settled THEN 'paid' WHEN pay.any_auth THEN 'voided' WHEN pay.any_failed THEN 'failed' ELSE 'pending' END)
					ELSE (CASE pay.latest WHEN 'Authorized' THEN 'authorized' WHEN 'Declined' THEN 'failed' WHEN 'Failed' THEN 'failed' ELSE 'pending' END)
				END AS payment_status,
				CASE WHEN coalesce(ol.units, 0) <= 0 THEN 'fulfilled'
					WHEN ol.shipped <= 0 THEN 'unfulfilled'
					WHEN ol.shipped < ol.units THEN 'partially_fulfilled'
					WHEN ship.arrived AND ship.under_way THEN 'partially_delivered'
					WHEN ship.arrived THEN 'delivered'
					ELSE 'fulfilled'
				END AS fulfillment_status
			FROM "order" LEFT JOIN ol ON ol.order_id = "order".id LEFT JOIN pay ON pay.order_id = "order".id LEFT JOIN back ON back.order_id = "order".id LEFT JOIN ship ON ship.order_id = "order".id WHERE ` + match + `)`
}

func yes() reqin.Type { return reqin.Optional(reqin.Enum("true", "false", "1", "0")) }

func calendarDay() reqin.Type {
	return reqin.Optional(reqin.String(reqin.Pattern(`^\d{4}-\d{2}-\d{2}$`), reqin.Refine(func(v any) bool { return isDay(v.(string)) }, "not a calendar date")))
}

func enumOf[T ~string](values []T, more ...string) reqin.Type {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = string(v)
	}
	return reqin.Optional(reqin.Enum(append(out, more...)...))
}

func listQuery() reqin.Type {
	words := reqin.Optional(reqin.String())
	return reqin.Shape(field("state", words), field("q", words), field("preOrder", yes()), field("excludeDemo", reqin.Optional(reqin.Enum("1"))), field("trashed", yes()),
		field("status", enumOf(orders.Statuses(), "active")), field("from", calendarDay()), field("to", calendarDay()), field("paymentStatus", enumOf(orders.PaymentStatuses())),
		field("shippingMethod", reqin.Optional(reqin.String(reqin.Max(120)))), field("fulfillmentStatus", enumOf(orders.FulfillmentStatuses())), field("tab", enumOf(orderTabs())),
		field("sort", reqin.Default(reqin.Enum("-placed", "placed", "-total", "total", "-code", "code"), "-placed")),
		field("page", reqin.Default(reqin.Coerced(reqin.Int(reqin.AtLeast(1))), int64(1))), field("pageSize", reqin.Default(reqin.Coerced(reqin.Int(reqin.AtLeast(1), reqin.AtMost(100))), int64(25))))
}

func listFilter(b *reqin.Object, storeID string) *where {
	q := &where{}
	on := func(name string) bool { v := b.Text(name); return v == "true" || v == "1" }
	q.add(`"order".store_id = ` + q.bind(storeID))
	if on("trashed") {
		q.add(`"order".deleted_at IS NOT NULL`)
	} else {
		q.add(`"order".deleted_at IS NULL`)
	}
	if b.Text("excludeDemo") == "1" {
		q.add(`NOT "order".is_demo`)
	}
	q.inState(b.Text("state"))
	if v := b.Text("status"); v == "active" { // what the owner calls open
		q.add(`"order".status IN ('open', 'completed')`)
	} else if v != "" {
		q.add(`"order".status = ` + q.bind(v))
	}
	if v := b.Text("from"); v != "" {
		q.add(effectiveDate + " >= " + q.bind(v+"T00:00:00Z") + "::text::timestamptz")
	}
	if v := b.Text("to"); v != "" {
		q.add(effectiveDate + " < " + q.bind(v+"T00:00:00Z") + "::text::timestamptz + interval '1 day'")
	}
	var sums []string // over the columns of t in tabSums
	if v := b.Text("paymentStatus"); v != "" {
		sums = append(sums, "payment_status = "+q.bind(v))
	}
	if v := b.Text("shippingMethod"); v == "__none__" {
		q.add(`"order".shipping_method_code IS NULL`)
	} else if v != "" {
		q.add(`"order".shipping_method_code = ` + q.bind(v))
	}
	if v := b.Text("fulfillmentStatus"); v != "" {
		sums = append(sums, "fulfillment_status = "+q.bind(v))
	}
	if on("preOrder") {
		q.add(`"order".is_pre_order`)
	}
	if v := b.Text("tab"); stateTab(v) {
		q.add(tabSQL(v, `"order".state`))
	} else if v != "" {
		sums = append(sums, tabSQL(v, "state"))
	}
	if q.summed = len(sums) > 0; q.summed {
		q.add(`"order".id IN (WITH ` + tabSums(`"order".store_id = $1`, false) + ` SELECT id FROM t WHERE ` + strings.Join(sums, " AND ") + `)`)
	}
	if v := b.Text("q"); v != "" {
		q.add(searchSQL(q.bind("%"+v+"%") + "::text"))
	}
	return q
}

type listedOrder struct {
	Code               string  `json:"code"`
	State              string  `json:"state"`
	Status             string  `json:"status"`
	PaymentStatus      string  `json:"paymentStatus"`
	ShippingMethodName *string `json:"shippingMethodName"`
	FulfillmentStatus  string  `json:"fulfillmentStatus"`
	IsPreOrder         bool    `json:"isPreOrder"`
	GrandTotal         int64   `json:"grandTotal"`
	Currency           string  `json:"currency"`
	PlacedAt           *string `json:"placedAt"`
	CreatedAt          string  `json:"createdAt"`
	HasBackorder       bool    `json:"hasBackorder"`
	Email              *string `json:"email"`
	CustomerName       *string `json:"customerName"`
	FirstName          *string `json:"firstName"`
	LastName           *string `json:"lastName"`
	OpenQty            int64   `json:"openQty"`
	OpenPreOrderQty    int64   `json:"openPreOrderQty"`
	ShippedQty         int64   `json:"shippedQty"`
	RemovedQty         int64   `json:"removedQty"`
}

// List is GET /v1/admin/orders.
func (s *Service) List(w http.ResponseWriter, r *http.Request) error {
	b, err := reqin.Query(r, listQuery())
	if err != nil {
		return reqin.AdminError(err)
	}
	_, st, err := s.staff(r, read, "")
	if err != nil {
		return err
	}
	out := struct {
		Items    []listedOrder `json:"items"`
		Total    int64         `json:"total"`
		Page     int64         `json:"page"`
		PageSize int64         `json:"pageSize"`
	}{Items: []listedOrder{}, Page: b.Int("page"), PageSize: b.Int("pageSize")}
	q := listFilter(b, st.StoreID)
	filter, args := q.sql(), len(q.args)
	// A filter over sums reads the whole store once. The matches are counted in that same pass, not in a second one.
	total := "0"
	if q.summed {
		total = "count(*) OVER ()"
	}
	sum := func(units, more string) string {
		return `(SELECT coalesce(sum(` + units + `), 0)::int FROM order_line ol ` + more + `)`
	}
	const ofOrder, open = `WHERE ol.order_id = "order".id`, `greatest(ol.quantity - ol.fulfilled_qty - ol.cancelled_qty, 0)`
	// The customer matters to the matches only for a search.
	from := `"order"`
	if b.Text("q") != "" {
		from += ` LEFT JOIN customer cust ON cust.id = "order".customer_id`
	}
	// The page's orders come first, by id alone: in one query PostgreSQL works out every column for the orders before the page too,
	// and far back in a large store that takes minutes.
	inOrder := ` ORDER BY ` + map[string]string{"-placed": effectiveDate + ` DESC`, "placed": effectiveDate, "-total": `"order".grand_total DESC`, "total": `"order".grand_total`,
		"-code": `"order".code DESC`, "code": `"order".code`}[b.Text("sort")] + `, "order".id DESC`
	page := `WITH page AS MATERIALIZED (SELECT "order".id, ` + total + ` AS total FROM ` + from + ` WHERE ` + filter + inOrder +
		` LIMIT ` + q.bind(out.PageSize) + ` OFFSET ` + q.bind((out.Page-1)*out.PageSize) + `) ` + strings.Join([]string{`SELECT "order".code`, `"order".state::text`, `"order".status`, orders.PaymentStatusWithBalanceColumnSQL(), `"order".shipping_method_name`, orders.FulfillmentStatusSQL(),
		`"order".is_pre_order`, `"order".grand_total`, `"order".currency`, `"order".placed_at`, `"order".created_at`,
		`EXISTS (SELECT 1 FROM order_line ol WHERE ol.order_id = "order".id AND ol.metadata->>'backorder' = 'true')`, contactEmailSQL, contactNameSQL, `cust.first_name`, `cust.last_name`,
		sum(open, ofOrder), sum(open, `JOIN product_variant pv ON pv.id = ol.variant_id `+ofOrder+` AND pv.is_pre_order`), sum("ol.fulfilled_qty", ofOrder), sum("ol.cancelled_qty", ofOrder), "page.total"}, ", ") +
		` FROM page JOIN "order" ON "order".id = page.id LEFT JOIN customer cust ON cust.id = "order".customer_id` + inOrder
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, page, q.args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var o listedOrder
			var placed *time.Time
			var created time.Time
			if err := rows.Scan(&o.Code, &o.State, &o.Status, &o.PaymentStatus, &o.ShippingMethodName, &o.FulfillmentStatus, &o.IsPreOrder, &o.GrandTotal, &o.Currency, &placed, &created, &o.HasBackorder,
				&o.Email, &o.CustomerName, &o.FirstName, &o.LastName, &o.OpenQty, &o.OpenPreOrderQty, &o.ShippedQty, &o.RemovedQty, &out.Total); err != nil {
				return err
			}
			o.PlacedAt, o.CreatedAt = isoOrNil(placed), iso(created)
			out.Items = append(out.Items, o)
		}
		if err := rows.Err(); err != nil || q.summed && len(out.Items) > 0 {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM `+from+` WHERE `+filter, q.args[:args]...).Scan(&out.Total)
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

func isoOrNil(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := iso(*t)
	return &s
}

// TabCounts is GET /v1/admin/orders/tab-counts, one pass over the store's orders.
func (s *Service) TabCounts(w http.ResponseWriter, r *http.Request) error {
	b, err := reqin.Query(r, reqin.Shape(field("excludeDemo", reqin.Optional(reqin.Enum("1")))))
	if err != nil {
		return reqin.AdminError(err)
	}
	_, st, err := s.staff(r, read, "")
	if err != nil {
		return err
	}
	match := `"order".store_id = $1 AND "order".deleted_at IS NULL`
	if b.Text("excludeDemo") == "1" {
		match += ` AND NOT "order".is_demo`
	}
	var out struct {
		ToFulfil  int64 `json:"tofulfil"`
		Pre       int64 `json:"pre"`
		Partial   int64 `json:"partial"`
		Unpaid    int64 `json:"unpaid"`
		Shipped   int64 `json:"shipped"`
		Refunded  int64 `json:"refunded"`
		Cancelled int64 `json:"cancelled"`
		All       int64 `json:"all"`
	}
	var counts []string
	for _, tab := range orderTabs() {
		counts = append(counts, "count(*) FILTER (WHERE "+tabSQL(tab, "state")+")")
	}
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "WITH "+tabSums(match, true)+" SELECT "+strings.Join(counts, ", ")+", count(*) FROM t", tx.StoreID()).
			Scan(&out.ToFulfil, &out.Pre, &out.Partial, &out.Unpaid, &out.Shipped, &out.Refunded, &out.Cancelled, &out.All)
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

// AddNote is POST /v1/admin/orders/{code}/notes. A note is an entry of the order's timeline, which only staff see.
func (s *Service) AddNote(w http.ResponseWriter, r *http.Request) error {
	b, err := body(r, reqin.Shape(field("note", reqin.String(reqin.Trim(), reqin.Min(1), reqin.Max(2000)))))
	if err != nil {
		return err
	}
	admin, st, err := s.staff(r, write, "")
	if err != nil {
		return err
	}
	out := struct {
		ID string `json:"id"`
	}{newID()}
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		var orderID string
		err := tx.QueryRow(ctx, `SELECT id::text FROM "order" WHERE code = $1 AND store_id = $2 LIMIT 1`, pathValue(r, "code"), tx.StoreID()).Scan(&orderID)
		if tenancy.NoRows(err) {
			return fault(http.StatusNotFound, "order not found")
		}
		if err != nil {
			return err
		}
		return record(ctx, tx, audit{row: out.ID, actor: admin.Email, entity: "order", id: orderID, action: "note", data: struct {
			Note string `json:"note"`
		}{b.Text("note")}})
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}
