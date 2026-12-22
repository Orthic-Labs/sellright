package licensing

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// License is a stored licence. Times are cut to milliseconds, the precision the other engine compares them in.
type License struct {
	ID, StoreID, App, Key, Status string
	Seats                         int64 // 0 or less: any number of devices
	ExpiresAt, UpdatesUntil       *time.Time
	Metadata                      json.RawMessage
	CreatedAt                     time.Time
}

const licenseColumns = "l.id::text, l.store_id::text, l.app_key, l.license_key, l.status::text, l.seats, l.expires_at, l.updates_until, l.metadata, l.created_at"

func (l *License) targets() []any {
	return []any{&l.ID, &l.StoreID, &l.App, &l.Key, &l.Status, &l.Seats, &l.ExpiresAt, &l.UpdatesUntil, &l.Metadata, &l.CreatedAt}
}

func (l *License) trim() {
	for _, t := range []*time.Time{l.ExpiresAt, l.UpdatesUntil, &l.CreatedAt} {
		if t != nil {
			*t = t.Truncate(time.Millisecond)
		}
	}
}

func (l *License) active() bool { return l.Status == "active" }

// lapsed compares whole seconds: a licence that ends within the current second is over.
func (l *License) lapsed(now time.Time) bool {
	return l.ExpiresAt != nil && unix(*l.ExpiresAt) <= unix(now)
}

// updatable reports whether the licence may still be told about new builds.
func (l *License) updatable(now time.Time) bool {
	return l.active() && (l.UpdatesUntil == nil || !l.UpdatesUntil.Before(now))
}

func (l *License) downloadable(now time.Time) bool {
	return l.active() && (l.ExpiresAt == nil || !l.ExpiresAt.Before(now))
}

// covers applies the update window to a download: only a build published within it may be fetched.
func (l *License) covers(published time.Time) bool {
	return l.UpdatesUntil == nil || !published.Truncate(time.Millisecond).After(*l.UpdatesUntil)
}

// CanUpdateTier reports whether a licence may use an update lane that needs a tier. It is separate from the update
// window: public patches go to everybody.
func (s *Service) CanUpdateTier(l License, tier string, now time.Time) bool {
	own := metadataText(l.Metadata, "tier")
	return l.updatable(now) && (l.ExpiresAt == nil || !l.ExpiresAt.Before(now)) && own != "" && s.Rules.Tier(l.App, own) == tier
}

func hashHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// HashToken is how an activation token is stored: the raw token exists only on the device.
func HashToken(token string) string { return hashHex(token) }

// HashDevice is how a raw device id is stored.
func HashDevice(deviceID string) string { return hashHex(deviceID) }

// NewActivationToken makes the credential a device refreshes with.
func NewActivationToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // it never fails
	return "sr_act_" + b64(b)
}

// NewLicenseKey makes a key a customer types in.
func NewLicenseKey(app string) string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return "SR-" + strings.ToUpper(app) + "-" + strings.ToUpper(hex.EncodeToString(b))
}

// Refusal says why a device got no activation. "" is none.
type Refusal string

const (
	NotFound         Refusal = "notfound" // also inactive, expired and refused by the policy: the caller must not learn which
	Full             Refusal = "full"
	PlatformRejected Refusal = "rejected_platform"
	Revoked          Refusal = "revoked" // renewals only
)

type Activation struct {
	Key, DeviceID string
	Label         *string
	// Source names the route or proof the request came through. The server sets it: the pool a device counts against is
	// never the client's word. "" is desktop.
	Source string
	Ext    map[string]json.RawMessage
}

type Activated struct {
	Refusal         Refusal
	Reason          string // for PlatformRejected
	License         License
	ActivationID    string
	ActivationToken string
}

type seat struct {
	id, hash    string
	state       string
	pool, class *string
	generation  int64
}

// countedPool is the pool a seat counts against. Rows from before pools have a device class only.
func (d seat) countedPool() string {
	if d.pool != nil && *d.pool != "" {
		return *d.pool
	}
	if d.class != nil {
		switch *d.class {
		case "mac", "windows", "desktop":
			return poolComputer
		case "iphone", "android":
			return poolMobile
		}
	}
	return ""
}

func seats(ctx context.Context, tx *tenancy.Tx, licenseID string) ([]seat, error) {
	rows, err := tx.Query(ctx, "SELECT id::text, device_id_hash, state, pool, device_class, generation FROM license_activation WHERE store_id = $1 AND license_id = $2", tx.StoreID(), licenseID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []seat
	for rows.Next() {
		var d seat
		if err := rows.Scan(&d.id, &d.hash, &d.state, &d.pool, &d.class, &d.generation); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// lockLicense takes the licence's row lock, which is what makes the seat count that follows true: two devices that
// activate at once take turns.
func lockLicense(ctx context.Context, tx *tenancy.Tx, app, key string) (*License, error) {
	var l License
	err := tx.QueryRow(ctx, "SELECT "+licenseColumns+" FROM license l WHERE l.store_id = $1 AND l.license_key = $2 AND l.app_key = $3 LIMIT 1 FOR UPDATE", tx.StoreID(), key, app).Scan(l.targets()...)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	l.trim()
	return &l, err
}

// Activate gives a device a seat on a licence and a fresh activation token. A device that has a live seat keeps it; one
// that was removed or revoked needs a free seat like any other.
func (s *Service) Activate(ctx context.Context, tx *tenancy.Tx, app string, in Activation) (out Activated, err error) {
	now := s.now()
	l, err := lockLicense(ctx, tx, app, in.Key)
	if err != nil {
		return out, err
	}
	if l == nil || !l.active() {
		return Activated{Refusal: NotFound}, nil
	}
	d, err := s.Rules.authorize(ctx, tx, Request{Path: PathActivate, License: *l, Ext: in.Ext, Now: now})
	if err != nil {
		return out, err
	}
	switch d.Verdict {
	case Allow:
	case RejectedPlatform:
		return Activated{Refusal: PlatformRejected, Reason: d.Reason}, nil
	default:
		return Activated{Refusal: NotFound}, nil
	}
	if l.lapsed(now) {
		return Activated{Refusal: NotFound}, nil
	}
	hash, token := HashDevice(in.DeviceID), NewActivationToken()
	all, err := seats(ctx, tx, l.ID)
	if err != nil {
		return out, err
	}
	var same *seat
	live := 0
	for i := range all {
		if all[i].hash == hash {
			same = &all[i]
		}
		if all[i].state == "active" {
			live++
		}
	}
	sameLive := same != nil && same.state == "active"
	if l.Seats > 0 && !sameLive && int64(live) >= l.Seats {
		return Activated{Refusal: Full}, nil
	}
	source := in.Source
	if source == "" {
		source = "desktop"
	}
	var class DeviceClass
	if c, ok := s.Rules.classOf(app, source); ok {
		class = c
	}
	if class.Pool != "" && s.Rules.bounded(app, l.Seats, l.Metadata) && (!sameLive || same.countedPool() != class.Pool) {
		used := 0
		for _, x := range all {
			if x.state == "active" && x.countedPool() == class.Pool && (same == nil || x.id != same.id) {
				used++
			}
		}
		if used >= s.Rules.cap(app, class.Pool) {
			return Activated{Refusal: Full}, nil
		}
	}
	out = Activated{License: *l, ActivationToken: token}
	if same != nil {
		out.ActivationID = same.id
		_, err = tx.Exec(ctx, `UPDATE license_activation SET activation_token_hash = $3, last_seen_at = $4, device_label = $5, device_class = coalesce(nullif($6, ''), device_class),
			pool = coalesce(nullif($7, ''), pool), state = 'active', revoked_at = NULL, removed_at = NULL WHERE id = $1 AND store_id = $2`,
			same.id, tx.StoreID(), HashToken(token), now, in.Label, class.Class, class.Pool)
		return out, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO license_activation (store_id, license_id, app_key, device_id_hash, activation_token_hash, device_label, device_class, pool)
		VALUES ($1, $2, $3, $4, $5, $6, nullif($7, ''), nullif($8, '')) RETURNING id::text`,
		tx.StoreID(), l.ID, app, hash, HashToken(token), in.Label, class.Class, class.Pool).Scan(&out.ActivationID)
	return out, err
}

// Reactivate gives back the seats that were revoked at one of the times in revokedAt, and no others: a device that was
// removed or revoked at any other time was taken off by somebody. Seats are given back while the licence's seat limit and
// its device pools have room, the most recently seen device first. The licence's row lock makes this take turns with
// activations.
func (s *Service) Reactivate(ctx context.Context, tx *tenancy.Tx, licenseID string, revokedAt []time.Time) error {
	if len(revokedAt) == 0 {
		return nil
	}
	var l License
	err := tx.QueryRow(ctx, "SELECT "+licenseColumns+" FROM license l WHERE l.id = $1 AND l.store_id = $2 LIMIT 1 FOR UPDATE", licenseID, tx.StoreID()).Scan(l.targets()...)
	if tenancy.NoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT id::text, state, pool, device_class, coalesce(date_trunc('milliseconds', revoked_at) = ANY($3::timestamptz[]), false)
		FROM license_activation WHERE store_id = $1 AND license_id = $2 ORDER BY last_seen_at DESC NULLS LAST, id`, tx.StoreID(), licenseID, revokedAt)
	if err != nil {
		return err
	}
	defer rows.Close()
	var waiting []seat
	live, pools := int64(0), map[string]int{}
	for rows.Next() {
		var d seat
		var ours bool
		if err := rows.Scan(&d.id, &d.state, &d.pool, &d.class, &ours); err != nil {
			return err
		}
		if d.state == "active" {
			live++
			pools[d.countedPool()]++
		} else if d.state == "revoked" && ours {
			waiting = append(waiting, d)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	bounded := s.Rules.bounded(l.App, l.Seats, l.Metadata)
	var back []string
	for _, d := range waiting {
		pool := d.countedPool()
		if l.Seats > 0 && live >= l.Seats {
			break
		}
		if bounded && pool != "" && pools[pool] >= s.Rules.cap(l.App, pool) {
			continue
		}
		live++
		pools[pool]++
		back = append(back, d.id)
	}
	_, err = tx.Exec(ctx, "UPDATE license_activation SET state = 'active', revoked_at = NULL WHERE store_id = $1 AND id = ANY($2::text[]::uuid[])", tx.StoreID(), back)
	return err
}

// ByToken resolves an activation token to its live seat and active licence, and notes that the device was seen. nil is
// every reason to drop the app's rights: an unknown token, another device, a removed seat, a licence that is over.
func (s *Service) ByToken(ctx context.Context, tx *tenancy.Tx, path Path, app, token, deviceID string, ext map[string]json.RawMessage) (*Grant, error) {
	now := s.now()
	g := Grant{App: app, Now: now, Ext: ext}
	var hash string
	var pool *string
	err := tx.QueryRow(ctx, `SELECT a.id::text, a.device_id_hash, a.pool, `+licenseColumns+` FROM license_activation a JOIN license l ON l.id = a.license_id
		WHERE a.store_id = $1 AND a.activation_token_hash = $2 AND a.app_key = $3 AND a.state = 'active' AND l.app_key = $3 LIMIT 1`, tx.StoreID(), HashToken(token), app).
		Scan(append([]any{&g.ActivationID, &hash, &pool}, g.License.targets()...)...)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	g.License.trim()
	if !g.License.active() {
		return nil, nil
	}
	d, err := s.Rules.authorize(ctx, tx, Request{Path: path, License: g.License, Pool: pool, Ext: ext, Now: now})
	if err != nil || d.Verdict != Allow || g.License.lapsed(now) || deviceID != "" && hash != HashDevice(deviceID) {
		return nil, err
	}
	if deviceID != "" {
		g.DeviceID = &deviceID
	}
	_, err = tx.Exec(ctx, "UPDATE license_activation SET last_seen_at = $3 WHERE id = $1 AND store_id = $2", g.ActivationID, tx.StoreID(), now)
	return &g, err
}

// Deactivate frees a device's seat. An unknown token does nothing, so an app can forget its token whatever happens.
func Deactivate(ctx context.Context, tx *tenancy.Tx, app, token string) error {
	_, err := tx.Exec(ctx, "DELETE FROM license_activation WHERE store_id = $1 AND activation_token_hash = $2 AND app_key = $3", tx.StoreID(), HashToken(token), app)
	return err
}

// RecordTokenIssued notes that a device holds a version 2 token. Call it after signing and before the answer leaves, in
// the same transaction: it locks the licence and checks it again, so a refund either comes first and stops the token, or
// waits for it. false means the licence is over and the token must not be sent.
func RecordTokenIssued(ctx context.Context, tx *tenancy.Tx, app, activationID string) (bool, error) {
	var id string
	err := tx.QueryRow(ctx, `SELECT a.id::text FROM license_activation a JOIN license l ON l.id = a.license_id AND l.app_key = a.app_key
		WHERE a.store_id = $1 AND a.id = $2 AND a.app_key = $3 AND a.state = 'active' AND l.status = 'active' AND (l.expires_at IS NULL OR l.expires_at > now()) FOR UPDATE OF l, a`,
		tx.StoreID(), activationID, app).Scan(&id)
	if tenancy.NoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	n, err := tx.Exec(ctx, "UPDATE license_activation SET entitlement_token_version = 2, entitlement_token_issued_at = now() WHERE id = $1 AND store_id = $2 AND app_key = $3", id, tx.StoreID(), app)
	if err == nil && n != 1 {
		err = errors.New("canonical entitlement issuance was not recorded")
	}
	return err == nil, err
}

// Inventory counts the seats of active licences by the token they hold. When none is legacy, apps can stop reading the
// old format.
type Inventory struct {
	Canonical int64 `json:"canonicalV2"`
	Legacy    int64 `json:"legacyOrUnknown"`
	CanRemove bool  `json:"canRemoveLegacyVerifier"`
}

// TokenInventory counts for one app, or for all with "".
func TokenInventory(ctx context.Context, tx *tenancy.Tx, app string) (i Inventory, err error) {
	err = tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE a.entitlement_token_version = 2 AND a.entitlement_token_issued_at IS NOT NULL),
		count(*) FILTER (WHERE a.entitlement_token_version IS DISTINCT FROM 2 OR a.entitlement_token_issued_at IS NULL)
		FROM license_activation a JOIN license l ON l.id = a.license_id AND l.app_key = a.app_key
		WHERE a.store_id = $1 AND l.status = 'active' AND (l.expires_at IS NULL OR l.expires_at > now()) AND ($2 = '' OR a.app_key = $2)`, tx.StoreID(), app).Scan(&i.Canonical, &i.Legacy)
	i.CanRemove = i.Legacy == 0
	return i, err
}
