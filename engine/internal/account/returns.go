package account

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// A shopper may ask to return what has shipped from a paid order of their own, as far as it is neither refunded nor in an
// open request. They never choose whether it is restocked.

type returnLine struct {
	SKU      string `json:"sku"`
	Name     string `json:"name"`
	Quantity int64  `json:"quantity"`
}

type returnRequest struct {
	ID        string       `json:"id"`
	Status    string       `json:"status"`
	Reason    *string      `json:"reason"`
	CreatedAt string       `json:"createdAt"`
	UpdatedAt string       `json:"updatedAt"`
	Lines     []returnLine `json:"lines"`
}

type soldLine struct {
	id, sku, name                  string
	fulfilled, refunded, cancelled int64
	left                           int64 // units that can still come back
}

type returnable struct {
	orderID  string
	lines    []soldLine
	requests []returnRequest
}

// loadReturns reads an owned order, or nil. lock keeps two requests from claiming the same units.
func loadReturns(ctx context.Context, tx *tenancy.Tx, c *auth.Customer, code string, lock bool) (*returnable, error) {
	where, args := owns(tx, c)
	sql := `SELECT o.id::text, o.state::text FROM "order" o WHERE ` + where + " AND o.code = " + placeholder(len(args)+1) + " LIMIT 1"
	if lock {
		sql += " FOR UPDATE"
	}
	var o returnable
	var state string
	err := tx.QueryRow(ctx, sql, append(args, code)...).Scan(&o.orderID, &state)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// cancelled counts units a refund cancelled, not those an edit removed: only the former were ever refunded.
	if o.lines, err = collect(ctx, tx, func(scan func(...any) error) (l soldLine, err error) {
		var product *string
		var variant string
		err = scan(&l.id, &l.sku, &product, &variant, &l.fulfilled, &l.refunded, &l.cancelled)
		l.name = mail.LineLabel(product, variant)
		return l, err
	}, "SELECT id::text, variant_sku, product_name, variant_name, fulfilled_qty, refunded_qty, cancelled_qty - edit_removed_qty FROM order_line WHERE store_id = $1 AND order_id = $2 ORDER BY variant_sku, id", tx.StoreID(), o.orderID); err != nil {
		return nil, err
	}
	if o.requests, err = collect(ctx, tx, func(scan func(...any) error) (q returnRequest, err error) {
		var created, updated time.Time
		err = scan(&q.ID, &q.Status, &q.Reason, &created, &updated)
		q.CreatedAt, q.UpdatedAt, q.Lines = jsval.ISO(created), jsval.ISO(updated), []returnLine{}
		return q, err
	}, "SELECT id::text, status::text, reason, created_at, updated_at FROM return_request WHERE store_id = $1 AND order_id = $2 ORDER BY created_at", tx.StoreID(), o.orderID); err != nil {
		return nil, err
	}
	type asked struct {
		request, line string
		quantity      int64
	}
	taken, err := collect(ctx, tx, func(scan func(...any) error) (a asked, err error) { return a, scan(&a.request, &a.line, &a.quantity) },
		"SELECT l.return_id::text, l.order_line_id::text, l.quantity FROM return_line l JOIN return_request q ON q.id = l.return_id WHERE l.store_id = $1 AND q.order_id = $2", tx.StoreID(), o.orderID)
	if err != nil {
		return nil, err
	}
	open := map[string]int64{}
	for _, a := range taken {
		q := &o.requests[slices.IndexFunc(o.requests, func(q returnRequest) bool { return q.ID == a.request })]
		if q.Status == "requested" || q.Status == "approved" || q.Status == "received" {
			open[a.line] += a.quantity
		}
		line := returnLine{Quantity: a.quantity}
		if i := slices.IndexFunc(o.lines, func(l soldLine) bool { return l.id == a.line }); i >= 0 {
			line.SKU, line.Name = o.lines[i].sku, o.lines[i].name
		}
		q.Lines = append(q.Lines, line)
	}
	if state == "Paid" || state == "PartiallyRefunded" {
		for i := range o.lines {
			l := &o.lines[i]
			l.left = max(0, l.fulfilled-max(0, l.refunded-l.cancelled)-open[l.id])
		}
	}
	return &o, nil
}

func returnCode(r *http.Request) (string, error) {
	return reqin.Param(r, "code", reqin.String(reqin.Min(1), reqin.Max(128)))
}

// Returns is GET /v1/shop/account/orders/{code}/returns.
func (s *Service) Returns(w http.ResponseWriter, r *http.Request) error {
	if shopreq.Param(r, "code") == "" {
		return shopreq.NoRoute(w)
	}
	code, err := returnCode(r)
	if err != nil {
		return reqin.Answer(w, err)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	out := struct {
		Returnable []returnLine    `json:"returnable"` // per SKU
		Items      []returnRequest `json:"items"`
	}{Returnable: []returnLine{}}
	if err := s.asCustomer(r, st, func(ctx context.Context, tx *tenancy.Tx, c *auth.Customer) error {
		o, err := loadReturns(ctx, tx, c, code, false)
		if err != nil {
			return err
		}
		if o == nil {
			return errOrder()
		}
		for _, l := range o.lines {
			if l.left == 0 {
				continue
			}
			if i := slices.IndexFunc(out.Returnable, func(x returnLine) bool { return x.SKU == l.sku }); i >= 0 {
				out.Returnable[i].Quantity += l.left
			} else {
				out.Returnable = append(out.Returnable, returnLine{l.sku, l.name, l.left})
			}
		}
		out.Items = o.requests
		return nil
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

var returnBody = reqin.Shape(reqin.Field{Name: "lines", Type: reqin.Array(reqin.Shape(reqin.Field{Name: "sku", Type: reqin.String(reqin.Min(1), reqin.Max(200))},
	reqin.Field{Name: "quantity", Type: reqin.Int(reqin.AtLeast(1), reqin.AtMost(100000))}), reqin.Min(1), reqin.Max(100))}, reqin.Field{Name: "reason", Type: reqin.String(reqin.Trim(), reqin.Min(3), reqin.Max(2000))})

// RequestReturn is POST /v1/shop/account/orders/{code}/returns. A repeated Idempotency-Key answers with the first request.
func (s *Service) RequestReturn(w http.ResponseWriter, r *http.Request) error {
	if shopreq.Param(r, "code") == "" {
		return shopreq.NoRoute(w)
	}
	code, err := returnCode(r)
	if err != nil {
		return reqin.Answer(w, err)
	}
	st, in, err := s.begin(r, returnBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	key, keyed := auth.Header(r, "Idempotency-Key")
	if keyed && (key == "" || jsnum.Len(key) > 200) {
		return &httpx.Error{Status: http.StatusBadRequest, Code: "INVALID_IDEMPOTENCY_KEY", Message: "Invalid Idempotency-Key header", Param: "idempotency-key"}
	}
	id := ""
	if err := s.asCustomer(r, st, func(ctx context.Context, tx *tenancy.Tx, c *auth.Customer) error {
		o, err := loadReturns(ctx, tx, c, code, true)
		if err != nil {
			return err
		}
		if o == nil {
			return errOrder()
		}
		if keyed && len(o.requests) > 0 {
			ids := make([]string, len(o.requests))
			for i, q := range o.requests {
				ids[i] = q.ID
			}
			err := tx.QueryRow(ctx, "SELECT entity_id FROM audit_log WHERE store_id = $1 AND entity = 'return' AND action = 'create' AND entity_id = ANY($2::text[]) AND data->>'idempotencyKey' = $3 LIMIT 1", st.ID, ids, key).Scan(&id)
			if !tenancy.NoRows(err) {
				return err
			}
		}
		lines, quantities, err := pickReturn(o, in)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "INSERT INTO return_request (store_id, order_id, reason, status) VALUES ($1, $2, $3, 'requested') RETURNING id::text", st.ID, o.orderID, in.Text("reason")).Scan(&id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO return_line (store_id, return_id, order_line_id, quantity, restock)
			SELECT $1, $2, p.line::uuid, p.n, false FROM unnest($3::text[], $4::int[]) WITH ORDINALITY AS p(line, n, i) ORDER BY p.i`, st.ID, id, lines, quantities); err != nil {
			return err
		}
		data := jsval.Fields{{Key: "orderCode", Value: code}, {Key: "lines", Value: len(lines)}, {Key: "source", Value: "customer"}}
		if keyed {
			data.Add("idempotencyKey", key)
		}
		if err := audit(ctx, tx, c.Email, "return", id, "create", data); err != nil {
			return err
		}
		return s.mailReturn(ctx, tx, st, c, code, id, in.Text("reason"), returned(o, lines, quantities))
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusCreated, struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}{id, "requested"})
}

// returned names what was asked for, one entry per SKU.
func returned(o *returnable, lines []string, quantities []int64) (out []mail.ReturnedLine) {
	for i, id := range lines {
		l := o.lines[slices.IndexFunc(o.lines, func(l soldLine) bool { return l.id == id })]
		if k := slices.IndexFunc(out, func(x mail.ReturnedLine) bool { return x.SKU == l.sku }); k >= 0 {
			out[k].Quantity += quantities[i]
		} else {
			out = append(out, mail.ReturnedLine{Name: l.name, SKU: l.sku, Quantity: quantities[i]})
		}
	}
	return out
}

// mailReturn queues the note to the store's inbox and the customer's receipt, once per request.
func (s *Service) mailReturn(ctx context.Context, tx *tenancy.Tx, st *stores.Store, c *auth.Customer, code, id, reason string, lines []mail.ReturnedLine) error {
	from := s.sender(st)
	admin := cmp.Or(strings.TrimRight(s.cfg.AdminURL, "/"), from.StorefrontURL+"/admin")
	if err := from.SendTeam(ctx, tx, "return_team", mail.TeamAddress(s.cfg.Mail, st.Config, s.cfg.ContactEmail), c.Email, "return:"+id+":team",
		from.ReturnTeam(code, c.Email, reason, lines, admin+"/returns")); err != nil {
		return err
	}
	return from.Send(ctx, tx, "return_ack", c.Email, "return:"+id+":ack", from.ReturnAck(code, reason, lines, from.StorefrontURL+"/account/orders/"+url.PathEscape(code)))
}

// pickReturn spreads each asked SKU over its lines.
func pickReturn(o *returnable, in *reqin.Object) (lines []string, quantities []int64, err error) {
	refuse := func(message string) error { return fail(http.StatusConflict, "NOT_RETURNABLE", message) }
	if !slices.ContainsFunc(o.lines, func(l soldLine) bool { return l.left > 0 }) {
		return nil, nil, refuse("no items on this order can be returned yet")
	}
	seen := map[string]bool{}
	for _, x := range in.List("lines") {
		want := x.(*reqin.Object)
		sku, left := want.Text("sku"), want.Int("quantity")
		if seen[sku] {
			return nil, nil, refuse(sku + " is listed twice")
		}
		seen[sku] = true
		for _, l := range o.lines {
			if n := min(left, l.left); l.sku == sku && n > 0 {
				lines, quantities, left = append(lines, l.id), append(quantities, n), left-n
			}
		}
		if left > 0 {
			return nil, nil, refuse(fmt.Sprintf("only %d of %s can be returned", want.Int("quantity")-left, sku))
		}
	}
	return lines, quantities, nil
}
