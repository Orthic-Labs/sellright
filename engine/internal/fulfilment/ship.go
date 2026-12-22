package fulfilment

import (
	"context"
	"net/http"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/fulfilment/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The states of a shipment.
const (
	pending   = "Pending"
	shipped   = "Shipped"
	delivered = "Delivered"
)

// take ships n units of a line: the line, the stock row and the movement change together or not at all. carrierShipped
// means a tracking number proves that the units left.
func take(ctx context.Context, tx *tenancy.Tx, orderID, actor string, l *line, n int64, carrierShipped bool) error {
	if _, err := tx.Exec(ctx, "UPDATE order_line SET fulfilled_qty = fulfilled_qty + $3 WHERE id = $1 AND store_id = $2", l.id, tx.StoreID(), n); err != nil {
		return err
	}
	if l.variantID == nil {
		return nil
	}
	if err := stock.ConsumeForShipment(ctx, tx, stock.ShipmentLine{VariantID: *l.variantID, SKU: l.sku, Quantity: n}, carrierShipped); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "INSERT INTO stock_movement (store_id, variant_id, delta, reason, ref_order_id, actor) VALUES ($1, $2, $3, 'fulfillment', $4, $5)",
		tx.StoreID(), *l.variantID, -n, orderID, actor)
	return err
}

// takeRest ships everything still open on the order.
func (s *Service) takeRest(ctx context.Context, tx *tenancy.Tx, st *auth.StoreAccess, orderID, actor string, lines []line, carrierShipped bool) error {
	if err := lockStock(ctx, tx, lines); err != nil {
		return err
	}
	changed := false
	for i := range lines {
		l := &lines[i]
		if n := l.open(); n > 0 {
			if err := take(ctx, tx, orderID, actor, l, n, carrierShipped); err != nil {
				return err
			}
			changed = changed || l.variantID != nil
		}
	}
	if changed {
		tx.AfterCommit(func() { s.StockChanged(st.Slug) })
	}
	return nil
}

type shipment struct {
	tracking, carrier *string
	partial           bool
	dedupeKey         string
}

// announce emits the event and queues the customer's mail in the shipment's own transaction, so neither can be lost
// after it or sent without it. Subscribers hear of every shipment; the mail needs an address.
func (s *Service) announce(ctx context.Context, tx *tenancy.Tx, st *auth.StoreAccess, o *order, m shipment) (mailed bool, err error) {
	event := map[string]any{"code": o.code, "trackingCode": m.tracking, "carrier": m.carrier}
	if m.partial {
		event["partial"] = true
	}
	if err := events.Emit(ctx, tx, "order.shipped", event); err != nil {
		return false, err
	}
	to, err := o.recipient(ctx, tx)
	if err != nil || to == "" {
		return false, err
	}
	config, err := storeConfig(ctx, tx)
	if err != nil {
		return false, err
	}
	return s.Mail.SendShipped(ctx, tx, mail.Shipment{OrderID: o.id, Code: o.code, Recipient: to, DedupeKey: m.dedupeKey, TrackingCode: m.tracking, Carrier: m.carrier, StoreName: st.Name, StoreConfig: config})
}

// whole asks for the order to be shipped or delivered as one.
type whole struct {
	code, state       string
	tracking, carrier *string
}

type refusal struct {
	kind  string // "" = done; notfound, badstate, regress, unreconciled
	state string
}

// fulfilWhole moves the newest shipment forward, or makes the first. A shipment only advances: Pending, Shipped, Delivered.
// Units leave stock on the step to Shipped only; repeating the request changes the tracking number and nothing else.
func (s *Service) fulfilWhole(ctx context.Context, st *auth.StoreAccess, actor string, in whole) (no refusal, err error) {
	err = s.DB.WithStore(ctx, st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		o, err := lockOrder(ctx, tx, in.code)
		switch {
		case err != nil:
			return err
		case o == nil:
			no = refusal{kind: "notfound"}
			return nil
		case orderstate.ReconciliationRequired(o.metadata):
			no = refusal{kind: "unreconciled"}
			return nil
		case !o.shippable():
			no = refusal{"badstate", string(o.state)}
			return nil
		}
		var id string
		at := "Unfulfilled"
		var tracking, carrier *string
		err = tx.QueryRow(ctx, "SELECT id::text, state::text, tracking_code, carrier FROM fulfillment WHERE order_id = $1 AND store_id = $2 ORDER BY created_at DESC LIMIT 1", o.id, tx.StoreID()).
			Scan(&id, &at, &tracking, &carrier)
		if err != nil && !tenancy.NoRows(err) {
			return err
		}
		if at == delivered && in.state == shipped {
			no = refusal{"regress", at}
			return nil
		}
		if in.state == delivered && at != shipped {
			no = refusal{"badstate", at}
			return nil
		}
		if in.tracking != nil {
			tracking = in.tracking
		}
		if in.carrier != nil {
			carrier = in.carrier
		}
		if id == "" {
			_, err = tx.Exec(ctx, "INSERT INTO fulfillment (store_id, order_id, state, tracking_code, carrier) VALUES ($1, $2, $3::text::fulfillment_state, $4, $5)",
				tx.StoreID(), o.id, in.state, tracking, carrier)
		} else {
			_, err = tx.Exec(ctx, "UPDATE fulfillment SET state = $3::text::fulfillment_state, tracking_code = $4, carrier = $5, updated_at = $6 WHERE id = $1 AND store_id = $2",
				id, tx.StoreID(), in.state, tracking, carrier, effects.Now())
		}
		if err != nil {
			return err
		}
		ships := in.state == shipped && (id == "" || at == pending)
		if ships {
			lines, err := orderLines(ctx, tx, o.id)
			if err != nil {
				return err
			}
			if err := s.takeRest(ctx, tx, st, o.id, actor, lines, false); err != nil {
				return err
			}
		}
		if err := record(ctx, tx, audit{actor: actor, entity: "order", id: o.id, action: "fulfill", to: in.state}); err != nil || !ships {
			return err
		}
		_, err = s.announce(ctx, tx, st, o, shipment{tracking: in.tracking, carrier: in.carrier, dedupeKey: "shipping_notification:" + o.id + ":Shipped"})
		return err
	})
	return no, err
}

func shipState() reqin.Type { return reqin.Default(reqin.Enum(shipped, delivered), shipped) }

var wholeOrder = reqin.Shape(field("state", shipState()), field("trackingCode", reqin.Optional(reqin.String())), field("carrier", reqin.Optional(reqin.String())))

// Fulfil is POST /v1/admin/orders/{code}/fulfill.
func (s *Service) Fulfil(w http.ResponseWriter, r *http.Request) error {
	b, err := body(r, wholeOrder)
	if err != nil {
		return err
	}
	admin, st, err := s.staff(r, write, "")
	if err != nil {
		return err
	}
	in := whole{pathValue(r, "code"), b.Text("state"), b.Ptr("trackingCode"), b.Ptr("carrier")}
	no, err := s.fulfilWhole(r.Context(), st, admin.Email, in)
	if err != nil {
		return answer(w, r, err)
	}
	switch no.kind {
	case "notfound":
		return fault(http.StatusNotFound, "order not found")
	case "badstate":
		return fault(http.StatusConflict, "order not fulfillable in state "+no.state)
	case "regress":
		return fault(http.StatusConflict, "cannot move fulfillment from "+no.state+" back to Shipped")
	case "unreconciled":
		return httpx.NewError(http.StatusConflict, unreconciled("").ErrorCode, unreconciled("").Error)
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		Code        string `json:"code"`
		Fulfillment string `json:"fulfillment"`
	}{in.code, in.state})
}

// FulfilMany is POST /v1/admin/orders/bulk-fulfill. Each order is its own transaction and has its own outcome; an error
// that is no refusal of one order stops the request, with the orders before it done.
func (s *Service) FulfilMany(w http.ResponseWriter, r *http.Request) error {
	b, err := body(r, reqin.Shape(field("orders", reqin.Array(reqin.Shape(field("code", reqin.String(reqin.Min(1))), field("state", shipState()),
		field("trackingCode", reqin.Optional(reqin.String())), field("carrier", reqin.Optional(reqin.String()))), reqin.Min(1), reqin.Max(100)))))
	if err != nil {
		return err
	}
	admin, st, err := s.staff(r, write, "")
	if err != nil {
		return err
	}
	last, order := map[string]whole{}, []string{} // of a code given twice, the last wins, in the first one's place
	for _, v := range b.List("orders") {
		o := v.(*reqin.Object)
		code := o.Text("code")
		if _, seen := last[code]; !seen {
			order = append(order, code)
		}
		last[code] = whole{code, o.Text("state"), o.Ptr("trackingCode"), o.Ptr("carrier")}
	}
	results := []result{}
	for _, code := range order {
		in := last[code]
		no, err := s.fulfilWhole(r.Context(), st, admin.Email, in)
		if err != nil {
			return answer(w, r, err)
		}
		out := result{Code: code}
		switch no.kind {
		case "":
			out.OK, out.Fulfillment = true, in.state
		case "unreconciled":
			out = unreconciled(code)
		case "notfound":
			out.Error = "not found"
		case "badstate":
			out.Error = "not fulfillable in state " + no.state
		default:
			out.Error = "cannot move fulfillment from " + no.state + " back to Shipped"
		}
		results = append(results, out)
	}
	return writeResults(w, results)
}

// FulfilLines is POST /v1/admin/orders/{code}/fulfillments: some lines or units leave as their own shipment, with its own
// tracking number and mail.
func (s *Service) FulfilLines(w http.ResponseWriter, r *http.Request) error {
	b, err := body(r, reqin.Shape(
		field("lines", reqin.Array(reqin.Shape(field("orderLineId", reqin.String(reqin.UUID())), field("quantity", reqin.Int(reqin.AtLeast(1)))), reqin.Min(1))),
		field("locationId", reqin.Optional(reqin.String(reqin.UUID()))), field("trackingCode", reqin.Optional(reqin.String())), field("carrier", reqin.Optional(reqin.String()))))
	if err != nil {
		return err
	}
	admin, st, err := s.staff(r, write, "")
	if err != nil {
		return err
	}
	code, location := pathValue(r, "code"), b.Ptr("locationId")
	var id string
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		o, err := lockOrder(ctx, tx, code)
		switch {
		case err != nil:
			return err
		case o == nil:
			return fault(http.StatusNotFound, "order not found")
		case orderstate.ReconciliationRequired(o.metadata):
			return httpx.NewError(http.StatusConflict, unreconciled("").ErrorCode, unreconciled("").Error)
		case !o.shippable():
			return fault(http.StatusConflict, "order not fulfillable in state "+string(o.state))
		}
		if location != nil {
			var ok bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM location WHERE id = $1 AND store_id = $2 AND enabled)", *location, tx.StoreID()).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return fault(http.StatusConflict, "location not found or disabled")
			}
		}
		all, err := orderLines(ctx, tx, o.id)
		if err != nil {
			return err
		}
		byID := map[string]line{}
		for _, l := range all {
			byID[l.id] = l
		}
		type part struct {
			line
			n int64
		}
		var parts []part
		var lines []line
		var variants []string
		seen := map[string]bool{}
		for _, v := range b.List("lines") {
			p := v.(*reqin.Object)
			l, known := byID[p.Text("orderLineId")]
			n := p.Int("quantity")
			if !known || seen[l.id] || n > l.open() {
				return fault(http.StatusConflict, "duplicate, foreign, or over-quantity line in fulfillment request")
			}
			seen[l.id] = true
			parts, lines = append(parts, part{l, n}), append(lines, l)
			if l.variantID != nil {
				variants = append(variants, *l.variantID)
			}
		}
		// The page disables such a line; this is the rule when the order is committed.
		var waiting bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM product_variant WHERE id = ANY($1::text[]::uuid[]) AND store_id = $2 AND is_pre_order)", variants, tx.StoreID()).Scan(&waiting); err != nil {
			return err
		}
		if waiting {
			return fault(http.StatusConflict, "pre-order items cannot be fulfilled until the pre-order ends")
		}
		tracking, carrier := b.Ptr("trackingCode"), b.Ptr("carrier")
		if err := tx.QueryRow(ctx, `INSERT INTO fulfillment (store_id, order_id, state, tracking_code, carrier, location_id, notify_customer) VALUES ($1, $2, 'Shipped', $3, $4, $5, true)
			RETURNING id::text`, tx.StoreID(), o.id, tracking, carrier, location).Scan(&id); err != nil {
			return err
		}
		if err := lockStock(ctx, tx, lines); err != nil {
			return err
		}
		for i := range parts {
			p := &parts[i]
			if _, err := tx.Exec(ctx, "INSERT INTO fulfillment_line (store_id, fulfillment_id, order_line_id, quantity) VALUES ($1, $2, $3, $4)", tx.StoreID(), id, p.id, p.n); err != nil {
				return err
			}
			if err := take(ctx, tx, o.id, admin.Email, &p.line, p.n, false); err != nil {
				return err
			}
			if p.variantID != nil && location != nil {
				if _, err := tx.Exec(ctx, "UPDATE stock_location SET on_hand = greatest(on_hand - $4, 0) WHERE variant_id = $1 AND location_id = $2 AND store_id = $3",
					*p.variantID, *location, tx.StoreID(), p.n); err != nil {
					return err
				}
			}
		}
		if len(variants) > 0 {
			tx.AfterCommit(func() { s.StockChanged(st.Slug) })
		}
		if err := record(ctx, tx, audit{actor: admin.Email, entity: "order", id: o.id, action: "fulfill", to: shipped, data: struct {
			Partial       bool    `json:"partial"`
			FulfillmentID string  `json:"fulfillmentId"`
			Lines         int     `json:"lines"`
			LocationID    *string `json:"locationId"`
		}{true, id, len(parts), location}}); err != nil {
			return err
		}
		// Keyed by the shipment: a second box of the same order sends its own mail.
		_, err = s.announce(ctx, tx, st, o, shipment{tracking: tracking, carrier: carrier, partial: true, dedupeKey: "shipping_notification:" + id + ":Shipped"})
		return err
	})
	if err != nil {
		return answer(w, r, err)
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		Code          string `json:"code"`
		FulfillmentID string `json:"fulfillmentId"`
		State         string `json:"state"`
	}{code, id, shipped})
}
