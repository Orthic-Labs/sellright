package effects

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Now is the current time at the precision the TypeScript engine stores.
func Now() time.Time { return time.Now().Truncate(time.Millisecond) }

const day = 24 * time.Hour

// Gate is asked just before new licence rows are inserted, and only then. ok false inserts nothing.
type Gate func(ctx context.Context) (metadataPatch map[string]any, ok bool, err error)

// Issue names the order whose licences are due.
type Issue struct {
	OrderID    string
	CustomerID *string
	PaidAt     time.Time
	Gate       Gate // nil: no gate
}

// EntitlementBearing is the one rule for "buying this variant grants a licence".
func EntitlementBearing(fulfillmentType string, appKey *string) bool {
	switch fulfillmentType {
	case "digital_download", "license", "update_pass":
		return appKey != nil && *appKey != ""
	}
	return false
}

// IssueLicences issues what the order's lines are still short of and returns how many rows it added. The count is per
// line, so a line of two with one licence gets one more, and a repeat adds none. It takes the order row lock: two
// settlements must not both see a missing licence.
func (s *Service) IssueLicences(ctx context.Context, tx *tenancy.Tx, in Issue) (int, error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM "order" WHERE id = $1 AND store_id = $2 FOR UPDATE`, in.OrderID, tx.StoreID()); err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, `SELECT l.id::text, l.quantity - l.edit_removed_qty, v.fulfillment_type::text, v.app_key, v.license_seats, v.updates_duration_days,
		v.license_duration_days, v.metafields, (SELECT count(*) FROM license x WHERE x.order_line_id = l.id AND x.store_id = $2)
		FROM order_line l JOIN product_variant v ON v.id = l.variant_id WHERE l.order_id = $1 AND l.store_id = $2`, in.OrderID, tx.StoreID())
	if err != nil {
		return 0, err
	}
	type grant struct {
		lineID, app      string
		seats            int64
		updates, licence *int64
		metadata         json.RawMessage
	}
	var due []grant
	for rows.Next() {
		var g grant
		var quantity, existing int64
		var kind string
		var app *string
		var seats *int64
		if err := rows.Scan(&g.lineID, &quantity, &kind, &app, &seats, &g.updates, &g.licence, &g.metadata, &existing); err != nil {
			rows.Close()
			return 0, err
		}
		if !EntitlementBearing(kind, app) {
			continue
		}
		g.app, g.seats = *app, 1
		if seats != nil {
			g.seats = *seats
		}
		for range quantity - existing {
			due = append(due, g)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(due) == 0 {
		return 0, err
	}
	var patch map[string]any
	if in.Gate != nil {
		p, ok, err := in.Gate(ctx)
		if err != nil || !ok {
			return 0, err
		}
		patch = p
	}
	for _, g := range due {
		metadata := g.metadata
		device, pooled := s.cfg.DevicePolicies[g.app]
		if pooled || patch != nil {
			m := object(g.metadata)
			if m == nil {
				m = map[string]any{}
			}
			if pooled {
				m["device_policy"] = device.Marker
			}
			for k, v := range patch {
				m[k] = v
			}
			if metadata, err = jsonx.Marshal(m); err != nil {
				return 0, err
			}
		}
		if device.PooledSeats {
			g.seats = 0
		}
		key, err := newLicenceKey(g.app)
		if err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO license (store_id, customer_id, order_id, order_line_id, app_key, license_key, seats, updates_until, expires_at, metadata)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::text::jsonb)`, tx.StoreID(), in.CustomerID, in.OrderID, g.lineID, g.app, key, g.seats,
			after(in.PaidAt, g.updates), after(in.PaidAt, g.licence), nullJSON(metadata)); err != nil {
			return 0, err
		}
	}
	return len(due), nil
}

func newLicenceKey(app string) (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "SR-" + strings.ToUpper(app) + "-" + strings.ToUpper(hex.EncodeToString(b)), nil
}

func after(from time.Time, days *int64) *time.Time {
	if days == nil {
		return nil
	}
	t := from.Add(time.Duration(*days) * day)
	return &t
}

func nullJSON(raw json.RawMessage) *string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	s := string(raw)
	return &s
}

// PatchLicences merges patch into the metadata of every licence of the order, new and old.
func PatchLicences(ctx context.Context, tx *tenancy.Tx, orderID string, patch map[string]any) error {
	b, err := jsonx.Marshal(patch)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE license SET metadata = CASE WHEN jsonb_typeof(metadata) = 'object' THEN metadata ELSE '{}'::jsonb END || $3::text::jsonb
		WHERE store_id = $1 AND order_id = $2`, tx.StoreID(), orderID, string(b))
	return err
}

// ReconcileLicences brings licences in line with an edited order: it revokes those whose line has nothing left, then
// issues what is missing. in.Gate can stop only the issuing. The caller holds the order's lock set, which already locked
// every licence.
func (s *Service) ReconcileLicences(ctx context.Context, tx *tenancy.Tx, in Issue) (issued, revoked int, err error) {
	const stranded = `FROM license WHERE store_id = $1 AND order_id = $2 AND source = 'order' AND status <> 'revoked'
		AND EXISTS (SELECT 1 FROM order_line ol WHERE ol.id = license.order_line_id AND ol.store_id = $1 AND ol.quantity - ol.edit_removed_qty <= 0)`
	rows, err := tx.Query(ctx, "SELECT id::text "+stranded, tx.StoreID(), in.OrderID)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return 0, 0, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	now := Now()
	slices.Sort(ids)
	for _, id := range ids { // one at a time, in id order: an unordered multi-row update can deadlock
		if _, err := tx.Exec(ctx, "UPDATE license SET status = 'revoked', updated_at = $3 WHERE id = $1 AND store_id = $2", id, tx.StoreID(), now); err != nil {
			return 0, 0, err
		}
		if _, err := tx.Exec(ctx, `UPDATE license_activation SET state = 'revoked', revoked_at = $3, updated_at = $3, generation = generation + 1
			WHERE license_id = $1 AND store_id = $2 AND state = 'active'`, id, tx.StoreID(), now); err != nil {
			return 0, 0, err
		}
	}
	issued, err = s.IssueLicences(ctx, tx, in)
	return issued, len(ids), err
}

// ExtendEntitlement adds one cycle to the later of the current end and now: renewing early adds time, renewing after a
// lapse starts from now. nil days is perpetual and has no end.
func ExtendEntitlement(current *time.Time, days *int64, now time.Time) *time.Time {
	base := now
	if current != nil && current.After(now) {
		base = *current
	}
	return after(base, days)
}
