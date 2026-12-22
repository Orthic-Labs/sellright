package licensing

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Device asks for a lease. Its id arrives hashed: the raw one never leaves the device.
type Device struct {
	DeviceIDHash string
	Platform     string
	Label        *string
	Ext          map[string]json.RawMessage
	Offered      []int
}

// Leased is the answer to a lease request. ActivationToken is set for a new lease only.
type Leased struct {
	Refusal                       Refusal
	Reason                        string
	Lease                         Lease
	ActivationID, ActivationToken string
}

// storedClass is the device class older readers expect beside a platform.
func storedClass(platform string) string {
	switch platform {
	case "macos":
		return "mac"
	case "ios", "ipados":
		return "iphone"
	case "watchos":
		return "watch"
	}
	return platform // windows and android are their own class
}

func (l *License) endedAt(now time.Time) bool { return l.ExpiresAt != nil && !l.ExpiresAt.After(now) }

// IssueLease gives a device a seat and a signed lease on it. Asking again for the same device renews its seat. The pool
// follows from the platform, and a platform whose pool takes no seat is refused, so that no device is ever uncounted.
func (s *Service) IssueLease(ctx context.Context, tx *tenancy.Tx, app, key string, in Device) (out Leased, err error) {
	now := s.now()
	pool := s.Rules.pool(app, in.Platform)
	if pool == "" {
		return Leased{Refusal: PlatformRejected, Reason: fmt.Sprintf(`unknown platform "%s"`, in.Platform)}, nil
	}
	if !s.Rules.leasable(app, pool) {
		return Leased{Refusal: PlatformRejected, Reason: fmt.Sprintf(`platform "%s" resolves to a companion pool — companion devices do not activate a license directly`, in.Platform)}, nil
	}
	l, err := lockLicense(ctx, tx, app, key)
	if err != nil {
		return out, err
	}
	if l == nil || !l.active() || l.endedAt(now) {
		return Leased{Refusal: NotFound}, nil
	}
	d, err := s.Rules.authorize(ctx, tx, Request{Path: PathLeaseIssue, License: *l, Platform: in.Platform, Pool: &pool, Ext: in.Ext, Now: now})
	if err != nil {
		return out, err
	}
	switch d.Verdict {
	case Allow:
	case RejectedPlatform:
		return Leased{Refusal: PlatformRejected, Reason: d.Reason}, nil
	default:
		return Leased{Refusal: NotFound}, nil
	}
	_, pooled := s.Rules.Devices[app]
	unlimited := l.Seats <= 0 && !s.Rules.bounded(app, l.Seats, l.Metadata)
	if f := s.Rules.Policy.LeaseUnlimited; f != nil && f(app, l.Seats, l.Metadata, pool) {
		unlimited = true
	}
	all, err := seats(ctx, tx, l.ID)
	if err != nil {
		return out, err
	}
	var same *seat
	used := 0
	for i := range all {
		x := &all[i]
		if x.hash == in.DeviceIDHash {
			same = x
		}
		if x.state == "active" && (!pooled || x.pool != nil && *x.pool == pool) {
			used++
		}
	}
	live := same != nil && same.state == "active"
	limit := l.Seats
	if pooled {
		if c := s.Rules.cap(app, pool); c != math.MaxInt {
			limit = int64(c)
		} else {
			limit = math.MaxInt64
		}
	}
	moves := pooled && live && (same.pool == nil || *same.pool != pool)
	if !unlimited && (!live || moves) && int64(used) >= limit {
		return Leased{Refusal: Full}, nil
	}
	out.ActivationToken = NewActivationToken()
	leaseID, err := newUUID()
	if err != nil {
		return out, err
	}
	ttl, grace := s.Rules.leaseSeconds(app)
	expires := now.Add(time.Duration(ttl) * time.Second)
	if same == nil {
		err = tx.QueryRow(ctx, `INSERT INTO license_activation (store_id, license_id, app_key, device_id_hash, activation_token_hash, device_label, platform, pool, device_class, state,
			lease_id, lease_issued_at, lease_expires_at, lease_grace_seconds) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'active', $10, $11, $12, $13) RETURNING id::text`,
			tx.StoreID(), l.ID, app, in.DeviceIDHash, HashToken(out.ActivationToken), in.Label, in.Platform, pool, storedClass(in.Platform), leaseID, now, expires, grace).Scan(&out.ActivationID)
	} else {
		// A device that comes back keeps its row and its generation, so a lease it held before stays recognisably old. A live
		// one also keeps its label when it sends none.
		out.ActivationID = same.id
		_, err = tx.Exec(ctx, `UPDATE license_activation SET activation_token_hash = $3, platform = $4, pool = $5, device_class = $6,
			device_label = CASE WHEN $7 THEN coalesce($8, device_label) ELSE $8 END, removed_at = CASE WHEN $7 THEN removed_at END, state = 'active',
			lease_id = $9, lease_issued_at = $10, lease_expires_at = $11, lease_grace_seconds = $12, last_seen_at = $10, updated_at = $10 WHERE id = $1 AND store_id = $2`,
			same.id, tx.StoreID(), HashToken(out.ActivationToken), in.Platform, pool, storedClass(in.Platform), live, in.Label, leaseID, now, expires, grace)
	}
	if err != nil {
		return out, err
	}
	out.Lease = Lease{LeaseID: leaseID, DeviceIDHash: in.DeviceIDHash, Pool: &pool, IssuedAt: jsval.ISO(now), ExpiresAt: jsval.ISO(expires), GraceSeconds: grace}
	if same != nil {
		out.Lease.Generation = same.generation
	}
	return out, s.seal(&out.Lease, *l, PathLeaseIssue, in.Offered, now)
}

// seal adds the signed token and the signature.
func (s *Service) seal(lease *Lease, l License, path Path, offered []int, now time.Time) error {
	lease.Scope = s.Rules.scope(path, l.App, l.Metadata, lease.Pool)
	tier, features, err := s.Rules.Unlocked(l.App, l.Metadata)
	if err != nil {
		return err
	}
	if tier != "" {
		e := Entitlement{LicenseID: l.ID, App: l.App, Tier: tier, Features: features, DeviceID: lease.DeviceIDHash, Scope: lease.Scope, Offered: offered}
		if l.ExpiresAt != nil {
			end := unix(*l.ExpiresAt)
			e.ExpiresAt = &end
		}
		token, err := s.Signer.Sign(e, now)
		if err != nil {
			return err
		}
		if token != "" {
			lease.Entitlement = &token
		}
	}
	return s.Signer.signLease(lease)
}

// RenewLease extends a device's lease under a new lease id. A device can hold an older id than the stored one, because
// an answer was lost or a backup was restored, and shipped apps read "not found" as revoked. So when no row has the
// presented id, the device's one live seat is renewed; with several the request does not say which licence it means.
// Renewing never adds a seat and never changes a generation.
func (s *Service) RenewLease(ctx context.Context, tx *tenancy.Tx, app, deviceIDHash, leaseID string, ext map[string]json.RawMessage, offered []int) (out Leased, err error) {
	now := s.now()
	type held struct {
		id, licenseID, state string
		pool, lease          *string
		generation           int64
	}
	// Every row of the device is locked, in id order, before deciding: renewals of one device take turns.
	rows, err := tx.Query(ctx, `SELECT id::text, license_id::text, state, pool, generation, lease_id::text FROM license_activation
		WHERE store_id = $1 AND app_key = $2 AND device_id_hash = $3 ORDER BY id FOR UPDATE`, tx.StoreID(), app, deviceIDHash)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var exact *held
	var live []held
	any := false
	for rows.Next() {
		var h held
		if err := rows.Scan(&h.id, &h.licenseID, &h.state, &h.pool, &h.generation, &h.lease); err != nil {
			return out, err
		}
		any = true
		if exact == nil && h.lease != nil && *h.lease == leaseID {
			exact = &h
		}
		if h.state == "active" {
			live = append(live, h)
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	switch {
	case !any, exact == nil && len(live) > 1:
		return Leased{Refusal: NotFound}, nil
	case exact == nil && len(live) == 1:
		exact = &live[0]
	case exact == nil || exact.state != "active":
		return Leased{Refusal: Revoked}, nil
	}
	var l License
	err = tx.QueryRow(ctx, "SELECT "+licenseColumns+" FROM license l WHERE l.id = $1 AND l.store_id = $2 LIMIT 1", exact.licenseID, tx.StoreID()).Scan(l.targets()...)
	if err != nil && !tenancy.NoRows(err) {
		return out, err
	}
	l.trim()
	if err != nil || !l.active() || l.endedAt(now) {
		return Leased{Refusal: Revoked}, nil
	}
	d, err := s.Rules.authorize(ctx, tx, Request{Path: PathLeaseRenew, License: l, Pool: exact.pool, Ext: ext, Now: now})
	if err != nil {
		return out, err
	}
	if d.Verdict != Allow {
		return Leased{Refusal: Revoked}, nil
	}
	next, err := newUUID()
	if err != nil {
		return out, err
	}
	ttl, grace := s.Rules.leaseSeconds(l.App)
	expires := now.Add(time.Duration(ttl) * time.Second)
	if _, err := tx.Exec(ctx, `UPDATE license_activation SET lease_id = $3, lease_issued_at = $4, lease_expires_at = $5, lease_grace_seconds = $6, last_seen_at = $4, updated_at = $4
		WHERE id = $1 AND store_id = $2`, exact.id, tx.StoreID(), next, now, expires, grace); err != nil {
		return out, err
	}
	out.ActivationID = exact.id
	out.Lease = Lease{LeaseID: next, DeviceIDHash: deviceIDHash, Pool: exact.pool, IssuedAt: jsval.ISO(now), ExpiresAt: jsval.ISO(expires), GraceSeconds: grace, Generation: exact.generation}
	return out, s.seal(&out.Lease, l, PathLeaseRenew, offered, now)
}

// RevokeDevice takes a device's seat away from outside. The row stays, with its generation raised, so a lease or token
// it still holds can be told from a later one. false: no such device on this licence.
func (s *Service) RevokeDevice(ctx context.Context, tx *tenancy.Tx, licenseID, activationID string) (bool, error) {
	n, err := tx.Exec(ctx, `UPDATE license_activation SET state = 'revoked', revoked_at = $4, updated_at = $4, generation = generation + 1
		WHERE id = $1 AND store_id = $2 AND license_id = $3`, activationID, tx.StoreID(), licenseID, s.now())
	return n > 0, err
}

// RemoveDevice gives up a device's own seat. It needs the exact lease id, so a removal that was queued offline and sent
// late cannot undo a newer activation of the same device.
func (s *Service) RemoveDevice(ctx context.Context, tx *tenancy.Tx, app, deviceIDHash, leaseID string) error {
	_, err := tx.Exec(ctx, `UPDATE license_activation SET state = 'removed', removed_at = $5, updated_at = $5, generation = generation + 1
		WHERE store_id = $1 AND app_key = $2 AND device_id_hash = $3 AND lease_id = $4 AND state = 'active'`, tx.StoreID(), app, deviceIDHash, leaseID, s.now())
	return err
}
