package warehouse

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/fulfilment"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	actor     = "veracore-sync"
	maxErrors = 5 // failed lookups after which a pass gives up: the warehouse is down
)

// open is an order that may have shipped at the warehouse.
type open struct {
	id, code, at string // at is its id there
	tracking     []string
	skus         []string
}

func (o *open) fresh(list []parcel) *parcel {
	for i := range list {
		if !slices.ContainsFunc(o.tracking, func(known string) bool {
			return strings.EqualFold(spaces.ReplaceAllString(known, ""), list[i].tracking)
		}) {
			return &list[i]
		}
	}
	return nil
}

func (s *Service) openOrders(ctx context.Context, storeID, where string, args ...any) (out []open, err error) {
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, `SELECT o.id::text, o.code, nullif(btrim(o.metadata->>'warehouseOrderId'), ''),
			coalesce((SELECT array_agg(DISTINCT l.variant_sku) FROM order_line l WHERE l.order_id = o.id AND l.quantity - l.cancelled_qty - l.fulfilled_qty > 0), '{}'),
			coalesce((SELECT array_agg(f.tracking_code) FROM fulfillment f WHERE f.order_id = o.id AND f.tracking_code IS NOT NULL), '{}')
			FROM "order" o WHERE o.store_id = $1 AND o.state IN ('Paid', 'PartiallyRefunded') AND o.deleted_at IS NULL AND NOT o.is_demo
			AND EXISTS (SELECT 1 FROM order_line l WHERE l.order_id = o.id AND l.quantity - l.cancelled_qty - l.fulfilled_qty > 0) AND `+where, append([]any{tx.StoreID()}, args...)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var o open
			var mapped *string
			if err := rows.Scan(&o.id, &o.code, &mapped, &o.skus, &o.tracking); err != nil {
				return err
			}
			o.at = warehouseID(o.code, mapped)
			out = append(out, o)
		}
		return rows.Err()
	})
	return out, err
}

// Tracked is the outcome of a pass of PullTracking.
type Tracked struct {
	Checked    int `json:"checked"`
	Found      int `json:"found"`
	Applied    int `json:"applied"`
	WouldApply int `json:"wouldApply"`
	Errors     int `json:"errors"`
}

// PullTracking asks the warehouse about the open orders of the last 60 days, however they got there, and ships here what
// shipped there. The first new number of an order ships everything left on it.
func (s *Service) PullTracking(ctx context.Context, now time.Time) (out Tracked, err error) {
	st, err := s.store(ctx)
	if err != nil || st == nil {
		return out, err
	}
	list, err := s.openOrders(ctx, st.ID, `o.placed_at IS NOT NULL AND o.placed_at >= $2 AND `+notHeld+` ORDER BY o.placed_at LIMIT 300`, now.Add(-60*24*time.Hour))
	if err != nil {
		return out, err
	}
	c := s.client()
	var rows []fulfilment.TrackingRow
	ids := map[string]string{}
	for i := range list {
		o := &list[i]
		out.Checked++
		p, shipped, detail := c.look(ctx, o.at)
		mapped := o.at != o.code // a person says where the order is: tell what the warehouse says of it
		switch {
		case p == unclear:
			if out.Errors++; out.Errors == 1 {
				s.Log.Error("warehouse tracking: lookup failed", "store", st.Slug, "order", o.code, "detail", detail)
			}
		case mapped && p == missing:
			s.Log.Warn("warehouse tracking: the mapped order does not exist there", "store", st.Slug, "order", o.code, "mapped", o.at)
		case mapped && len(shipped) == 0:
			s.Log.Info("warehouse tracking: the mapped order has not shipped", "store", st.Slug, "order", o.code, "mapped", o.at)
		}
		if out.Errors >= maxErrors {
			break
		}
		if new := o.fresh(shipped); new != nil {
			rows, ids[o.code] = append(rows, fulfilment.TrackingRow{Code: o.code, Tracking: new.tracking, Carrier: new.carrier}), o.id
		}
	}
	if out.Found = len(rows); out.Found == 0 {
		return out, nil
	}
	if !s.cfg.TrackingApply {
		out.WouldApply = len(rows)
		s.Log.Info("warehouse tracking: dry run, set VERACORE_TRACKING_APPLY=1 to apply", "store", st.Slug, "orders", len(rows))
		return out, nil
	}
	done, err := s.Shipments.ApplyTracking(ctx, &auth.StoreAccess{StoreID: st.ID, Slug: st.Slug, Name: st.Name, Currency: st.Currency}, actor, "veracore", nil, rows)
	if err != nil {
		return out, err
	}
	out.Applied = done.Updated
	for _, e := range done.Errors {
		if !strings.HasPrefix(e.Error, "not shipped:") && !strings.HasPrefix(e.Error, "import stopped") {
			continue
		}
		// It shipped there and could not be shipped here. The reason goes on the order, for the admin to show.
		s.Log.Error("warehouse tracking: refused here", "store", st.Slug, "order", e.Code, "detail", e.Error)
		if err := s.save(ctx, st.ID, ids[e.Code], "veracoreTracking", struct {
			Status string `json:"status"`
			At     string `json:"at"`
			Detail string `json:"detail"`
		}{"refused", iso(now), e.Error}); err != nil {
			return out, err
		}
	}
	s.Log.Info("warehouse tracking", "store", st.Slug, "shipped", done.Updated, "skipped", done.Skipped, "emails", done.EmailsQueued)
	return out, nil
}

// StockReport is what a pass of SyncStock found. The newest is kept as an audit row and shown to staff.
type StockReport struct {
	At        string        `json:"at"`
	Applied   bool          `json:"applied"`
	Checked   int           `json:"checked"`
	Changes   []StockChange `json:"changes"`   // written, or to be written when Applied is false
	SKUIssues []SKUIssue    `json:"skuIssues"` // active products the warehouse does not know under their SKU
	Skipped   []SkippedSKU  `json:"skipped"`
	Stopped   string        `json:"stopped,omitempty"`
}

type StockChange struct {
	SKU          string `json:"sku"`
	OnHandFrom   int64  `json:"onHandFrom"`
	OnHandTo     int64  `json:"onHandTo"`
	IncomingFrom int64  `json:"incomingFrom"`
	IncomingTo   int64  `json:"incomingTo"`
}

type SKUIssue struct {
	SKU         string `json:"sku"`
	Problem     string `json:"problem"`               // not_in_warehouse | id_mismatch
	WarehouseID string `json:"warehouseId,omitempty"` // when it differs by a space at either end
}

type SkippedSKU struct {
	SKU    string `json:"sku"`
	Reason string `json:"reason"`
}

type stockRow struct {
	id, sku                  string
	onHand, incoming, theirs int64
}

// SyncStock makes on_hand what the warehouse counts, for every active physical product that is not on pre-order. Run it
// right after PullTracking, so that shipments made there are recorded here first; an order that ships during the pass
// keeps its products out of it, so no shipment is taken off twice.
//
// More units than before are first taken as incoming ones that arrived, which leaves what can be sold as it is; only the
// rest is new stock. Each write holds only if the counts are still those read here.
func (s *Service) SyncStock(ctx context.Context, now time.Time) (*StockReport, error) {
	st, err := s.store(ctx)
	if err != nil || st == nil {
		return nil, err
	}
	c := s.client()
	r := &StockReport{At: iso(now), Applied: s.cfg.StockApply, Changes: []StockChange{}, SKUIssues: []SKUIssue{}, Skipped: []SkippedSKU{}}
	found, err := s.compare(ctx, c, st.ID, r)
	if err != nil {
		return nil, err
	}
	if r.Stopped == "" {
		if err := s.writeStock(ctx, c, st.ID, st.Slug, found, r); err != nil {
			return nil, err
		}
	}
	if err := s.keep(ctx, st.ID, r); err != nil {
		return nil, err
	}
	s.Log.Info("warehouse stock", "store", st.Slug, "applied", r.Applied, "changes", len(r.Changes), "checked", r.Checked, "unmatched", len(r.SKUIssues), "skipped", len(r.Skipped), "stopped", r.Stopped)
	return r, nil
}

func (s *Service) compare(ctx context.Context, c *client, storeID string, r *StockReport) (found []stockRow, err error) {
	var ours []stockRow
	if err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, `SELECT v.id::text, v.sku, s.on_hand, s.incoming FROM stock s JOIN product_variant v ON v.id = s.variant_id JOIN product p ON p.id = v.product_id
			WHERE s.store_id = $1 AND v.deleted_at IS NULL AND p.deleted_at IS NULL AND p.status = 'active' AND v.fulfillment_type = 'physical' AND NOT v.is_pre_order AND btrim(coalesce(v.sku, '')) <> ''
			ORDER BY v.sku`, tx.StoreID())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var o stockRow
			if err := rows.Scan(&o.id, &o.sku, &o.onHand, &o.incoming); err != nil {
				return err
			}
			ours = append(ours, o)
		}
		return rows.Err()
	}); err != nil {
		return nil, err
	}
	failed := 0
	for _, o := range ours {
		p, n, detail := c.onHand(ctx, o.sku)
		switch p {
		case unclear:
			r.Skipped = append(r.Skipped, SkippedSKU{o.sku, "lookup failed: " + detail})
			if failed++; failed >= maxErrors {
				r.Stopped = "5 lookups failed; no stock written"
				return nil, nil
			}
			continue
		case missing:
			issue := SKUIssue{SKU: o.sku, Problem: "not_in_warehouse"}
			for _, spaced := range []string{" " + o.sku, o.sku + " "} {
				if p, _, _ := c.onHand(ctx, spaced); p == held {
					issue.Problem, issue.WarehouseID = "id_mismatch", spaced
					break
				}
			}
			r.SKUIssues = append(r.SKUIssues, issue)
		case held:
			o.theirs = n
			found = append(found, o)
		}
		r.Checked++
	}
	return found, nil
}

func (s *Service) writeStock(ctx context.Context, c *client, storeID, slug string, found []stockRow, r *StockReport) error {
	there, err := s.openOrders(ctx, storeID, `(o.metadata->'veracore'->>'status' = 'sent' OR nullif(btrim(o.metadata->>'warehouseOrderId'), '') IS NOT NULL)`)
	if err != nil {
		return err
	}
	leaving := map[string]bool{} // shipped there and not recorded here yet
	for i := range there {
		if p, shipped, _ := c.look(ctx, there[i].at); p == unclear || there[i].fresh(shipped) != nil {
			for _, sku := range there[i].skus {
				leaving[sku] = true
			}
		}
	}
	for _, f := range found {
		if f.theirs == f.onHand {
			continue
		}
		if leaving[f.sku] {
			r.Skipped = append(r.Skipped, SkippedSKU{f.sku, "an order with this SKU shipped at the warehouse during the pass"})
			continue
		}
		change := StockChange{f.sku, f.onHand, f.theirs, f.incoming, f.incoming - min(f.incoming, max(0, f.theirs-f.onHand))}
		if r.Applied {
			wrote, err := s.setStock(ctx, storeID, slug, f, change)
			if err != nil {
				return err
			}
			if !wrote {
				r.Skipped = append(r.Skipped, SkippedSKU{f.sku, "stock changed here during the pass"})
				continue
			}
		}
		r.Changes = append(r.Changes, change)
	}
	return nil
}

func (s *Service) setStock(ctx context.Context, storeID, slug string, f stockRow, c StockChange) (wrote bool, err error) {
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		n, err := tx.Exec(ctx, "UPDATE stock SET on_hand = $3, incoming = $4, updated_at = now() WHERE variant_id = $1 AND store_id = $2 AND on_hand = $5 AND incoming = $6",
			f.id, tx.StoreID(), c.OnHandTo, c.IncomingTo, f.onHand, f.incoming)
		if err != nil || n != 1 {
			return err
		}
		wrote = true
		if _, err := tx.Exec(ctx, "INSERT INTO stock_movement (store_id, variant_id, delta, reason, actor) VALUES ($1, $2, $3, 'warehouse_sync', $4)", tx.StoreID(), f.id, c.OnHandTo-c.OnHandFrom, actor); err != nil {
			return err
		}
		tx.AfterCommit(func() { s.StockChanged(slug) })
		return events.VariantProductChanged(ctx, tx, f.id, s.ProductChanged)
	})
	return wrote, err
}

const newestReport = "SELECT id FROM audit_log WHERE store_id = $1 AND entity = 'warehouse_sync' AND action = 'stock' ORDER BY at DESC LIMIT 1"

// keep stores the report. One that changed nothing and says what the last one said only moves the last one's time.
func (s *Service) keep(ctx context.Context, storeID string, r *StockReport) error {
	b, err := jsonx.Marshal(r)
	if err != nil {
		return err
	}
	return s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		var last json.RawMessage
		err := tx.QueryRow(ctx, "SELECT data FROM audit_log WHERE store_id = $1 AND id = ("+newestReport+")", tx.StoreID()).Scan(&last)
		if err != nil && !tenancy.NoRows(err) {
			return err
		}
		var before StockReport
		if err == nil && json.Unmarshal(last, &before) == nil && len(r.Changes)+len(before.Changes) == 0 && r.Stopped == "" && before.Applied == r.Applied &&
			slices.Equal(before.SKUIssues, r.SKUIssues) && slices.Equal(before.Skipped, r.Skipped) {
			_, err := tx.Exec(ctx, "UPDATE audit_log SET data = jsonb_set(data, '{at}', to_jsonb($2::text)) WHERE store_id = $1 AND id = ("+newestReport+")", tx.StoreID(), r.At)
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO audit_log (store_id, actor, entity, entity_id, action, data) VALUES ($1, $2, 'warehouse_sync', $1::uuid::text, 'stock', $3::text::jsonb)", tx.StoreID(), actor, string(b))
		return err
	})
}
