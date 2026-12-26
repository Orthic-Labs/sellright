package storekit

import (
	"context"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/licensing"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// TestStaffRevocationStays: what the App Store reports does not undo a revocation by staff, and staff can lift it (#510).
func TestStaffRevocationStays(t *testing.T) {
	db, owner := testdb.Open(t, "4"), testdb.Owner(t)
	store := testdb.Store(t, owner, "storekit-staff-revoked", "{}")
	var app string
	if err := owner.QueryRow(t.Context(), `INSERT INTO storekit_app (store_id, app_key, bundle_id) VALUES ($1, 'example', 'com.example.staff-revoked') RETURNING id::text`, store).Scan(&app); err != nil {
		t.Fatal(err)
	}
	licences := &licensing.Service{Deps: licensing.Deps{Now: time.Now}}
	now := time.Now().UTC().Truncate(time.Millisecond)
	ms := func(d time.Duration) *float64 { v := float64(now.Add(d).UnixMilli()); return &v }
	in := func(work func(context.Context, *tenancy.Tx) error) {
		t.Helper()
		if err := db.WithStore(t.Context(), store, work); err != nil {
			t.Fatal(err)
		}
	}
	const month = 30 * 24 * time.Hour
	purchase := locks.PurchaseID{Environment: "Production", OriginalTransactionID: "510"}
	var id string
	in(func(ctx context.Context, tx *tenancy.Tx) (err error) {
		id, _, _, err = EnsureLicense(ctx, tx, App{ID: app, AppKey: "example"}, Transaction{OriginalID: "510", ID: "1", Environment: "Production", BundleID: "com.example.staff-revoked", ProductID: "pro",
			PurchaseDate: ms(0), ExpiresDate: ms(month)}, nil, "", now)
		return err
	})
	if _, err := owner.Exec(t.Context(), `INSERT INTO license_activation (store_id, license_id, app_key, device_id_hash, activation_token_hash) VALUES ($1, $2, 'example', 'device', 'token')`, store, id); err != nil {
		t.Fatal(err)
	}
	reported := func(action Action, ends time.Duration) {
		t.Helper()
		in(func(ctx context.Context, tx *tenancy.Tx) error {
			found, err := apply(ctx, tx, licences, purchase, action, Notification{ExpiresDate: ms(ends)}, true, time.Now().UTC().Truncate(time.Millisecond))
			if !found && err == nil {
				t.Error("the purchase was not found")
			}
			return err
		})
	}
	is := func(when, licence, bought, device string, ends time.Duration) {
		t.Helper()
		var l, p, d string
		var until time.Time
		if err := owner.QueryRow(t.Context(), `SELECT l.status::text, p.status, a.state, l.expires_at FROM license l JOIN storekit_purchase p ON p.license_id = l.id JOIN license_activation a ON a.license_id = l.id WHERE l.id = $1`, id).
			Scan(&l, &p, &d, &until); err != nil {
			t.Fatal(err)
		}
		if l != licence || p != bought || d != device || !until.Equal(now.Add(ends)) {
			t.Errorf("%s: licence %s, purchase %s, device %s, until %s; want %s, %s, %s, %s", when, l, p, d, until, licence, bought, device, now.Add(ends))
		}
	}

	// Without staff: a refund ends it and its reversal gives the device back.
	reported(Revoke, month)
	is("refund", "revoked", "revoked", "revoked", month)
	reported(Restore, month)
	is("refund reversed", "active", "active", "active", month)

	staff := func(work func(context.Context, *tenancy.Tx) (licensing.Change, error)) {
		t.Helper()
		in(func(ctx context.Context, tx *tenancy.Tx) error {
			c, err := work(ctx, tx)
			if err == nil && !c.Changed {
				t.Error("staff changed nothing")
			}
			return err
		})
	}
	staff(func(ctx context.Context, tx *tenancy.Tx) (licensing.Change, error) {
		return licences.Revoke(ctx, tx, id, "staff@example.com", nil)
	})
	reported(Renew, 2*month)
	is("renewed after staff revoked it", "revoked", "active", "revoked", 2*month)
	reported(Expire, 2*month)
	is("expired after staff revoked it", "revoked", "expired", "revoked", 2*month)
	reported(Revoke, 2*month)
	reported(Restore, 2*month)
	is("refund reversed after staff revoked it", "revoked", "active", "revoked", 2*month)
	reported(Renew, 3*month)

	staff(func(ctx context.Context, tx *tenancy.Tx) (licensing.Change, error) {
		return licences.Restore(ctx, tx, id, "staff@example.com", nil)
	})
	is("restored by staff", "active", "active", "revoked", 3*month) // devices activate again
	reported(Renew, 4*month)
	is("renewed after that", "active", "active", "revoked", 4*month)
}
