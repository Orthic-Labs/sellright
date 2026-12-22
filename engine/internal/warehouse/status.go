package warehouse

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Issue is an order that did not reach the warehouse, or whose shipment was refused here.
type Issue struct {
	Code     string  `json:"code"`
	PlacedAt *string `json:"placedAt"`
	Problem  string  `json:"problem"` // rejected, failed, retrying, not_sent, on_hold, tracking_refused
	Detail   *string `json:"detail"`
}

// notSentAfter is how long an order may be due before it counts as not sent.
const notSentAfter = 30 * time.Minute

func (s *Service) issues(ctx context.Context, storeID string, now time.Time) ([]Issue, error) {
	since := time.Unix(0, 0)
	if s.cfg.OrdersSince != nil {
		since = *s.cfg.OrdersSince
	}
	out := []Issue{}
	err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, `SELECT o.code, o.placed_at, coalesce(o.metadata->'veracore'->>'status', ''), coalesce((o.metadata->'veracore'->>'tries')::int, 0), o.metadata->'veracore'->>'detail',
			coalesce(o.metadata->>'warehouseHold', 'false') = 'true', nullif(btrim(o.metadata->>'warehouseOrderId'), '') IS NOT NULL,
			coalesce(o.metadata->'veracoreTracking'->>'status', '') = 'refused', o.metadata->'veracoreTracking'->>'detail'
			FROM "order" o WHERE o.store_id = $1 AND o.state IN ('Paid', 'PartiallyRefunded') AND o.deleted_at IS NULL AND NOT o.is_demo AND NOT o.is_pre_order
			AND o.placed_at IS NOT NULL AND o.placed_at >= $2
			AND EXISTS (SELECT 1 FROM order_line l WHERE l.order_id = o.id AND l.quantity - l.cancelled_qty - l.fulfilled_qty > 0)
			AND EXISTS (SELECT 1 FROM payment_attempt pa WHERE pa.order_id = o.id AND pa.status = 'settled' AND pa.mode = 'live') ORDER BY o.placed_at`, tx.StoreID(), since)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var i Issue
			var placed time.Time
			var status string
			var tries int
			var detail, trackingDetail *string
			var onHold, mapped, refused bool
			if err := rows.Scan(&i.Code, &placed, &status, &tries, &detail, &onHold, &mapped, &refused, &trackingDetail); err != nil {
				return err
			}
			switch {
			case refused:
				i.Problem, i.Detail = "tracking_refused", trackingDetail
			case onHold:
				i.Problem = "on_hold"
			case mapped:
				continue
			case status == refusedState, status == failedState:
				i.Problem, i.Detail = status, detail
			case status == asking && tries >= 2:
				i.Problem, i.Detail = "retrying", detail
			case status == "" && placed.Before(now.Add(-notSentAfter)):
				i.Problem = "not_sent"
			default:
				continue
			}
			i.PlacedAt = jsval.ISOOrNil(&placed)
			out = append(out, i)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Service) newest(ctx context.Context, storeID string) (report json.RawMessage, err error) {
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		var data *string
		err := tx.QueryRow(ctx, "SELECT data::text FROM audit_log WHERE store_id = $1 AND id = ("+newestReport+")", tx.StoreID()).Scan(&data)
		if tenancy.NoRows(err) {
			return nil
		}
		if err == nil {
			report, err = jsval.Canonical(data)
		}
		return err
	})
	return report, err
}

// IssueCount is what the dashboard shows, or nil for a store without a warehouse sync.
func (s *Service) IssueCount(ctx context.Context, storeID, slug string) (*int64, error) {
	if s.cfg == nil || s.cfg.StoreSlug != slug {
		return nil, nil
	}
	list, err := s.issues(ctx, storeID, time.Now())
	if err != nil {
		return nil, err
	}
	raw, err := s.newest(ctx, storeID)
	if err != nil {
		return nil, err
	}
	var last StockReport
	_ = json.Unmarshal(raw, &last)
	n := int64(len(list) + len(last.SKUIssues))
	if last.Stopped != "" {
		n++
	}
	return &n, nil
}

// Routes are the handlers by method and path. They expect the admin middleware in front of them.
func (s *Service) Routes() map[string]func(http.ResponseWriter, *http.Request) error {
	return map[string]func(http.ResponseWriter, *http.Request) error{"GET /v1/admin/warehouse": s.Status}
}

// Status is GET /v1/admin/warehouse.
func (s *Service) Status(w http.ResponseWriter, r *http.Request) error {
	admin, _, err := s.Auth.RequireAdmin(r)
	if err != nil {
		return err
	}
	st, err := auth.RequireStore(admin, r)
	if err != nil {
		return err
	}
	out := struct {
		Enabled      bool            `json:"enabled"`
		StockApplied bool            `json:"stockApplied"`
		Orders       []Issue         `json:"orders"`
		Stock        json.RawMessage `json:"stock"`
	}{Orders: []Issue{}}
	if s.cfg != nil && s.cfg.StoreSlug == st.Slug {
		out.Enabled, out.StockApplied = true, s.cfg.StockApply
		if out.Orders, err = s.issues(r.Context(), st.StoreID, time.Now()); err != nil {
			return err
		}
		if out.Stock, err = s.newest(r.Context(), st.StoreID); err != nil {
			return err
		}
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}
