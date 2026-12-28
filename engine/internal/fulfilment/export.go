package fulfilment

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/fulfilment/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/fulfilment/sheet"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/orders"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// exportCap is the most rows one export returns.
const exportCap = 50_000

// exportRow is one order, or one line of an order.
type exportRow struct {
	code, state, status, paymentStatus, fulfillmentStatus, currency string
	date                                                            time.Time
	email, name, phone, tracking, shipmentState, method             *string
	shippingName, shippingCode, coupon                              *string
	preOrder                                                        bool
	subtotal, discount, shipping, tax, total                        int64
	shipTo                                                          [8]*string // name, line 1 and 2, city, region, postcode, country, telephone
	sku, item, product                                              *string
	quantity, unit, lineTotal, lineDiscount                         *int64
	dateKey                                                         string // the effective date with its microseconds
	lineKey                                                         *string
}

type exportColumn struct {
	key, label, group string
	lineOnly          bool
	cell              func(r *exportRow) sheet.Cell
}

func words(get func(r *exportRow) *string) func(*exportRow) sheet.Cell {
	return func(r *exportRow) sheet.Cell { return sheet.Text(text(get(r))) }
}

func cents(get func(r *exportRow) *int64) func(*exportRow) sheet.Cell {
	return func(r *exportRow) sheet.Cell {
		if v := get(r); v != nil {
			return sheet.Money(*v)
		}
		return sheet.Money(0)
	}
}

// exportColumns is every column, in the order the page lists them.
func exportColumns() []exportColumn {
	const (
		order, customer, status, amounts, freight, item = "Order", "Customer", "Status", "Money", "Shipping", "Line item"
	)
	to := func(i int) func(*exportRow) sheet.Cell {
		return words(func(r *exportRow) *string { return r.shipTo[i] })
	}
	return []exportColumn{
		{"code", "Order", order, false, func(r *exportRow) sheet.Cell { return sheet.Text(r.code) }},
		{"date", "Date", order, false, func(r *exportRow) sheet.Cell { return sheet.Text(iso(r.date)[:10]) }},
		{"email", "Email", customer, false, words(func(r *exportRow) *string { return r.email })},
		{"customerName", "Customer name", customer, false, words(func(r *exportRow) *string { return r.name })},
		{"customerPhone", "Customer phone", customer, false, words(func(r *exportRow) *string { return r.phone })},
		{"state", "Internal state", status, false, func(r *exportRow) sheet.Cell { return sheet.Text(r.state) }},
		{"paymentStatus", "Payment status", status, false, func(r *exportRow) sheet.Cell { return sheet.Text(r.paymentStatus) }},
		{"fulfillmentStatus", "Fulfillment status", status, false, func(r *exportRow) sheet.Cell { return sheet.Text(r.fulfillmentStatus) }},
		{"orderStatus", "Order status", status, false, func(r *exportRow) sheet.Cell { return sheet.Text(r.status) }},
		{"preOrder", "Pre-order", order, false, func(r *exportRow) sheet.Cell {
			if r.preOrder {
				return sheet.Text("yes")
			}
			return sheet.Text("")
		}},
		{"fulfillment", "Latest fulfillment state", status, false, words(func(r *exportRow) *string { return r.shipmentState })},
		{"tracking", "Tracking", freight, false, words(func(r *exportRow) *string { return r.tracking })},
		{"paymentMethod", "Payment method", order, false, words(func(r *exportRow) *string { return r.method })},
		{"shippingMethod", "Shipping method", freight, false, words(func(r *exportRow) *string {
			if r.shippingName != nil {
				return r.shippingName
			}
			return r.shippingCode
		})},
		{"coupon", "Coupon", order, false, words(func(r *exportRow) *string { return r.coupon })},
		{"subtotal", "Subtotal", amounts, false, cents(func(r *exportRow) *int64 { return &r.subtotal })},
		{"discount", "Discount", amounts, false, cents(func(r *exportRow) *int64 { return &r.discount })},
		{"shipping", "Shipping", amounts, false, cents(func(r *exportRow) *int64 { return &r.shipping })},
		{"tax", "Tax", amounts, false, cents(func(r *exportRow) *int64 { return &r.tax })},
		{"total", "Total", amounts, false, cents(func(r *exportRow) *int64 { return &r.total })},
		{"currency", "Currency", amounts, false, func(r *exportRow) sheet.Cell { return sheet.Text(r.currency) }},
		{"shipName", "Ship to name", freight, false, to(0)},
		{"shipLine1", "Ship to address 1", freight, false, to(1)},
		{"shipLine2", "Ship to address 2", freight, false, to(2)},
		{"shipCity", "Ship to city", freight, false, to(3)},
		{"shipRegion", "Ship to state/region", freight, false, to(4)},
		{"shipPostal", "Ship to postal code", freight, false, to(5)},
		{"country", "Ship to country", freight, false, to(6)},
		{"phone", "Ship to phone", freight, false, to(7)},
		{"sku", "SKU", item, true, words(func(r *exportRow) *string { return r.sku })},
		{"item", "Item", item, true, func(r *exportRow) sheet.Cell {
			if r.item == nil {
				return sheet.Text("")
			}
			return sheet.Text(mail.LineLabel(r.product, *r.item))
		}},
		{"quantity", "Quantity", item, true, func(r *exportRow) sheet.Cell {
			if r.quantity == nil {
				return sheet.Number(0)
			}
			return sheet.Number(*r.quantity)
		}},
		{"unitPrice", "Unit price", item, true, cents(func(r *exportRow) *int64 { return r.unit })},
		{"lineDiscount", "Line discount", item, true, cents(func(r *exportRow) *int64 { return r.lineDiscount })},
		{"lineTotal", "Line total", item, true, cents(func(r *exportRow) *int64 { return r.lineTotal })},
	}
}

func defaultColumns() []string {
	return []string{"code", "date", "email", "state", "preOrder", "fulfillment", "tracking", "subtotal", "discount", "shipping", "tax", "total", "currency"}
}

func defaultLineColumns() []string {
	return []string{"sku", "item", "quantity", "unitPrice", "lineTotal"}
}

// chosenColumns are the known ones among those asked for, in the order asked for, else the default set. An export by line
// always says which line it is.
func chosenColumns(list string, byLine bool) (out []exportColumn) {
	all := exportColumns()
	add := func(keys []string) {
		for _, k := range keys {
			same := func(c exportColumn) bool { return c.key == k }
			if i := slices.IndexFunc(all, same); i >= 0 && !slices.ContainsFunc(out, same) && (byLine || !all[i].lineOnly) {
				out = append(out, all[i])
			}
		}
	}
	add(listOf(list))
	if len(out) == 0 {
		add(defaultColumns())
	}
	if byLine && !slices.ContainsFunc(out, func(c exportColumn) bool { return c.lineOnly }) {
		add(defaultLineColumns())
	}
	return out
}

func listOf(s string) (out []string) {
	for v := range strings.SplitSeq(s, ",") {
		if v = jsnum.Trim(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// params reads the query of a download: a name's first value, "" when it is absent.
type params shopreq.Query

func (p params) get(name string) string {
	if v := p[name]; len(v) > 0 {
		return v[0]
	}
	return ""
}

func (p params) trimmed(name string) string { return jsnum.Trim(p.get(name)) }
func (p params) flag(name string) bool      { v := p.get(name); return v == "1" || v == "true" }

var dayShape = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)

// isDay reports whether a day of this shape exists. Neither 30 February nor the year 0 does.
func isDay(v string) bool {
	t, err := time.Parse(time.DateOnly, v)
	return err == nil && t.Year() > 0
}

// day is the day a parameter names. A value of another shape counts as absent; a day that does not exist is refused.
func (p params) day(name string) (string, error) {
	v := p.get(name)
	if !dayShape.MatchString(v) {
		return "", nil
	}
	if !isDay(v) {
		e := httpx.NewError(http.StatusBadRequest, "INVALID_DATE", name+" is not a calendar date")
		e.Param = name
		return "", e
	}
	return v, nil
}

func oneOf[T ~string](v string, allowed ...T) string {
	if slices.Contains(allowed, T(v)) {
		return v
	}
	return ""
}

// where collects conditions and their values. The conditions are this package's own text; what a request says is bound.
type where struct {
	parts  []string
	args   []any
	summed bool // a part sums the lines, payments and shipments of the whole store
}

func (q *where) bind(v any) string {
	q.args = append(q.args, v)
	return "$" + strconv.Itoa(len(q.args))
}

func (q *where) add(sql string) { q.parts = append(q.parts, sql) }

// inState is the state filter. It is free text: a word that names no state matches no order.
func (q *where) inState(state string) {
	if state == "" {
		return
	}
	if _, err := orderstate.Parse(state); err != nil {
		q.add("false")
		return
	}
	q.add(`"order".state = ` + q.bind(state) + "::text::order_state")
}

func (q *where) sql() string { return strings.Join(q.parts, " AND ") }

const effectiveDate = `coalesce("order".placed_at, "order".created_at)`

func exportFilter(p params, storeID string) (*where, error) {
	q := &where{}
	q.add(`"order".store_id = ` + q.bind(storeID))
	if p.flag("trashed") {
		q.add(`"order".deleted_at IS NOT NULL`)
	} else {
		q.add(`"order".deleted_at IS NULL`)
	}
	if p.flag("excludeDemo") {
		q.add(`NOT "order".is_demo`)
	}
	from, err := p.day("from")
	if err != nil {
		return nil, err
	}
	to, err := p.day("to")
	if err != nil {
		return nil, err
	}
	if from != "" {
		q.add(effectiveDate + " >= " + q.bind(from+"T00:00:00Z") + "::text::timestamptz")
	}
	if to != "" {
		q.add(effectiveDate + " < " + q.bind(to+"T00:00:00Z") + "::text::timestamptz + interval '1 day'")
	}
	if from == "" && to == "" {
		days := 365.0
		if v, ok := jsnum.Number(p.get("days")); ok && v != 0 {
			days = min(3650, max(1, v))
		}
		q.add(effectiveDate + " >= now() - (" + q.bind(jsval.Number(days)) + "::text || ' days')::interval")
	}
	q.inState(p.get("state"))
	if v := p.get("status"); v == "active" { // what the owner calls open
		q.add(`"order".status IN ('open', 'completed')`)
	} else if v = oneOf(v, orders.Statuses()...); v != "" {
		q.add(`"order".status = ` + q.bind(v))
	}
	if v := oneOf(p.get("paymentStatus"), append(orders.PaymentStatuses(), "balance_due")...); v != "" {
		q.add(orders.PaymentStatusWithBalanceSQL() + " = " + q.bind(v))
	}
	if v := oneOf(p.get("fulfillmentStatus"), orders.FulfillmentStatuses()...); v != "" {
		q.add(orders.FulfillmentStatusSQL() + " = " + q.bind(v))
	}
	if p.flag("preOrder") {
		q.add(`"order".is_pre_order`)
	}
	if v := p.trimmed("paymentMethod"); v != "" {
		q.add(`EXISTS (SELECT 1 FROM payment pm WHERE pm.order_id = "order".id AND lower(pm.method) = ` + q.bind(jsnum.Lower(v)) + ")")
	}
	if v := p.trimmed("shippingMethod"); v == "__none__" {
		q.add(`"order".shipping_method_code IS NULL`)
	} else if v != "" {
		q.add(`"order".shipping_method_code = ` + q.bind(v))
	}
	if v := jsval.Upper(p.trimmed("country")); v != "" {
		q.add(`upper("order".shipping_address->>'country') = ` + q.bind(v))
	}
	if v := p.trimmed("coupon"); v != "" {
		q.add(`lower(promo.code) = ` + q.bind(jsnum.Lower(v)))
	}
	if v := p.trimmed("q"); v != "" {
		q.add(searchSQL(q.bind("%"+v+"%") + "::text"))
	}
	return q, nil
}

// exportPage reads up to limit rows after the last row of the page before.
func (s *Service) exportPage(ctx context.Context, storeID string, p params, byLine bool, limit int, after *exportRow) (out []*exportRow, err error) {
	q, err := exportFilter(p, storeID)
	if err != nil {
		return nil, err
	}
	line, join, order := "NULL::text, NULL::text, NULL::text, NULL::text, NULL::int, NULL::int, NULL::int, NULL::int", "", ""
	if byLine {
		line = "ol.id::text, ol.variant_sku, ol.variant_name, ol.product_name, ol.quantity - ol.edit_removed_qty, ol.unit_price, ol.line_total, ol.line_discount"
		join, order = ` JOIN order_line ol ON ol.order_id = "order".id`, ", ol.id"
	}
	if after != nil {
		date, code := q.bind(after.dateKey)+"::text::timestamptz", q.bind(after.code)
		same := `"order".code > ` + code
		if after.lineKey != nil {
			same = `("order".code > ` + code + ` OR ("order".code = ` + code + ` AND ol.id > ` + q.bind(*after.lineKey) + `::text::uuid))`
		}
		q.add(`(` + effectiveDate + ` < ` + date + ` OR (` + effectiveDate + ` = ` + date + ` AND ` + same + `))`)
	}
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, `SELECT "order".code, `+effectiveDate+`, `+contactEmailSQL+`, `+contactNameSQL+`, `+contactPhoneSQL+`, "order".state::text, "order".status,
			`+orders.PaymentStatusWithBalanceSQL()+`, `+orders.FulfillmentStatusSQL()+`, "order".is_pre_order,
			(SELECT f.tracking_code FROM fulfillment f WHERE f.order_id = "order".id ORDER BY f.created_at DESC LIMIT 1),
			(SELECT f.state::text FROM fulfillment f WHERE f.order_id = "order".id ORDER BY f.created_at DESC LIMIT 1),
			"order".subtotal, "order".discount_total, "order".shipping_total, "order".tax_total, "order".grand_total, "order".currency,
			(SELECT pm.method FROM payment pm WHERE pm.order_id = "order".id ORDER BY (pm.state = 'Settled') DESC, pm.created_at DESC LIMIT 1),
			"order".shipping_method_name, "order".shipping_method_code, promo.code,
			"order".shipping_address->>'fullName', "order".shipping_address->>'line1', "order".shipping_address->>'line2', "order".shipping_address->>'city', "order".shipping_address->>'province',
			"order".shipping_address->>'postalCode', "order".shipping_address->>'country', "order".shipping_address->>'phone', `+effectiveDate+`::text, `+line+`
			FROM "order" LEFT JOIN customer cust ON cust.id = "order".customer_id LEFT JOIN promotion promo ON promo.id = "order".promotion_id`+join+`
			WHERE `+q.sql()+` ORDER BY `+effectiveDate+` DESC, "order".code`+order+` LIMIT `+q.bind(limit), q.args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, to := &exportRow{}, [8]any{}
			for i := range r.shipTo {
				to[i] = &r.shipTo[i]
			}
			into := append([]any{&r.code, &r.date, &r.email, &r.name, &r.phone, &r.state, &r.status, &r.paymentStatus, &r.fulfillmentStatus, &r.preOrder, &r.tracking, &r.shipmentState,
				&r.subtotal, &r.discount, &r.shipping, &r.tax, &r.total, &r.currency, &r.method, &r.shippingName, &r.shippingCode, &r.coupon}, to[:]...)
			if err := rows.Scan(append(into, &r.dateKey, &r.lineKey, &r.sku, &r.item, &r.product, &r.quantity, &r.unit, &r.lineTotal, &r.lineDiscount)...); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// ExportColumns is GET /v1/admin/export/orders/columns.
func (s *Service) ExportColumns(w http.ResponseWriter, r *http.Request) error {
	if _, _, err := s.staff(r, read, ""); err != nil {
		return err
	}
	type column struct {
		Key      string `json:"key"`
		Label    string `json:"label"`
		Group    string `json:"group"`
		LineOnly bool   `json:"lineOnly"`
	}
	list := []column{}
	for _, c := range exportColumns() {
		list = append(list, column{c.key, c.label, c.group, c.lineOnly})
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		Columns      []column `json:"columns"`
		Defaults     []string `json:"defaults"`
		LineDefaults []string `json:"lineDefaults"`
		Cap          int      `json:"cap"`
	}{list, defaultColumns(), defaultLineColumns(), exportCap})
}

// ExportCSV is GET /v1/admin/export/orders.
func (s *Service) ExportCSV(w http.ResponseWriter, r *http.Request) error {
	_, st, err := s.staff(r, read, "")
	if err != nil {
		return err
	}
	p := params(shopreq.ReadQuery(r))
	byLine := p.get("rows") == "line"
	columns := chosenColumns(p.get("columns"), byLine)
	rows, err := s.exportPage(r.Context(), st.StoreID, p, byLine, exportCap, nil)
	if err != nil {
		return err
	}
	var out strings.Builder
	for i, c := range columns {
		if i > 0 {
			out.WriteByte(',')
		}
		out.WriteString(c.key)
	}
	for _, row := range rows {
		out.WriteByte('\n')
		for i, c := range columns {
			if i > 0 {
				out.WriteByte(',')
			}
			out.WriteString(sheet.CSV(c.cell(row).CSV(), "\",\n"))
		}
	}
	capped := "0"
	if len(rows) >= exportCap {
		capped = "1"
	}
	h := w.Header()
	h.Set("Content-Type", "text/csv; charset=utf-8")
	h.Set("Content-Disposition", `attachment; filename="orders-`+st.Slug+`.csv"`)
	h.Set("X-Export-Rows", strconv.Itoa(len(rows)))
	h.Set("X-Export-Capped", capped)
	w.WriteHeader(http.StatusOK)
	_, err = w.Write([]byte(out.String()))
	return err
}

// ExportXLSX is GET /v1/admin/export/orders.xlsx: the same rows, read and sent a page at a time, so that neither a large
// shop nor a slow reader holds memory or a connection to the database.
func (s *Service) ExportXLSX(w http.ResponseWriter, r *http.Request) error {
	_, st, err := s.staff(r, read, "")
	if err != nil {
		return err
	}
	p := params(shopreq.ReadQuery(r))
	byLine := p.get("rows") == "line"
	const page = 2000
	rows, err := s.exportPage(r.Context(), st.StoreID, p, byLine, page, nil) // before any header, so that a failure can still be answered
	if err != nil {
		return err
	}
	chosen := chosenColumns(p.get("columns"), byLine)
	columns := make([]sheet.Column, len(chosen))
	for i, c := range chosen {
		columns[i] = sheet.Column{Header: c.key}
	}
	w.Header().Set("Content-Type", sheet.ContentType)
	w.Header().Set("Content-Disposition", `attachment; filename="orders-`+st.Slug+`.xlsx"`)
	w.WriteHeader(http.StatusOK)
	book, err := sheet.New(w, "Orders", columns, sheet.Options{})
	for total := 0; err == nil && len(rows) > 0; {
		for _, row := range rows {
			cells := make([]sheet.Cell, len(chosen))
			for i, c := range chosen {
				cells[i] = c.cell(row)
			}
			if err = book.Row(cells); err != nil {
				break
			}
		}
		if total += len(rows); err != nil || len(rows) < page || total >= exportCap {
			break
		}
		rows, err = s.exportPage(r.Context(), st.StoreID, p, byLine, min(page, exportCap-total), rows[len(rows)-1])
	}
	if err == nil {
		err = book.Close()
	}
	if err != nil { // the answer has begun: cut it off rather than end a file that lacks rows
		s.Log.Error("order export failed", "err", fmt.Errorf("after the headers: %w", err))
		panic(http.ErrAbortHandler)
	}
	return nil
}
