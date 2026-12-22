package fulfilment

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/fulfilment/sheet"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/orders"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The Order Export page: the previous admin's export with its columns, its one status per order and its row per line.

func pageStatus(value string) (label string, known bool) {
	switch value {
	case "Processing", "Pre-ordered", "Shipped", "Delivered", "Modifying", "Refunded", "Cancelled":
		return value, true
	case "PaymentAuthorized":
		return "Authorized", true
	case "PartiallyShipped":
		return "Partially Shipped", true
	case "PartiallyDelivered":
		return "Partially Delivered", true
	case "ArrangingAdditionalPayment":
		return "More Payment Due", true
	}
	return value, false
}

// pageStatusSQL is the one status an order shows; the first that fits wins. An unpaid checkout has none and is not exported.
func pageStatusSQL() string {
	shipping := orders.FulfillmentStatusSQL()
	return `(CASE
		WHEN "order".state = 'Cancelled' THEN 'Cancelled'
		WHEN "order".state = 'Refunded' THEN 'Refunded'
		WHEN EXISTS (SELECT 1 FROM order_edit e WHERE e.order_id = "order".id AND e.settlement->>'phase' IN ('prepared', 'awaiting_refund', 'awaiting_tender', 'ready', 'failed')) THEN 'Modifying'
		WHEN "order".state IN ('Paid', 'PartiallyRefunded') AND ("order".metadata #> '{vendure,financialReconciliationV1}'::text[]) IS NULL AND ` + orders.BalanceDueSQL() + ` > 0 THEN 'ArrangingAdditionalPayment'
		WHEN "order".state = 'PendingPayment' AND EXISTS (SELECT 1 FROM payment p WHERE p.order_id = "order".id AND p.state = 'Authorized') THEN 'PaymentAuthorized'
		WHEN "order".state = 'PendingPayment' THEN NULL
		WHEN ` + shipping + ` = 'delivered' THEN 'Delivered'
		WHEN ` + shipping + ` = 'partially_delivered' THEN 'PartiallyDelivered'
		WHEN ` + shipping + ` = 'fulfilled' THEN 'Shipped'
		WHEN ` + shipping + ` = 'partially_fulfilled' THEN 'PartiallyShipped'
		WHEN "order".is_pre_order THEN 'Pre-ordered'
		ELSE 'Processing' END)`
}

// pageStatuses are the ticked statuses that exist; without the parameter, the orders still in work.
func pageStatuses(p params) []string {
	if p["statuses"] == nil {
		return []string{"PaymentAuthorized", "Processing", "Pre-ordered", "PartiallyShipped", "Modifying", "ArrangingAdditionalPayment"}
	}
	return slices.DeleteFunc(listOf(p.get("statuses")), func(v string) bool { _, known := pageStatus(v); return !known })
}

func pageFilter(p params, storeID string, statuses []string) (*where, error) {
	from, err := p.day("fromDate")
	if err != nil {
		return nil, err
	}
	to, err := p.day("toDate")
	if err != nil {
		return nil, err
	}
	q := &where{}
	q.add(`"order".store_id = ` + q.bind(storeID) + ` AND "order".deleted_at IS NULL AND NOT "order".is_demo`)
	q.add(pageStatusSQL() + " = ANY(" + q.bind(statuses) + "::text[])")
	if from != "" {
		q.add(`"order".created_at >= ` + q.bind(from) + "::text::date")
	}
	if to != "" {
		q.add(`"order".created_at < ` + q.bind(to) + "::text::date + interval '1 day'")
	}
	return q, nil
}

// CountExport is GET /v1/admin/order-export/count.
func (s *Service) CountExport(w http.ResponseWriter, r *http.Request) error {
	_, st, err := s.staff(r, read, "")
	if err != nil {
		return err
	}
	p := params(shopreq.ReadQuery(r))
	q, err := pageFilter(p, st.StoreID, pageStatuses(p))
	if err != nil {
		return err
	}
	var n int
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM "order" WHERE `+q.sql(), q.args...).Scan(&n)
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]int{"totalOrders": n})
}

type pageColumn struct {
	key   string
	sheet sheet.Column
	line  bool // describes the line, not the order
	cell  func(r *pageRow) sheet.Cell
}

type pageRow struct {
	code     string
	quantity int64
	sku      *string
	product  *string
	order    [15]string // the text columns, in their order
	unit     int64
	amounts  [3]*int64 // shipping, subtotal, total: on the first line of an order only
}

func pageColumns() []pageColumn {
	var out []pageColumn
	add := func(key, header string, width int, line, dollars bool, cell func(*pageRow) sheet.Cell) {
		out = append(out, pageColumn{key, sheet.Column{Header: header, Width: width, Dollars: dollars}, line, cell})
	}
	for i, c := range [...]struct {
		key, header string
		width       int
	}{{"orderCode", "Order Code", 12}, {"orderStatus", "Status", 16}, {"orderDate", "Order Date", 20}, {"email", "Email", 28}, {"customerName", "Customer Name", 22}, {"name", "Ship Name", 22},
		{"company", "Company", 20}, {"street1", "Street 1", 24}, {"street2", "Street 2", 16}, {"city", "City", 16}, {"state", "State", 8}, {"postCode", "Post Code", 10}, {"country", "Country", 8},
		{"phone", "Phone", 16}, {"trackingNumber", "Tracking Number", 26}} {
		add(c.key, c.header, c.width, false, false, func(r *pageRow) sheet.Cell { return sheet.Text(r.order[i]) })
	}
	add("sku", "SKU", 18, true, false, func(r *pageRow) sheet.Cell { return sheet.Text(text(r.sku)) })
	add("productDescription", "Product", 36, true, false, func(r *pageRow) sheet.Cell { return sheet.Text(text(r.product)) })
	add("quantity", "Qty", 6, true, false, func(r *pageRow) sheet.Cell { return sheet.Number(r.quantity) })
	add("unitPriceUsd", "Unit Price (USD)", 14, true, true, func(r *pageRow) sheet.Cell { return sheet.Money(r.unit) })
	add("lineTotalUsd", "Line Total (USD)", 14, true, true, func(r *pageRow) sheet.Cell { return sheet.Money(r.quantity * r.unit) })
	for i, c := range [...][2]string{{"shippingCostUsd", "Shipping (USD)"}, {"orderSubtotalUsd", "Subtotal (USD)"}, {"orderTotalUsd", "Order Total (USD)"}} {
		add(c[0], c[1], 14, false, true, func(r *pageRow) sheet.Cell {
			if v := r.amounts[i]; v != nil {
				return sheet.Money(*v)
			}
			return sheet.Cell{}
		})
	}
	return out
}

func (s *Service) pageRows(ctx context.Context, storeID string, q *where) (out []pageRow, err error) {
	address := func(name, old string) string {
		if old == "" {
			return `coalesce("order".shipping_address->>'` + name + `', '')`
		}
		return `coalesce(nullif("order".shipping_address->>'` + name + `', ''), "order".shipping_address->>'` + old + `', '')`
	}
	first := func(column string) string {
		return `CASE WHEN row_number() OVER (PARTITION BY "order".id ORDER BY ol.variant_sku, ol.id) = 1 THEN "order".` + column + ` END`
	}
	sql := strings.Join([]string{`SELECT "order".code`, pageStatusSQL(), `to_char("order".created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS')`,
		`coalesce(` + contactEmailSQL + `, 'No Email')`, `coalesce(` + contactNameSQL + `, 'Guest Customer')`,
		address("fullName", ""), address("company", ""), address("line1", "streetLine1"), address("line2", "streetLine2"), address("city", ""), address("province", ""), address("postalCode", ""),
		address("country", "countryCode"), address("phone", "phoneNumber"),
		`coalesce((SELECT string_agg(DISTINCT nullif(f.tracking_code, ''), ', ') FROM fulfillment f WHERE f.order_id = "order".id AND f.state <> 'Cancelled'), '')`,
		`ol.variant_sku`, `CASE WHEN coalesce(ol.product_name, '') = '' THEN ol.variant_name WHEN coalesce(ol.variant_name, '') = '' OR ol.variant_name = ol.product_name THEN ol.product_name
			ELSE ol.product_name || ' - ' || ol.variant_name END`,
		`ol.quantity - ol.edit_removed_qty`, `ol.unit_price`, first("shipping_total"), first("subtotal"), first("grand_total")}, ", ") +
		` FROM "order" LEFT JOIN customer cust ON cust.id = "order".customer_id JOIN order_line ol ON ol.order_id = "order".id AND ol.quantity - ol.edit_removed_qty > 0
		WHERE ` + q.sql() + ` ORDER BY "order".created_at DESC, "order".id, ol.variant_sku, ol.id`
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, sql, q.args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r pageRow
			into := []any{}
			for i := range r.order {
				into = append(into, &r.order[i])
			}
			if err := rows.Scan(append(into, &r.sku, &r.product, &r.quantity, &r.unit, &r.amounts[0], &r.amounts[1], &r.amounts[2])...); err != nil {
				return err
			}
			r.code = r.order[0]
			r.order[1], _ = pageStatus(r.order[1])
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// table is what the file holds.
type table struct {
	columns []sheet.Column
	rows    [][]sheet.Cell
	orders  int
}

// shape makes one row per line, or one per order with its lines joined in an Items column, which takes the place of the
// first line column chosen. The lines are never left out.
func shape(list []pageRow, chosen []pageColumn, perOrder bool) (t table) {
	const items = "items"
	if perOrder {
		var kept []pageColumn
		for _, c := range chosen {
			if !c.line {
				kept = append(kept, c)
			} else if !slices.ContainsFunc(kept, func(k pageColumn) bool { return k.key == items }) {
				kept = append(kept, pageColumn{key: items, sheet: sheet.Column{Header: "Items", Width: 60}})
			}
		}
		chosen = kept
	}
	groups, at := [][]*pageRow{}, map[string]int{}
	for i := range list {
		r := &list[i]
		n, seen := at[r.code]
		if !seen {
			n = len(groups)
			at[r.code], groups = n, append(groups, nil)
		}
		groups[n] = append(groups[n], r)
	}
	t.orders = len(groups)
	for _, c := range chosen {
		t.columns = append(t.columns, c.sheet)
	}
	row := func(r *pageRow, lines []*pageRow) {
		cells := make([]sheet.Cell, len(chosen))
		for i, c := range chosen {
			if c.key != items {
				cells[i] = c.cell(r)
				continue
			}
			names := make([]string, len(lines))
			for j, l := range lines {
				names[j] = strconv.FormatInt(l.quantity, 10) + "x " + text(l.product)
				if text(l.sku) != "" {
					names[j] += " (" + *l.sku + ")"
				}
				names[j] = jsnum.Trim(names[j])
			}
			cells[i] = sheet.Text(strings.Join(names, "; "))
		}
		t.rows = append(t.rows, cells)
	}
	if perOrder {
		for _, g := range groups {
			row(g[0], g)
		}
		return t
	}
	for i := range list {
		row(&list[i], nil)
	}
	return t
}

// ExportOrders is GET /v1/admin/order-export.
func (s *Service) ExportOrders(w http.ResponseWriter, r *http.Request) error {
	_, st, err := s.staff(r, read, "")
	if err != nil {
		return err
	}
	p := params(shopreq.ReadQuery(r))
	statuses := pageStatuses(p)
	filter, err := pageFilter(p, st.StoreID, statuses)
	if err != nil {
		return err
	}
	if len(statuses) == 0 {
		return fault(http.StatusBadRequest, "Select at least one status")
	}
	all := pageColumns()
	var chosen []pageColumn
	for _, k := range listOf(p.get("columns")) {
		same := func(c pageColumn) bool { return c.key == k }
		if i := slices.IndexFunc(all, same); i >= 0 && !slices.ContainsFunc(chosen, same) {
			chosen = append(chosen, all[i])
		}
	}
	if len(chosen) == 0 {
		chosen = all
	}
	list, err := s.pageRows(r.Context(), st.StoreID, filter)
	if err != nil {
		return err
	}
	t := shape(list, chosen, p.get("rows") == "order")
	format, contentType, file := "xlsx", sheet.ContentType, []byte(nil)
	if p.get("format") == "csv" {
		format, contentType, file = "csv", "text/csv; charset=utf-8", t.csv()
	} else if file, err = t.workbook(st.Name); err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Disposition", `attachment; filename="orders_export_`+time.Now().UTC().Format(time.DateOnly)+"."+format+`"`)
	h.Set("X-Export-Orders", strconv.Itoa(t.orders))
	h.Set("X-Export-Rows", strconv.Itoa(len(t.rows)))
	w.WriteHeader(http.StatusOK)
	_, err = w.Write(file)
	return err
}

func (t *table) csv() []byte {
	var out bytes.Buffer
	line := func(n int, cell func(i int) string) {
		for i := range n {
			if i > 0 {
				out.WriteByte(',')
			}
			out.WriteString(sheet.CSV(cell(i), "\",\n\r"))
		}
		out.WriteString("\r\n")
	}
	line(len(t.columns), func(i int) string { return t.columns[i].Header })
	for _, r := range t.rows {
		line(len(r), func(i int) string { return r[i].CSV() })
	}
	return out.Bytes()
}

func (t *table) workbook(creator string) ([]byte, error) {
	var out bytes.Buffer
	b, err := sheet.New(&out, "Orders", t.columns, sheet.Options{Creator: creator, Heading: true})
	if err != nil {
		return nil, err
	}
	for _, r := range t.rows {
		cells := make([]sheet.Cell, len(r))
		for i, c := range r {
			cells[i] = c.Guarded()
		}
		if err := b.Row(cells); err != nil {
			return nil, err
		}
	}
	if err := b.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
