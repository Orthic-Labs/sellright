package storekit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/licensing"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// LicenseKey is the key of a purchase's licence. The environment is part of it: Apple does not promise that a sandbox
// purchase never has a real one's number.
func LicenseKey(app, environment, originalID string) string {
	sum := sha256.Sum256([]byte(app + ":" + environment + ":" + originalID))
	return "SK-" + strings.ToUpper(hex.EncodeToString(sum[:]))[:32]
}

// timeOf reads a time Apple signed.
func timeOf(ms *float64) (*time.Time, error) {
	if ms == nil {
		return nil, nil
	}
	if math.Abs(*ms) > 8.64e15 { // the range of a JavaScript date
		return nil, errors.New("Invalid time value")
	}
	t := time.UnixMilli(int64(*ms)).UTC()
	return &t, nil
}

func daysFrom(now time.Time, days *float64) *time.Time {
	if days == nil {
		return nil
	}
	t := now.Add(time.Duration(float64(*days*86_400_000)) * time.Millisecond)
	return &t
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// EnsureLicense makes the licence and the purchase row of a verified purchase, once, and ties them to customerID when
// one is given and nobody owns them. conflict is true when somebody else does. product nil gives the plain licence.
func EnsureLicense(ctx context.Context, tx *tenancy.Tx, a App, t Transaction, product *Product, customerID string, now time.Time) (id, key string, conflict bool, err error) {
	now = now.UTC().Truncate(time.Millisecond)
	key = LicenseKey(a.AppKey, t.Environment, t.OriginalID)
	p := Product{}
	if product != nil {
		p = *product
	}
	expires, err := timeOf(t.ExpiresDate)
	if err != nil {
		return "", "", false, err
	}
	if expires == nil {
		expires = daysFrom(now, p.Days)
	}
	updates := expires
	if p.UpdateDays != nil {
		updates = daysFrom(now, p.UpdateDays)
	}
	var seats int64
	if p.Seats != nil {
		seats = *p.Seats
	}
	tier := "pro"
	if p.Tier != nil {
		tier = *p.Tier
	}
	metadata, err := jsonx.Marshal(jsval.Fields{{Key: "tier", Value: tier}, {Key: "storekit_original_transaction_id", Value: t.OriginalID}, {Key: "storekit_bundle_id", Value: t.BundleID},
		{Key: "storekit_environment", Value: t.Environment}, {Key: "storekit_product_id", Value: optional(t.ProductID)}})
	if err != nil {
		return "", "", false, err
	}
	if t.PurchaseDate != nil { // bought again after the refund that is remembered
		if _, err = forgetRefund(ctx, tx, locks.PurchaseID{StoreID: tx.StoreID(), Environment: t.Environment, OriginalTransactionID: t.OriginalID}, t.PurchaseDate); err != nil {
			return "", "", false, err
		}
	}
	customer := optional(customerID)
	if _, err = tx.Exec(ctx, `INSERT INTO license (store_id, customer_id, app_key, license_key, status, source, seats, expires_at, updates_until, metadata)
		VALUES ($1, $2, $3, $4, 'active', 'storekit', $5, $6, $7, $8::text::jsonb) ON CONFLICT DO NOTHING`, tx.StoreID(), customer, a.AppKey, key, seats, expires, updates, string(metadata)); err != nil {
		return "", "", false, err
	}
	var owner *string
	err = tx.QueryRow(ctx, "SELECT id::text, customer_id::text FROM license WHERE store_id = $1 AND license_key = $2 AND app_key = $3 LIMIT 1", tx.StoreID(), key, a.AppKey).Scan(&id, &owner)
	if tenancy.NoRows(err) {
		err = errors.New("StoreKit license upsert returned no row")
	}
	if err != nil {
		return "", "", false, err
	}
	bought, err := timeOf(t.PurchaseDate)
	if err != nil {
		return "", "", false, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO storekit_purchase (store_id, storekit_app_id, license_id, app_key, environment, bundle_id, product_id, original_transaction_id, transaction_id, customer_id, status, expires_at, purchase_date)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'active', $11, $12) ON CONFLICT DO NOTHING`,
		tx.StoreID(), a.ID, id, a.AppKey, t.Environment, t.BundleID, t.ProductID, t.OriginalID, optional(t.ID), customer, expires, bought); err != nil {
		return "", "", false, err
	}
	var purchase string
	var buyer *string
	err = tx.QueryRow(ctx, "SELECT id::text, customer_id::text FROM storekit_purchase WHERE store_id = $1 AND environment = $2 AND original_transaction_id = $3 LIMIT 1",
		tx.StoreID(), t.Environment, t.OriginalID).Scan(&purchase, &buyer)
	if tenancy.NoRows(err) {
		err = errors.New("StoreKit purchase upsert returned no row")
	}
	if err != nil {
		return "", "", false, err
	}
	// A purchase whose licence was deleted is tied to the new one.
	tied, err := tx.Exec(ctx, "UPDATE storekit_purchase SET license_id = $3, updated_at = $4 WHERE id = $1 AND store_id = $2 AND license_id IS NULL", purchase, tx.StoreID(), id, now)
	if err != nil {
		return "", "", false, err
	}
	if tied > 0 { // money that went back before the purchase was linked buys nothing
		n, err := tx.Exec(ctx, "UPDATE storekit_purchase SET expires_at = coalesce(expires_at, $3), purchase_date = coalesce(purchase_date, $4) WHERE id = $1 AND store_id = $2 AND status = 'revoked'",
			purchase, tx.StoreID(), expires, bought)
		if err == nil && n > 0 {
			_, err = tx.Exec(ctx, "UPDATE license SET status = 'revoked', updated_at = $3 WHERE id = $1 AND store_id = $2 AND status <> 'revoked'", id, tx.StoreID(), now)
		}
		if err != nil {
			return "", "", false, err
		}
	}
	if customer == nil {
		return id, key, false, nil
	}
	claim := func(sql, row string, owner **string) error {
		if *owner != nil {
			return nil
		}
		n, err := tx.Exec(ctx, sql, row, tx.StoreID(), *customer, now)
		if err == nil && n > 0 {
			*owner = customer
		}
		return err
	}
	if err = claim("UPDATE license SET customer_id = $3, updated_at = $4 WHERE id = $1 AND store_id = $2 AND customer_id IS NULL", id, &owner); err != nil {
		return "", "", false, err
	}
	if err = claim("UPDATE storekit_purchase SET customer_id = $3, updated_at = $4 WHERE id = $1 AND store_id = $2 AND customer_id IS NULL", purchase, &buyer); err != nil {
		return "", "", false, err
	}
	if owner == nil { // somebody took it between the read and the claim; the purchase's lock makes that impossible here
		if err = tx.QueryRow(ctx, "SELECT customer_id::text FROM license WHERE id = $1 AND store_id = $2", id, tx.StoreID()).Scan(&owner); err != nil {
			return "", "", false, err
		}
	}
	return id, key, owner == nil || *owner != *customer || buyer != nil && *buyer != *customer, nil
}

// ActivateDevice gives a device a seat on a purchase's licence. The device id arrives hashed. A device with a live seat
// keeps it and gets a fresh token.
func ActivateDevice(ctx context.Context, tx *tenancy.Tx, licences *licensing.Service, app, key string, d Device) (*Credential, licensing.Refusal, string, error) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	l := licensing.License{StoreID: tx.StoreID(), App: app, Key: key}
	err := tx.QueryRow(ctx, "SELECT id::text, status::text, seats, expires_at, metadata FROM license WHERE store_id = $1 AND license_key = $2 AND app_key = $3 LIMIT 1 FOR UPDATE", tx.StoreID(), key, app).
		Scan(&l.ID, &l.Status, &l.Seats, &l.ExpiresAt, &l.Metadata)
	if err != nil && !tenancy.NoRows(err) {
		return nil, "", "", err
	}
	if err != nil || l.Status != "active" || l.ExpiresAt != nil && l.ExpiresAt.Unix() <= now.Unix() {
		return nil, licensing.NotFound, "", nil
	}
	platform, pool := d.Platform, "mobile"
	if platform == "" {
		platform = "ios"
	}
	verdict, err := licences.Authorize(ctx, tx, licensing.Request{Path: licensing.PathStoreKitLink, License: l, Platform: platform, Pool: &pool, Now: now})
	if err != nil {
		return nil, "", "", err
	}
	switch verdict.Verdict {
	case licensing.Allow:
	case licensing.RejectedPlatform:
		return nil, licensing.PlatformRejected, verdict.Reason, nil
	default:
		return nil, licensing.NotFound, "", nil
	}
	var live int64
	var same, state *string
	if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE state = 'active'), max(id::text) FILTER (WHERE device_id_hash = $3), max(state) FILTER (WHERE device_id_hash = $3)
		FROM license_activation WHERE store_id = $1 AND license_id = $2`, tx.StoreID(), l.ID, d.IDHash).Scan(&live, &same, &state); err != nil {
		return nil, "", "", err
	}
	if l.Seats > 0 && (state == nil || *state != "active") && live >= l.Seats {
		return nil, licensing.Full, "", nil
	}
	c := &Credential{DeviceIDHash: d.IDHash, Token: licensing.NewActivationToken(), ExpiresAt: l.ExpiresAt, Metadata: l.Metadata}
	if same != nil {
		err = tx.QueryRow(ctx, `UPDATE license_activation SET activation_token_hash = $3, last_seen_at = $4, device_label = $5, state = 'active', revoked_at = NULL, removed_at = NULL
			WHERE id = $1 AND store_id = $2 RETURNING id::text, activated_at`, *same, tx.StoreID(), licensing.HashToken(c.Token), now, d.Label).Scan(&c.ActivationID, &c.ActivatedAt)
		return c, "", "", err
	}
	err = tx.QueryRow(ctx, `INSERT INTO license_activation (store_id, license_id, app_key, device_id_hash, activation_token_hash, device_label) VALUES ($1, $2, $3, $4, $5, $6) RETURNING id::text, activated_at`,
		tx.StoreID(), l.ID, app, d.IDHash, licensing.HashToken(c.Token), d.Label).Scan(&c.ActivationID, &c.ActivatedAt)
	return c, "", "", err
}

// Sandbox reports whether a licence came from a sandbox purchase. A deployment can then refuse it what only a paid one
// should have.
func Sandbox(metadata json.RawMessage) bool {
	return textOf(object(metadata)["storekit_environment"]) == sandbox
}

// What a licence remembers about its purchase's notifications, in license.metadata. Both engines read and write it. A
// purchase whose licence was deleted remembers nothing, and has nothing left to protect.
const (
	lastNotification = "storekit_last_notification" // {purchase, signedDate} of the last one applied
	refundRevokedAt  = "storekit_refund_revoked_at" // when a refund revoked its devices, until they are given back
)

// superseded reports whether a notification signed later than this one was already applied to the purchase. Equal dates
// are not older, and a purchase that remembers none has nothing to compare. The caller holds the purchase's locks.
func superseded(ctx context.Context, tx *tenancy.Tx, p locks.PurchaseID, signed *float64) (bool, error) {
	if signed == nil {
		return false, nil
	}
	var id string
	var metadata json.RawMessage
	err := tx.QueryRow(ctx, `SELECT p.id::text, l.metadata FROM storekit_purchase p JOIN license l ON l.id = p.license_id
		WHERE p.store_id = $1 AND p.environment = $2 AND p.original_transaction_id = $3 LIMIT 1`, tx.StoreID(), p.Environment, p.OriginalTransactionID).Scan(&id, &metadata)
	if tenancy.NoRows(err) {
		return false, nil
	}
	last := object(object(metadata)[lastNotification])
	at := numberOf(last["signedDate"])
	return at != nil && textOf(last["purchase"]) == id && *signed < *at, err
}

// rememberRefund keeps the refund of a purchase that nobody has linked here yet.
func rememberRefund(ctx context.Context, tx *tenancy.Tx, a App, p locks.PurchaseID, n Notification, now time.Time) error {
	revoked, err := timeOf(n.RevocationDate)
	if err != nil {
		return err
	}
	if revoked == nil {
		revoked = &now
	}
	product := ""
	if n.Product != nil {
		product = *n.Product
	}
	_, err = tx.Exec(ctx, `INSERT INTO storekit_purchase (store_id, storekit_app_id, app_key, environment, bundle_id, product_id, original_transaction_id, transaction_id, status, revocation_date,
		last_notification_type, last_notification_uuid) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'revoked', $9, $10, $11) ON CONFLICT DO NOTHING`,
		tx.StoreID(), a.ID, a.AppKey, p.Environment, a.BundleID, product, p.OriginalTransactionID, n.TransactionID, revoked, n.Type, n.UUID)
	return err
}

// forgetRefund drops a refund that rememberRefund kept when the purchase was paid again after it, at the given time; then
// this store has never seen the purchase, as before. older is true when the refund is the later of the two.
func forgetRefund(ctx context.Context, tx *tenancy.Tx, p locks.PurchaseID, paid *float64) (older bool, err error) {
	at, err := timeOf(paid)
	if err != nil {
		return false, err
	}
	const kept = " FROM storekit_purchase WHERE store_id = $1 AND environment = $2 AND original_transaction_id = $3 AND status = 'revoked' AND license_id IS NULL AND customer_id IS NULL"
	if _, err = tx.Exec(ctx, "DELETE"+kept+" AND ($4::timestamptz IS NULL OR revocation_date < $4)", p.StoreID, p.Environment, p.OriginalTransactionID, at); err != nil {
		return false, err
	}
	err = tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1"+kept+")", p.StoreID, p.Environment, p.OriginalTransactionID).Scan(&older)
	return older, err
}

// apply changes the purchase and its licence as a notification says. A licence that staff revoked stays
// revoked until staff restore it, whatever is paid (#510). found is false when this store never saw the
// purchase, and nothing is changed.
func apply(ctx context.Context, tx *tenancy.Tx, licences *licensing.Service, p locks.PurchaseID, action Action, n Notification, restoreDevices bool, now time.Time) (found bool, err error) {
	var id, status string
	var licence, transaction *string
	var expires, changed *time.Time
	var metadata json.RawMessage
	err = tx.QueryRow(ctx, `SELECT p.id::text, p.status, p.license_id::text, p.transaction_id, p.expires_at, p.updated_at, l.metadata FROM storekit_purchase p LEFT JOIN license l ON l.id = p.license_id
		WHERE p.store_id = $1 AND p.environment = $2 AND p.original_transaction_id = $3 LIMIT 1`,
		tx.StoreID(), p.Environment, p.OriginalTransactionID).Scan(&id, &status, &licence, &transaction, &expires, &changed, &metadata)
	if tenancy.NoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if n.TransactionID != nil {
		transaction = n.TransactionID
	}
	if n.ExpiresDate != nil {
		if expires, err = timeOf(n.ExpiresDate); err != nil {
			return false, err
		}
	} else if expires != nil {
		*expires = expires.Truncate(time.Millisecond)
	}
	run := func(sql string, args ...any) (rows int64) {
		if err == nil {
			rows, err = tx.Exec(ctx, sql, args...)
		}
		return rows
	}
	const seen = "last_notification_type = $4, last_notification_uuid = $5, updated_at = $6, transaction_id = $3"
	// remember is the licence's metadata with this notification noted and the refunds' times replaced.
	const remember = "(CASE WHEN jsonb_typeof(metadata) = 'object' THEN metadata ELSE '{}'::jsonb END) - 'storekit_refund_revoked_at' || $3::text::jsonb"
	facts := map[string]any{}
	if n.SignedDate != nil {
		facts[lastNotification] = map[string]any{"purchase": id, "signedDate": json.RawMessage(jsval.Number(*n.SignedDate))}
	}
	var refunds []string
	raw, remembered := object(metadata)[refundRevokedAt]
	remembered = remembered && json.Unmarshal(raw, &refunds) == nil && refunds != nil
	note := func(refunds []string) (text string) {
		if len(refunds) > 0 {
			facts[refundRevokedAt] = refunds
		}
		b, e := jsonx.Marshal(facts)
		if err == nil {
			err = e
		}
		return string(b)
	}
	// withheld locks the licence and reports whether staff keep it revoked.
	withheld := func() bool {
		var kept bool
		if err == nil {
			_, err = tx.Exec(ctx, "SELECT 1 FROM license WHERE id = $1 AND store_id = $2 FOR UPDATE", *licence, tx.StoreID())
		}
		if err == nil {
			kept, err = licensing.RevokedByStaff(ctx, tx, *licence)
		}
		return kept
	}
	switch action {
	case Revoke:
		revoked, e := timeOf(n.RevocationDate)
		if e != nil {
			return false, e
		}
		if revoked == nil {
			revoked = &now
		}
		run("UPDATE storekit_purchase SET status = 'revoked', revocation_date = $7, "+seen+" WHERE id = $1 AND store_id = $2", id, tx.StoreID(), transaction, n.Type, n.UUID, now, revoked)
		if licence != nil {
			// The time is remembered: it tells these devices from the ones somebody removed by hand, which a restore must not
			// bring back.
			if run("UPDATE license_activation SET state = 'revoked', revoked_at = $3, generation = generation + 1 WHERE license_id = $1 AND store_id = $2 AND state = 'active'", *licence, tx.StoreID(), now) > 0 {
				refunds = append(refunds, jsval.ISO(now))
			}
			run("UPDATE license SET status = 'revoked', metadata = "+remember+", updated_at = $4 WHERE id = $1 AND store_id = $2", *licence, tx.StoreID(), note(refunds), now)
		}
	case Restore, Renew:
		run("UPDATE storekit_purchase SET status = 'active', revocation_date = NULL, expires_at = $7, "+seen+" WHERE id = $1 AND store_id = $2", id, tx.StoreID(), transaction, n.Type, n.UUID, now, expires)
		if licence != nil {
			next := "active"
			if withheld() { // the paid time is kept, for when staff restore it
				next, restoreDevices = "revoked", false
			}
			run("UPDATE license SET status = $6::license_status, metadata = "+remember+", expires_at = $4, updates_until = $4, updated_at = $5 WHERE id = $1 AND store_id = $2", *licence, tx.StoreID(), note(nil), expires, now, next)
			if restoreDevices && err == nil { // the generation stays raised, so a lease from before the refund stays refused
				var times []time.Time
				for _, t := range refunds {
					if at, e := time.Parse(time.RFC3339, t); e == nil {
						times = append(times, at)
					}
				}
				if !remembered && status == "revoked" && changed != nil { // a refund from before the time was remembered left it on the purchase
					times = append(times, changed.Truncate(time.Millisecond))
				}
				err = licences.Reactivate(ctx, tx, *licence, times)
			}
		}
	case Expire:
		run("UPDATE storekit_purchase SET status = 'expired', expires_at = $7, "+seen+" WHERE id = $1 AND store_id = $2", id, tx.StoreID(), transaction, n.Type, n.UUID, now, expires)
		if licence != nil {
			next := "expired"
			if withheld() {
				next = "revoked"
			}
			run("UPDATE license SET status = $6::license_status, metadata = "+remember+", expires_at = $4, updated_at = $5 WHERE id = $1 AND store_id = $2", *licence, tx.StoreID(), note(refunds), expires, now, next)
		}
	default:
		return false, errors.New("storekit: no change for action " + string(action))
	}
	return true, err
}
