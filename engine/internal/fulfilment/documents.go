package fulfilment

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/fulfilment/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/orders"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// printable is what an order's papers are made of. Every amount was fixed when the order was placed or edited.
type printable struct {
	code, currency                           string
	date                                     time.Time
	subtotal, discount, shipping, tax, total int64
	shipTo, billTo                           json.RawMessage
	lines                                    []printLine
	adjustments                              []printLine
	store                                    printStore
}

type printLine struct {
	id, sku, name        string
	quantity, unit, sums int64
}

type printStore struct {
	Name string `json:"name"`
	Slug string `json:"slug"`
}

func (s *Service) printable(r *http.Request, storeID string) (*printable, error) {
	p := &printable{code: pathValue(r, "code")}
	return p, s.DB.WithStore(r.Context(), storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		var id string
		var snapshot json.RawMessage
		err := tx.QueryRow(ctx, `SELECT o.id::text, o.pricing_snapshot, o.currency, coalesce(o.placed_at, o.created_at), o.subtotal, o.discount_total, o.shipping_total, o.tax_total, o.grand_total, o.shipping_address,
			o.billing_address, s.name, s.slug FROM "order" o JOIN store s ON s.id = o.store_id WHERE o.code = $1 AND o.store_id = $2 LIMIT 1`, p.code, tx.StoreID()).
			Scan(&id, &snapshot, &p.currency, &p.date, &p.subtotal, &p.discount, &p.shipping, &p.tax, &p.total, &p.shipTo, &p.billTo, &p.store.Name, &p.store.Slug)
		if tenancy.NoRows(err) {
			return fault(http.StatusNotFound, "order not found")
		}
		if err != nil {
			return err
		}
		// A line an edit emptied stays on the order and is no line of its papers.
		rows, err := tx.Query(ctx, `SELECT id::text, variant_sku, variant_name, product_name, quantity - edit_removed_qty, unit_price, line_total FROM order_line
			WHERE order_id = $1 AND store_id = $2 AND quantity - edit_removed_qty > 0`, id, tx.StoreID())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l printLine
			var variant string
			var product *string
			if err := rows.Scan(&l.id, &l.sku, &variant, &product, &l.quantity, &l.unit, &l.sums); err != nil {
				return err
			}
			l.name = mail.LineLabel(product, variant)
			p.lines = append(p.lines, l)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		orders.InSavedOrder(p.lines, func(l printLine) string { return l.id }, snapshot)
		rows, err = tx.Query(ctx, "SELECT label, amount FROM order_adjustment WHERE order_id = $1 AND store_id = $2 ORDER BY created_at, id", id, tx.StoreID())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() { // no items, but the paper must add up to the total
			l := printLine{quantity: 1}
			if err := rows.Scan(&l.name, &l.unit); err != nil {
				return err
			}
			l.sums = l.unit
			p.adjustments = append(p.adjustments, l)
		}
		return rows.Err()
	})
}

func (p *printable) day() string { return iso(p.date)[:10] }

func addressLines(raw json.RawMessage) []string {
	a := jsval.Parse(raw)
	get := func(k string) string {
		if v := jsval.Get(a, k); v != nil {
			return jsval.String(v)
		}
		return ""
	}
	var place []string
	for _, k := range []string{"city", "province", "postalCode"} {
		if v := get(k); v != "" {
			place = append(place, v)
		}
	}
	out := []string{get("fullName"), get("line1"), get("line2"), strings.Join(place, ", "), get("country"), get("phone")}
	return slices.DeleteFunc(out, func(l string) bool { return jsnum.Trim(l) == "" })
}

type invoiceLine struct {
	SKU       string `json:"sku"`
	Name      string `json:"name"`
	Quantity  int64  `json:"quantity"`
	UnitPrice string `json:"unitPrice"`
	LineTotal string `json:"lineTotal"`
}

type invoice struct {
	Type     string        `json:"type"`
	Number   string        `json:"number"`
	Date     string        `json:"date"`
	Store    printStore    `json:"store"`
	BillTo   []string      `json:"billTo"`
	ShipTo   []string      `json:"shipTo"`
	Currency string        `json:"currency"`
	Lines    []invoiceLine `json:"lines"`
	Totals   struct {
		Subtotal string `json:"subtotal"`
		Discount string `json:"discount"`
		Shipping string `json:"shipping"`
		Tax      string `json:"tax"`
		Grand    string `json:"grand"`
	} `json:"totals"`
}

func present(raw json.RawMessage) bool { return len(raw) > 0 && string(raw) != "null" }

func (p *printable) invoice() invoice {
	money := func(cents int64) string { return mail.FormatMoney(cents, p.currency) }
	bill := p.billTo
	if !present(bill) {
		bill = p.shipTo
	}
	out := invoice{Type: "invoice", Number: "INV-" + p.code, Date: p.day(), Store: p.store, BillTo: addressLines(bill), ShipTo: addressLines(p.shipTo), Currency: p.currency, Lines: []invoiceLine{}}
	for _, l := range slices.Concat(p.lines, p.adjustments) {
		out.Lines = append(out.Lines, invoiceLine{l.sku, l.name, l.quantity, money(l.unit), money(l.sums)})
	}
	t := &out.Totals
	t.Subtotal, t.Discount, t.Shipping, t.Tax, t.Grand = money(p.subtotal), money(p.discount), money(p.shipping), money(p.tax), money(p.total)
	return out
}

// Invoice is GET /v1/admin/orders/{code}/invoice, as data or, with format=html, as a page to print.
func (s *Service) Invoice(w http.ResponseWriter, r *http.Request) error {
	q, err := reqin.Query(r, reqin.Shape(field("format", reqin.Default(reqin.Enum("json", "html"), "json"))))
	if err != nil {
		return reqin.AdminError(err)
	}
	_, st, err := s.staff(r, read, "")
	if err != nil {
		return err
	}
	p, err := s.printable(r, st.StoreID)
	if err != nil {
		return err
	}
	doc := p.invoice()
	if q.Text("format") == "json" {
		return httpx.WriteJSON(w, http.StatusOK, doc)
	}
	w.Header().Set("Content-Type", "text/html; charset=UTF-8")
	w.WriteHeader(http.StatusOK)
	_, err = w.Write([]byte(doc.html()))
	return err
}

// PackingSlip is GET /v1/admin/orders/{code}/packing-slip. It names no price.
func (s *Service) PackingSlip(w http.ResponseWriter, r *http.Request) error {
	_, st, err := s.staff(r, read, "")
	if err != nil {
		return err
	}
	p, err := s.printable(r, st.StoreID)
	if err != nil {
		return err
	}
	type slipLine struct {
		SKU      string `json:"sku"`
		Name     string `json:"name"`
		Quantity int64  `json:"quantity"`
	}
	out := struct {
		Type   string     `json:"type"`
		Number string     `json:"number"`
		Date   string     `json:"date"`
		Store  printStore `json:"store"`
		ShipTo []string   `json:"shipTo"`
		Lines  []slipLine `json:"lines"`
	}{"packing_slip", "PS-" + p.code, p.day(), p.store, addressLines(p.shipTo), []slipLine{}}
	for _, l := range p.lines {
		out.Lines = append(out.Lines, slipLine{l.sku, l.name, l.quantity})
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

func (d *invoice) html() string {
	esc := mail.Escape
	block := func(lines []string) string {
		out := make([]string, len(lines))
		for i, l := range lines {
			out[i] = esc(l)
		}
		if s := strings.Join(out, "<br>"); s != "" {
			return s
		}
		return "—"
	}
	const right = `<td style="text-align:right">`
	var rows strings.Builder
	for _, l := range d.Lines {
		rows.WriteString("<tr><td>" + esc(l.SKU) + "</td><td>" + esc(l.Name) + "</td>" + right + strconv.FormatInt(l.Quantity, 10) + "</td>" + right + l.UnitPrice + "</td>" + right + l.LineTotal + "</td></tr>")
	}
	return `<!doctype html><html><head><meta charset="utf-8"><title>` + esc(d.Number) + `</title>
<style>body{font:14px/1.5 system-ui,sans-serif;color:#111;max-width:760px;margin:2rem auto;padding:0 1rem}
h1{font-size:1.4rem;margin:0}table{width:100%;border-collapse:collapse;margin:1.5rem 0}
th,td{padding:.4rem .6rem;border-bottom:1px solid #ddd}th{text-align:left;font-size:.8rem;text-transform:uppercase;color:#666}
.addr{display:flex;gap:3rem;margin:1rem 0}.tot{margin-left:auto;width:260px}.tot td{border:none;padding:.2rem .6rem}
.grand{font-weight:700;border-top:2px solid #111}</style></head><body>
<div style="display:flex;justify-content:space-between;align-items:baseline">
<h1>` + esc(d.Store.Name) + `</h1><div><strong>` + esc(d.Number) + `</strong><br>` + d.Date + `</div></div>
<div class="addr"><div><strong>Bill to</strong><br>` + block(d.BillTo) + `</div>
<div><strong>Ship to</strong><br>` + block(d.ShipTo) + `</div></div>
<table><thead><tr><th>SKU</th><th>Item</th><th style="text-align:right">Qty</th><th style="text-align:right">Unit</th><th style="text-align:right">Total</th></tr></thead><tbody>` + rows.String() + `</tbody></table>
<table class="tot"><tr><td>Subtotal</td>` + right + d.Totals.Subtotal + `</td></tr>
<tr><td>Discount</td>` + right + `−` + d.Totals.Discount + `</td></tr>
<tr><td>Shipping</td>` + right + d.Totals.Shipping + `</td></tr>
<tr><td>Tax</td>` + right + d.Totals.Tax + `</td></tr>
<tr class="grand"><td>Total</td>` + right + d.Totals.Grand + `</td></tr></table>
</body></html>`
}
