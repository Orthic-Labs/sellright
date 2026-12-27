package fulfilment

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/fulfilment/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/orders"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	importLimit = 5000
	importChunk = 100 // rows per transaction
)

// planned is a row with its verdict. CustomerEmail is set, to null when there is none, only for an order that was judged.
type planned struct {
	Index         int      `json:"index"`
	Code          string   `json:"code"`
	Tracking      string   `json:"tracking"`
	Carrier       *string  `json:"carrier"`
	CarrierSource string   `json:"carrierSource"`
	Status        Verdict  `json:"status"`
	Message       string   `json:"message"`
	Items         []Item   `json:"items"`
	Suggestion    string   `json:"suggestion,omitempty"`
	CustomerEmail **string `json:"customerEmail,omitempty"`

	order     *order
	lines     []line
	shipments []past
}

// planner judges the rows of one file. It keeps what must hold over the whole file while the import goes in batches.
type planner struct {
	seen  map[string]bool
	known []string // the newest shippable orders, for "did you mean"; nil: not read yet
}

func (p *planner) plan(ctx context.Context, tx *tenancy.Tx, rows []TrackingRow, lock bool, start int) ([]planned, error) {
	out := make([]planned, len(rows))
	if lock { // in one order for everybody: two imports of the same orders must not wait for each other
		codes := make([]string, len(rows))
		for i, in := range rows {
			codes[i] = normalCode(in.Code)
		}
		if _, err := tx.Exec(ctx, `SELECT 1 FROM "order" WHERE store_id = $1 AND code = ANY($2::text[]) ORDER BY id FOR UPDATE`, tx.StoreID(), codes); err != nil {
			return nil, err
		}
	}
	for i, in := range rows {
		if err := p.row(ctx, tx, in, lock, start+i, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (p *planner) row(ctx context.Context, tx *tenancy.Tx, in TrackingRow, lock bool, index int, r *planned) error {
	*r = planned{Index: index, Code: normalCode(in.Code), Tracking: normalTracking(in.Tracking), Items: []Item{}}
	r.Carrier, r.CarrierSource = resolveCarrier(r.Tracking, in.Carrier)
	switch {
	case r.Code == "":
		r.Status, r.Message = missingCode, "order code is empty"
		return nil
	case r.Tracking == "":
		r.Status, r.Message = missingTracking, "tracking number is empty"
		return nil
	case p.seen[r.Code]:
		r.Status, r.Message = duplicateInFile, "this order already appears earlier in the file"
		return nil
	}
	forUpdate := ""
	if lock {
		forUpdate = " FOR UPDATE"
	}
	var o order
	find := func(code string) error {
		return tx.QueryRow(ctx, `SELECT id::text, code, currency, state::text, customer_id::text, metadata, shipping_address, deleted_at IS NOT NULL FROM "order"
			WHERE `+code+` = $1 AND store_id = $2 LIMIT 1`+forUpdate, r.Code, tx.StoreID()).
			Scan(&o.id, &o.code, &o.currency, &o.state, &o.customerID, &o.metadata, &o.shipTo, &o.trashed)
	}
	err := find("code") // by its index; the other way reads every order, for the imported ones with small letters (#563)
	if tenancy.NoRows(err) {
		err = find("upper(code)")
	}
	if tenancy.NoRows(err) {
		if p.known == nil {
			if p.known, err = shippableCodes(ctx, tx); err != nil {
				return err
			}
		}
		r.Status, r.Message = unknownOrder, "order not found"
		if r.Suggestion = suggestCode(r.Code, p.known); r.Suggestion != "" {
			r.Message = "no order " + r.Code + " — did you mean " + r.Suggestion + "?"
		}
		return nil
	}
	if err != nil {
		return err
	}
	p.seen[r.Code] = true
	r.Code = o.code
	if orderstate.ReconciliationRequired(o.metadata) {
		r.Status, r.Message = notShippable, unreconciled("").Error
		return nil
	}
	if r.lines, err = orderLines(ctx, tx, o.id); err != nil {
		return err
	}
	if r.shipments, err = pastShipments(ctx, tx, o.id); err != nil {
		return err
	}
	r.Status, r.Message, r.Items = judge(r.Tracking, o.state, o.trashed, left(r.lines), r.shipments)
	to, err := o.recipient(ctx, tx)
	if err != nil {
		return err
	}
	r.order, r.CustomerEmail = &o, new(*string)
	if to != "" {
		*r.CustomerEmail = &to
	}
	return nil
}

func shippableCodes(ctx context.Context, tx *tenancy.Tx) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT code FROM "order" WHERE store_id = $1 AND deleted_at IS NULL AND state IN ('Paid', 'PartiallyRefunded') ORDER BY created_at DESC LIMIT 5000`, tx.StoreID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func pastShipments(ctx context.Context, tx *tenancy.Tx, orderID string) ([]past, error) {
	rows, err := tx.Query(ctx, "SELECT id::text, state::text, tracking_code FROM fulfillment WHERE order_id = $1 AND store_id = $2 AND state <> 'Cancelled' ORDER BY created_at DESC", orderID, tx.StoreID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []past
	for rows.Next() {
		var p past
		if err := rows.Scan(&p.id, &p.state, &p.tracking); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func left(lines []line) []Item {
	out := []Item{}
	for _, l := range lines {
		if n := l.open(); n > 0 {
			out = append(out, Item{l.sku, mail.LineLabel(l.product, l.name), n})
		}
	}
	return out
}

// ImportedRow is a row of an import and whether it was carried out.
type ImportedRow struct {
	planned
	Imported bool `json:"imported"`
}

type RowError struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

// Import is the outcome of ApplyTracking.
type Import struct {
	Updated      int           `json:"updated"`
	Errors       []RowError    `json:"errors"`
	EmailsQueued int           `json:"emailsQueued"`
	Skipped      int           `json:"skipped"`
	Rows         []ImportedRow `json:"rows"`
	BatchID      string        `json:"batchId"`
}

// ApplyTracking ships what the rows say: shipment, stock, event and mail of an order commit together. Staff's import and
// the warehouse sync both come here, so a row means the same whoever sends it.
//
// The rows are judged again under the orders' locks; the preview was only a picture. They go in batches, and a batch that
// fails ends the import with the earlier ones done, which is safe to repeat: what shipped then reads as already shipped.
// One order that cannot ship, for want of stock, stops only itself. It once stopped every other order for two days.
func (s *Service) ApplyTracking(ctx context.Context, st *auth.StoreAccess, actor, source string, fileName *string, rows []TrackingRow) (*Import, error) {
	out := &Import{Errors: []RowError{}, Rows: []ImportedRow{}, BatchID: newID()}
	p := &planner{seen: map[string]bool{}}
	for start := 0; start < len(rows); start += importChunk {
		chunk := rows[start:min(start+importChunk, len(rows))]
		var done []ImportedRow
		var mails int
		err := s.DB.WithStore(ctx, st.StoreID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			done, mails, err = s.applyChunk(ctx, tx, st, actor, out.BatchID, p, chunk, start)
			return err
		})
		if err != nil {
			s.Log.Error("tracking import chunk failed", "err", err)
			for i, r := range rows[start:] {
				out.Rows = append(out.Rows, ImportedRow{planned: planned{Index: start + i, Code: normalCode(r.Code), Tracking: normalTracking(r.Tracking), CarrierSource: "unknown", Status: interrupted,
					Message: "import stopped before this row (an earlier batch failed); re-run the import", Items: []Item{}}})
			}
			break
		}
		out.Rows, out.EmailsQueued = append(out.Rows, done...), out.EmailsQueued+mails
	}
	for _, r := range out.Rows {
		if r.Imported {
			out.Updated++
			continue
		}
		e := RowError{r.Code, r.Message}
		if e.Code == "" {
			e.Code = "(blank)"
		}
		out.Errors = append(out.Errors, e)
	}
	out.Skipped = len(out.Rows) - out.Updated
	return out, s.DB.WithStore(ctx, st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		return record(ctx, tx, audit{actor: actor, entity: "tracking_import", id: out.BatchID, action: "batch", data: struct {
			Source       string     `json:"source"`
			FileName     *string    `json:"fileName"`
			Total        int        `json:"total"`
			Shipped      int        `json:"shipped"`
			Skipped      int        `json:"skipped"`
			EmailsQueued int        `json:"emailsQueued"`
			Notify       bool       `json:"notify"`
			Errors       []RowError `json:"errors"`
		}{source, fileName, len(out.Rows), out.Updated, out.Skipped, out.EmailsQueued, true, out.Errors[:min(50, len(out.Errors))]}})
	})
}

func (s *Service) applyChunk(ctx context.Context, tx *tenancy.Tx, st *auth.StoreAccess, actor, batchID string, p *planner, chunk []TrackingRow, start int) (out []ImportedRow, mails int, err error) {
	rows, err := p.plan(ctx, tx, chunk, true, start)
	if err != nil {
		return nil, 0, err
	}
	var all []line
	for _, r := range rows {
		if r.Status == ready {
			all = append(all, r.lines...)
		}
	}
	if err := lockStock(ctx, tx, all); err != nil {
		return nil, 0, err
	}
	for i := range rows {
		r := &rows[i]
		done := false
		if r.Status.importable() {
			mailed := false
			err := tx.Savepoint(ctx, func(tx *tenancy.Tx) (err error) {
				mailed, err = s.applyRow(ctx, tx, st, actor, batchID, r)
				return err
			})
			var short *stock.InsufficientOnHandError
			switch {
			case errors.As(err, &short):
				r.Message = "not shipped: " + short.Error()
				s.Log.Error("tracking import row refused", "code", r.Code, "err", short)
			case err != nil:
				return nil, 0, err
			default:
				done = true
				if mailed {
					mails++
				}
			}
		}
		out = append(out, ImportedRow{*r, done})
	}
	return out, mails, nil
}

func (s *Service) applyRow(ctx context.Context, tx *tenancy.Tx, st *auth.StoreAccess, actor, batchID string, r *planned) (mailed bool, err error) {
	o := r.order
	var id, dedupe string
	if r.Status == ready && len(r.Items) > 0 {
		if err := tx.QueryRow(ctx, "INSERT INTO fulfillment (store_id, order_id, state, tracking_code, carrier, notify_customer) VALUES ($1, $2, 'Shipped', $3, $4, true) RETURNING id::text",
			tx.StoreID(), o.id, r.Tracking, r.Carrier).Scan(&id); err != nil {
			return false, err
		}
		dedupe = id
		for _, l := range r.lines {
			if n := l.open(); n > 0 {
				if _, err := tx.Exec(ctx, "INSERT INTO fulfillment_line (store_id, fulfillment_id, order_line_id, quantity) VALUES ($1, $2, $3, $4)", tx.StoreID(), id, l.id, n); err != nil {
					return false, err
				}
			}
		}
		if err := s.takeRest(ctx, tx, st, o.id, actor, r.lines, true); err != nil {
			return false, err
		}
	} else {
		from := shipped // a corrected number
		if r.Status == ready {
			from = pending
		}
		for _, p := range r.shipments {
			if p.state == from {
				id = p.id
				break
			}
		}
		if id == "" { // judge found one
			return false, errors.New("the shipment to update is gone")
		}
		dedupe = o.id
		if _, err := tx.Exec(ctx, "UPDATE fulfillment SET state = 'Shipped', tracking_code = $3, carrier = $4, updated_at = $5 WHERE id = $1 AND store_id = $2", id, tx.StoreID(), r.Tracking, r.Carrier, effects.Now()); err != nil {
			return false, err
		}
	}
	if err := record(ctx, tx, audit{actor: actor, entity: "order", id: o.id, action: "tracking_import", to: shipped, data: struct {
		Tracking      string  `json:"tracking"`
		Carrier       *string `json:"carrier"`
		BatchID       string  `json:"batchId"`
		FulfillmentID string  `json:"fulfillmentId"`
		Notify        bool    `json:"notify"`
	}{r.Tracking, r.Carrier, batchID, id, true}}); err != nil {
		return false, err
	}
	return s.announce(ctx, tx, st, o, shipment{tracking: &r.Tracking, carrier: r.Carrier, dedupeKey: "shipping_notification:" + dedupe + ":Shipped"})
}

func trackingFields(more ...reqin.Field) reqin.Type {
	return reqin.Shape(append([]reqin.Field{
		field("rows", reqin.Optional(reqin.Array(reqin.Shape(field("code", reqin.String(reqin.Max(64))), field("tracking", reqin.String(reqin.Max(128))),
			field("carrier", reqin.Nullish(reqin.String(reqin.Max(40))))), reqin.Max(importLimit)))),
		field("csv", reqin.Optional(reqin.String(reqin.Max(2_000_000))))}, more...)...).With(reqin.Refine(func(v any) bool {
		o := v.(*reqin.Object)
		return len(o.List("rows")) > 0 || jsnum.Trim(o.Text("csv")) != ""
	}, "provide rows or csv"))
}

// trackingInput returns the rows of a request, and how the file was read when it sent one.
func trackingInput(b *reqin.Object) ([]TrackingRow, *fileInfo) {
	if list := b.List("rows"); len(list) > 0 {
		rows := make([]TrackingRow, len(list))
		for i, v := range list {
			o := v.(*reqin.Object)
			rows[i] = TrackingRow{o.Text("code"), o.Text("tracking"), o.Ptr("carrier")}
		}
		return rows, nil
	}
	rows, info := parseTrackingFile(b.Text("csv"))
	return rows, &info
}

// PreviewTracking is POST /v1/admin/import-tracking/preview. It writes nothing.
func (s *Service) PreviewTracking(w http.ResponseWriter, r *http.Request) error {
	b, err := body(r, trackingFields())
	if err != nil {
		return err
	}
	_, st, err := s.staff(r, write, "")
	if err != nil {
		return err
	}
	rows, info := trackingInput(b)
	// A file of which every row was left out previews as nothing to do, with the reasons.
	if len(rows) == 0 && (info == nil || len(info.SkippedRows) == 0 && info.Header == nil) {
		return fault(http.StatusBadRequest, "no rows found")
	}
	if len(rows) > importLimit {
		return fault(http.StatusBadRequest, "too many rows (max 5000)")
	}
	var out struct {
		Rows    []planned `json:"rows"`
		Summary struct {
			Total      int   `json:"total"`
			Importable int   `json:"importable"`
			ByStatus   tally `json:"byStatus"`
		} `json:"summary"`
		Parse *fileInfo `json:"parse"`
	}
	out.Parse = info
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		out.Rows, err = (&planner{seen: map[string]bool{}}).plan(ctx, tx, rows, false, 0)
		return err
	}); err != nil {
		return err
	}
	out.Summary.Total = len(out.Rows)
	for _, p := range out.Rows {
		out.Summary.ByStatus.add(string(p.Status))
		if p.Status.importable() {
			out.Summary.Importable++
		}
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

// ImportTracking is POST /v1/admin/import-tracking.
func (s *Service) ImportTracking(w http.ResponseWriter, r *http.Request) error {
	b, err := body(r, trackingFields(field("source", reqin.Default(reqin.Enum("paste", "csv", "grid"), "paste")), field("fileName", reqin.Optional(reqin.String(reqin.Max(200))))))
	if err != nil {
		return err
	}
	admin, st, err := s.staff(r, write, "")
	if err != nil {
		return err
	}
	rows, info := trackingInput(b)
	if len(rows) == 0 {
		return fault(http.StatusBadRequest, "no rows found")
	}
	if len(rows) > importLimit {
		return fault(http.StatusBadRequest, "too many rows (max 5000)")
	}
	out, err := s.ApplyTracking(r.Context(), st, admin.Email, b.Text("source"), b.Ptr("fileName"), rows)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		*Import
		Parse *fileInfo `json:"parse"`
	}{out, info})
}

// RecentImports is GET /v1/admin/import-tracking/recent.
func (s *Service) RecentImports(w http.ResponseWriter, r *http.Request) error {
	_, st, err := s.staff(r, read, "")
	if err != nil {
		return err
	}
	items := []json.RawMessage{}
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, "SELECT entity_id, at, actor, data FROM audit_log WHERE store_id = $1 AND entity = 'tracking_import' AND action = 'batch' ORDER BY at DESC LIMIT 20", tx.StoreID())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var own struct {
				ID    string `json:"id"`
				At    string `json:"at"`
				Actor string `json:"actor"`
			}
			var at time.Time
			var data json.RawMessage
			if err := rows.Scan(&own.ID, &at, &own.Actor, &data); err != nil {
				return err
			}
			own.At = iso(at)
			item, err := spread(own, data)
			if err != nil {
				return err
			}
			items = append(items, item)
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

type openOrder struct {
	id                string
	Code              string   `json:"code"`
	PlacedAt          string   `json:"placedAt"`
	IsPreOrder        bool     `json:"isPreOrder"`
	Email             *string  `json:"email"`
	Name              *string  `json:"name"`
	State             string   `json:"state"`
	Country           *string  `json:"country"`
	FulfillmentStatus string   `json:"fulfillmentStatus"`
	Items             []Item   `json:"items"`
	ShippedTracking   []string `json:"shippedTracking"`
}

// openWhere picks the paid orders with something left to ship. $1 is the store, $2 a search pattern or null.
func openWhere() string {
	return `"order".store_id = $1 AND "order".deleted_at IS NULL AND "order".state IN ('Paid', 'PartiallyRefunded') AND ` + orders.FulfillmentStatusSQL() +
		` IN ('unfulfilled', 'partially_fulfilled') AND ($2::text IS NULL OR ` + searchSQL("$2::text") + `)`
}

// OpenOrders is GET /v1/admin/fulfillment/open-orders: what waits to be shipped, oldest first.
func (s *Service) OpenOrders(w http.ResponseWriter, r *http.Request) error {
	q, err := reqin.Query(r, reqin.Shape(field("q", reqin.Optional(reqin.String())), field("limit", reqin.Default(reqin.Coerced(reqin.Int(reqin.AtLeast(1), reqin.AtMost(2000))), int64(200)))))
	if err != nil {
		return reqin.AdminError(err)
	}
	_, st, err := s.staff(r, read, "")
	if err != nil {
		return err
	}
	var like *string
	if v := q.Text("q"); v != "" {
		like = ptr("%" + v + "%")
	}
	out := struct {
		Total int         `json:"total"`
		Items []openOrder `json:"items"`
	}{Items: []openOrder{}}
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, `SELECT "order".id::text, "order".code, coalesce("order".placed_at, "order".created_at), "order".is_pre_order, `+contactEmailSQL+`, `+contactNameSQL+`, "order".state::text,
			"order".shipping_address->>'country', `+orders.FulfillmentStatusSQL()+` FROM "order" LEFT JOIN customer cust ON cust.id = "order".customer_id WHERE `+openWhere()+`
			ORDER BY coalesce("order".placed_at, "order".created_at), "order".code LIMIT $3`, tx.StoreID(), like, q.Int("limit"))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var o openOrder
			var at time.Time
			if err := rows.Scan(&o.id, &o.Code, &at, &o.IsPreOrder, &o.Email, &o.Name, &o.State, &o.Country, &o.FulfillmentStatus); err != nil {
				return err
			}
			o.PlacedAt = iso(at)
			out.Items = append(out.Items, o)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM "order" LEFT JOIN customer cust ON cust.id = "order".customer_id WHERE `+openWhere(), tx.StoreID(), like).Scan(&out.Total); err != nil {
			return err
		}
		return fillOpen(ctx, tx, out.Items)
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

// fillOpen adds what is left of each order and the tracking numbers it has.
func fillOpen(ctx context.Context, tx *tenancy.Tx, list []openOrder) error {
	byID, ids := map[string]*openOrder{}, []string{}
	for i := range list {
		list[i].Items, list[i].ShippedTracking = []Item{}, []string{}
		byID[list[i].id], ids = &list[i], append(ids, list[i].id)
	}
	rows, err := tx.Query(ctx, `SELECT order_id::text, variant_sku, variant_name, product_name, quantity - fulfilled_qty - cancelled_qty FROM order_line
		WHERE order_id = ANY($1::text[]::uuid[]) AND store_id = $2`, ids, tx.StoreID())
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		var product *string
		var it Item
		if err := rows.Scan(&id, &it.SKU, &name, &product, &it.Quantity); err != nil {
			return err
		}
		if it.Name = mail.LineLabel(product, name); it.Quantity > 0 {
			byID[id].Items = append(byID[id].Items, it)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, "SELECT order_id::text, tracking_code FROM fulfillment WHERE order_id = ANY($1::text[]::uuid[]) AND store_id = $2 AND state <> 'Cancelled' AND tracking_code <> ''", ids, tx.StoreID())
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, code string
		if err := rows.Scan(&id, &code); err != nil {
			return err
		}
		byID[id].ShippedTracking = append(byID[id].ShippedTracking, code)
	}
	return rows.Err()
}
