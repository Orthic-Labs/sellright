package fulfilment

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog"
	"github.com/Orthic-Labs/sellright/engine/internal/content"
	"github.com/Orthic-Labs/sellright/engine/internal/fulfilment/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/orders"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Delivery selects what one pass may mark as delivered.
type Delivery struct {
	Apply     bool // false counts and changes nothing
	Days      float64
	Batches   int  // how many batches of 200 orders at most; 0 is 1
	MaxOrders int  // 0: no limit
	Exact     bool // a dry run counts everything, not one batch
}

// DeliveredOrder is an order whose shipments are all old enough.
type DeliveredOrder struct {
	Code         string  `json:"code"`
	TrackingCode *string `json:"trackingCode"` // of all its shipments
	Carrier      *string `json:"carrier"`
	ShippedAt    string  `json:"shippedAt"`

	id string
}

// Delivered is the outcome of Deliver. Count is orders, Sample the first 25.
type Delivered struct {
	Count  int
	Sample []DeliveredOrder
	Cutoff time.Time
}

// deliverable: everything on the order shipped, each shipment with a tracking number, none waiting or delivered, and the
// newest older than the cutoff ($2). $1 is the store.
const deliverable = `o.store_id = $1 AND o.state IN ('Paid', 'PartiallyRefunded') AND o.deleted_at IS NULL
	AND EXISTS (SELECT 1 FROM fulfillment f WHERE f.order_id = o.id AND f.state = 'Shipped')
	AND NOT EXISTS (SELECT 1 FROM fulfillment f WHERE f.order_id = o.id AND f.state NOT IN ('Shipped', 'Cancelled'))
	AND NOT EXISTS (SELECT 1 FROM fulfillment f WHERE f.order_id = o.id AND f.state = 'Shipped' AND btrim(coalesce(f.tracking_code, '')) = '')
	AND NOT EXISTS (SELECT 1 FROM order_line ol WHERE ol.order_id = o.id AND ol.quantity - ol.cancelled_qty > ol.fulfilled_qty)
	AND (SELECT max(f.updated_at) FROM fulfillment f WHERE f.order_id = o.id AND f.state = 'Shipped') <= $2`

const deliverableSQL = `SELECT o.id::text, o.code, (SELECT max(f.updated_at) FROM fulfillment f WHERE f.order_id = o.id AND f.state = 'Shipped') AS shipped_at,
	(SELECT string_agg(DISTINCT f.tracking_code, ', ') FROM fulfillment f WHERE f.order_id = o.id AND f.state = 'Shipped'),
	(SELECT string_agg(DISTINCT f.carrier, ', ') FROM fulfillment f WHERE f.order_id = o.id AND f.state = 'Shipped')
	FROM "order" o WHERE ` + deliverable + ` ORDER BY shipped_at, o.id LIMIT $3`

// Deliver marks old shipments as delivered and asks their customers for a review. It may run twice at once: a pass skips
// orders another holds, and acts only on those whose shipments it moved itself, so nobody is asked twice.
func (s *Service) Deliver(ctx context.Context, storeID string, in Delivery) (*Delivered, error) {
	if !(in.Days > 0) {
		return nil, errors.New("days must be a positive number")
	}
	out := &Delivered{Sample: []DeliveredOrder{}, Cutoff: time.Now().Add(-time.Duration(in.Days * float64(24*time.Hour))).Truncate(time.Millisecond)}
	for range max(1, in.Batches) {
		limit := 200
		if in.MaxOrders > 0 {
			if limit = min(limit, in.MaxOrders-out.Count); limit <= 0 {
				break
			}
		}
		var claimed, moved []DeliveredOrder
		if err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			sql := deliverableSQL
			if in.Apply {
				sql += " FOR UPDATE OF o SKIP LOCKED"
			}
			if claimed, err = readDeliverable(ctx, tx, sql, out.Cutoff, limit); err != nil || !in.Apply || len(claimed) == 0 {
				moved = claimed
				return err
			}
			moved, err = s.moveDelivered(ctx, tx, claimed, in.Days)
			return err
		}); err != nil {
			return nil, err
		}
		out.Count += len(moved)
		out.Sample = append(out.Sample, moved[:min(len(moved), 25-len(out.Sample))]...)
		if !in.Apply || len(claimed) < limit {
			break
		}
	}
	if !in.Apply && in.Exact {
		if err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
			return tx.QueryRow(ctx, `SELECT count(*) FROM "order" o WHERE `+deliverable, tx.StoreID(), out.Cutoff).Scan(&out.Count)
		}); err != nil {
			return nil, err
		}
		if in.MaxOrders > 0 {
			out.Count = min(out.Count, in.MaxOrders)
		}
	}
	return out, nil
}

func readDeliverable(ctx context.Context, tx *tenancy.Tx, sql string, cutoff time.Time, limit int) (out []DeliveredOrder, err error) {
	rows, err := tx.Query(ctx, sql, tx.StoreID(), cutoff, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var o DeliveredOrder
		var at time.Time
		if err := rows.Scan(&o.id, &o.Code, &at, &o.TrackingCode, &o.Carrier); err != nil {
			return nil, err
		}
		o.ShippedAt = iso(at)
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *Service) moveDelivered(ctx context.Context, tx *tenancy.Tx, claimed []DeliveredOrder, days float64) (moved []DeliveredOrder, err error) {
	ids := make([]string, len(claimed))
	for i, o := range claimed {
		ids[i] = o.id
	}
	rows, err := tx.Query(ctx, "UPDATE fulfillment SET state = 'Delivered', updated_at = now() WHERE order_id = ANY($1::text[]::uuid[]) AND store_id = $2 AND state = 'Shipped' RETURNING order_id::text", ids, tx.StoreID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	mine := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		mine[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, o := range claimed {
		if mine[o.id] {
			moved = append(moved, o)
		}
	}
	for _, o := range moved {
		if err := record(ctx, tx, audit{actor: "system:auto-deliver", entity: "order", id: o.id, action: "auto_delivered", to: delivered, data: map[string]any{"days": days}}); err != nil {
			return nil, err
		}
	}
	return moved, s.askForReviews(ctx, tx, moved)
}

// askForReviews mails each customer once per order, when the store takes reviews and something on the order has a page.
func (s *Service) askForReviews(ctx context.Context, tx *tenancy.Tx, list []DeliveredOrder) error {
	if len(list) == 0 {
		return nil
	}
	var st content.Store
	if err := tx.QueryRow(ctx, "SELECT name, config FROM store WHERE id = $1", tx.StoreID()).Scan(&st.Name, &st.Config); err != nil {
		return err
	}
	if !catalog.ReviewSettingsFromConfig(st.Config).Enabled {
		return nil
	}
	seo := content.SEOFor(&st)
	for _, d := range list {
		o := order{id: d.id}
		if err := tx.QueryRow(ctx, `SELECT customer_id::text, metadata FROM "order" WHERE id = $1 AND store_id = $2`, d.id, tx.StoreID()).Scan(&o.customerID, &o.metadata); err != nil {
			return err
		}
		to, err := o.recipient(ctx, tx)
		if err != nil {
			return err
		}
		if to == "" {
			continue
		}
		lines, err := orders.Lines(ctx, tx, d.id)
		if err != nil {
			return err
		}
		m := mail.ReviewRequest{OrderID: d.id, Code: d.Code, Recipient: to, StoreName: st.Name, StoreConfig: st.Config}
		seen := map[string]bool{}
		for _, l := range lines[d.id] {
			slug, name := text(l.ProductSlug), l.Name
			if l.ProductName != nil {
				name = *l.ProductName
			}
			if slug != "" && !seen[slug] {
				seen[slug] = true
				m.Items = append(m.Items, mail.Reviewable{Name: name, Path: seo.ProductPath(slug)})
			}
		}
		if len(m.Items) == 0 {
			continue
		}
		if _, err := s.Mail.SendReviewRequest(ctx, tx, m); err != nil {
			return err
		}
	}
	return nil
}

// DeliverNow is POST /v1/admin/jobs/auto-deliver: the pass the scheduler runs, started by staff. It is a dry run unless
// the request says otherwise.
func (s *Service) DeliverNow(w http.ResponseWriter, r *http.Request) error {
	b, err := body(r, reqin.Shape(field("dryRun", reqin.Default(reqin.Bool(), true)), field("days", reqin.Optional(reqin.Int(reqin.AtLeast(1), reqin.AtMost(365)))),
		field("maxOrders", reqin.Optional(reqin.Int(reqin.AtLeast(1), reqin.AtMost(1000))))))
	if err != nil {
		return err
	}
	admin, st, err := s.staff(r, write, "")
	if err != nil {
		return err
	}
	in := Delivery{Apply: !b.Flag("dryRun"), Days: s.DeliveredAfterDays, Batches: 25, MaxOrders: int(b.Int("maxOrders")), Exact: b.Flag("dryRun")}
	if b.Has("days") {
		in.Days = float64(b.Int("days"))
	}
	done, err := s.Deliver(r.Context(), st.StoreID, in)
	if err != nil {
		return err
	}
	var most *int64
	if b.Has("maxOrders") {
		most = ptr(b.Int("maxOrders"))
	}
	if in.Apply {
		if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
			return record(ctx, tx, audit{actor: admin.Email, entity: "store", id: st.StoreID, action: "auto_deliver_run", data: struct {
				Days      float64 `json:"days"`
				MaxOrders *int64  `json:"maxOrders"`
				Delivered int     `json:"delivered"`
			}{in.Days, most, done.Count}})
		}); err != nil {
			return err
		}
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		DryRun    bool             `json:"dryRun"`
		Days      float64          `json:"days"`
		MaxOrders *int64           `json:"maxOrders,omitempty"`
		Cutoff    string           `json:"cutoff"`
		Count     int              `json:"count"`
		Sample    []DeliveredOrder `json:"sample"`
	}{!in.Apply, in.Days, most, iso(done.Cutoff), done.Count, done.Sample})
}
