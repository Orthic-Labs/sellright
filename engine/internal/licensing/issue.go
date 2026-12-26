package licensing

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

func newUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}

// Mint is a licence made outside an order: for a creator, as compensation, or as a trial. Orders issue theirs through
// package effects.
type Mint struct {
	App                     string
	Seats                   int64
	UpdatesUntil, ExpiresAt *time.Time // nil: for good
	CustomerID              *string
	Key                     string // "": a new one
	Metadata                json.RawMessage
	// IssuedBy and Reason are required: nobody bought this licence, so the row must say who made it and why.
	IssuedBy, Reason string
}

// Mint writes the licence and returns its id and key.
func (s *Service) Mint(ctx context.Context, tx *tenancy.Tx, m Mint) (id, key string, err error) {
	if jsnum.Trim(m.IssuedBy) == "" || jsnum.Trim(m.Reason) == "" {
		return "", "", errors.New("orderless license issuance requires explicit provenance (issuedBy + reason)")
	}
	if key = m.Key; key == "" {
		key = NewLicenseKey(m.App)
	}
	if s.Rules.Devices[m.App].PooledSeats {
		m.Seats = 0
	}
	metadata, err := s.Rules.stamp(m.App, m.Metadata)
	if err != nil {
		return "", "", err
	}
	err = tx.QueryRow(ctx, `INSERT INTO license (store_id, customer_id, source, issued_by, issue_reason, app_key, license_key, seats, updates_until, expires_at, metadata)
		VALUES ($1, $2, 'admin', $3, $4, $5, $6, $7, $8, $9, $10::text::jsonb) RETURNING id::text`,
		tx.StoreID(), m.CustomerID, m.IssuedBy, m.Reason, m.App, key, m.Seats, m.UpdatesUntil, m.ExpiresAt, jsonText(metadata)).Scan(&id)
	return id, key, err
}

// jsonText binds JSON as text; an absent value and a JSON null are both SQL NULL.
func jsonText(raw json.RawMessage) *string {
	if t := strings.TrimSpace(string(raw)); t != "" && t != "null" {
		return &t
	}
	return nil
}

// Change is the outcome of revoking or restoring a licence.
type Change struct {
	Found   bool
	Expired bool // a restore was refused: the licence ended meanwhile
	Changed bool // false: it was in that state already
	Devices int  // how many devices lost their seat
}

func (s *Service) change(ctx context.Context, tx *tenancy.Tx, id, actor, action, from, to string, data map[string]any, now time.Time) error {
	b, err := jsonx.Marshal(data)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_log (store_id, actor, entity, entity_id, action, from_state, to_state, data, at) VALUES ($1, $2, 'license', $3, $4, $5, $6, $7::text::jsonb, $8)`,
		tx.StoreID(), actor, id, action, from, to, string(b), now)
	return err
}

func lockState(ctx context.Context, tx *tenancy.Tx, id string) (status string, expiresAt *time.Time, found bool, err error) {
	err = tx.QueryRow(ctx, "SELECT status::text, expires_at FROM license WHERE id = $1 AND store_id = $2 FOR UPDATE", id, tx.StoreID()).Scan(&status, &expiresAt)
	if tenancy.NoRows(err) {
		return "", nil, false, nil
	}
	return status, expiresAt, err == nil, err
}

// Revoke ends a licence and every seat on it. The seats stay as rows with their generation raised, so that no lease
// they hold can be renewed. reason may be nil.
func (s *Service) Revoke(ctx context.Context, tx *tenancy.Tx, id, actor string, reason *string) (Change, error) {
	status, _, found, err := lockState(ctx, tx, id)
	if err != nil || !found || status == "revoked" {
		return Change{Found: found}, err
	}
	now := s.now()
	if _, err := tx.Exec(ctx, "UPDATE license SET status = 'revoked', updated_at = $3 WHERE id = $1 AND store_id = $2", id, tx.StoreID(), now); err != nil {
		return Change{}, err
	}
	n, err := tx.Exec(ctx, `UPDATE license_activation SET state = 'revoked', revoked_at = $3, updated_at = $3, generation = generation + 1
		WHERE store_id = $1 AND license_id = $2 AND state = 'active'`, tx.StoreID(), id, now)
	if err != nil {
		return Change{}, err
	}
	return Change{Found: true, Changed: true, Devices: int(n)}, s.change(ctx, tx, id, actor, "revoke", status, "revoked", map[string]any{"reason": reason, "revokedActivations": n}, now)
}

// RevokedByStaff reports whether staff revoked this licence and have not restored it since. The log of changes has only what
// staff did: refunds and the App Store are not in it.
func RevokedByStaff(ctx context.Context, tx *tenancy.Tx, id string) (bool, error) {
	var last string
	err := tx.QueryRow(ctx, `SELECT action FROM audit_log WHERE entity = 'license' AND entity_id = $1 AND store_id = $2 AND action IN ('revoke', 'restore') ORDER BY at DESC, id DESC LIMIT 1`,
		id, tx.StoreID()).Scan(&last)
	if tenancy.NoRows(err) {
		return false, nil
	}
	return last == "revoke", err
}

// Restore makes a licence active again, unless its time is up. The devices have to activate again.
func (s *Service) Restore(ctx context.Context, tx *tenancy.Tx, id, actor string, reason *string) (Change, error) {
	status, expiresAt, found, err := lockState(ctx, tx, id)
	if err != nil || !found || status == "active" {
		return Change{Found: found}, err
	}
	now := s.now()
	if expiresAt != nil && !expiresAt.Truncate(time.Millisecond).After(now) {
		return Change{Found: true, Expired: true}, nil
	}
	if _, err := tx.Exec(ctx, "UPDATE license SET status = 'active', updated_at = $3 WHERE id = $1 AND store_id = $2", id, tx.StoreID(), now); err != nil {
		return Change{}, err
	}
	return Change{Found: true, Changed: true}, s.change(ctx, tx, id, actor, "restore", status, "active", map[string]any{"reason": reason}, now)
}

// EditedLine is an order line as an edit wants it.
type EditedLine struct {
	ID        string
	VariantID *string
	Quantity  int64
}

// StrandedByEdit returns the lines an order edit may not make as proposed, because a licence would outlive what was
// paid for: a line with more live licences than its new quantity, and a line that ever had a licence and would now sell
// something else. The second counts revoked licences too, since issuing counts every licence a line ever had and would
// give the customer nothing for the new product.
func StrandedByEdit(ctx context.Context, tx *tenancy.Tx, orderID string, proposed []EditedLine) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT x.order_line_id::text, count(*) FILTER (WHERE x.status <> 'revoked'), l.id IS NOT NULL, l.variant_id::text
		FROM license x LEFT JOIN order_line l ON l.id = x.order_line_id AND l.store_id = x.store_id AND l.order_id = x.order_id
		WHERE x.store_id = $1 AND x.order_id = $2 AND x.source = 'order' AND x.order_line_id IS NOT NULL GROUP BY 1, 3, 4 ORDER BY 1`, tx.StoreID(), orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		var live int64
		var exists bool
		var variant *string
		if err := rows.Scan(&id, &live, &exists, &variant); err != nil {
			return nil, err
		}
		i := slices.IndexFunc(proposed, func(p EditedLine) bool { return p.ID == id })
		moved := i >= 0 && exists && text(variant) != text(proposed[i].VariantID)
		if moved || live > 0 && (i < 0 || proposed[i].Quantity < live) {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}

func text(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
