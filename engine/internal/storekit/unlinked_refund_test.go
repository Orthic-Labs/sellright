package storekit

import (
	"context"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// The app keeps what Apple signed at the purchase, so a refund that came before the purchase was linked has to be remembered.
func TestARefundBeforeLinkingCounts(t *testing.T) {
	db, owner := testdb.Open(t, "4"), testdb.Owner(t)
	store := testdb.Store(t, owner, "storekit-unlinked", "{}")
	app := App{AppKey: "example", BundleID: "com.example.unlinked"}
	if err := owner.QueryRow(t.Context(), "INSERT INTO storekit_app (store_id, app_key, bundle_id) VALUES ($1, $2, $3) RETURNING id::text", store, app.AppKey, app.BundleID).Scan(&app.ID); err != nil {
		t.Fatal(err)
	}
	// original transaction: whether it was refunded, and how long after that it was bought (again)
	for original, c := range map[string]struct {
		refunded bool
		after    time.Duration
		want     string
	}{"700": {true, -time.Hour, "revoked"}, "701": {false, 0, "active"}, "702": {true, time.Hour, "active"}} {
		if err := db.WithStore(t.Context(), store, func(ctx context.Context, tx *tenancy.Tx) error {
			product, now := "pro", time.Now().UTC().Truncate(time.Millisecond)
			if c.refunded {
				if err := rememberRefund(ctx, tx, app, locks.PurchaseID{StoreID: store, Environment: "Production", OriginalTransactionID: original}, Notification{UUID: "n", Type: "REFUND", Product: &product}, now); err != nil {
					return err
				}
			}
			bought := float64(now.Add(c.after).UnixMilli())
			id, _, _, err := EnsureLicense(ctx, tx, app, Transaction{OriginalID: original, ID: original, Environment: "Production", BundleID: app.BundleID, ProductID: product, PurchaseDate: &bought}, nil, "", now)
			if err != nil {
				return err
			}
			var status string
			if err := tx.QueryRow(ctx, "SELECT status::text FROM license WHERE id = $1", id).Scan(&status); err != nil {
				return err
			}
			if status != c.want {
				t.Errorf("%+v: the licence is %s", c, status)
			}
			var rows int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM storekit_purchase WHERE original_transaction_id = $1 AND license_id = $2 AND purchase_date IS NOT NULL", original, id).Scan(&rows); err != nil || rows != 1 {
				t.Errorf("%+v: %d purchases (%v), want one, tied and dated", c, rows, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// A payment after a remembered refund makes the purchase unknown again; one from before it changes nothing.
func TestAPaymentAfterTheRefundForgetsIt(t *testing.T) {
	db, owner := testdb.Open(t, "4"), testdb.Owner(t)
	store := testdb.Store(t, owner, "storekit-forget", "{}")
	app := App{AppKey: "example", BundleID: "com.example.forget"}
	if err := owner.QueryRow(t.Context(), "INSERT INTO storekit_app (store_id, app_key, bundle_id) VALUES ($1, $2, $3) RETURNING id::text", store, app.AppKey, app.BundleID).Scan(&app.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.WithStore(t.Context(), store, func(ctx context.Context, tx *tenancy.Tx) error {
		product, now := "pro", time.Now().UTC().Truncate(time.Millisecond)
		p := locks.PurchaseID{StoreID: store, Environment: "Production", OriginalTransactionID: "800"}
		if err := rememberRefund(ctx, tx, app, p, Notification{UUID: "n", Type: "REFUND", Product: &product}, now); err != nil {
			return err
		}
		for _, c := range []struct {
			after time.Duration
			older bool
		}{{-time.Hour, true}, {time.Hour, false}, {-time.Hour, false}} { // the last finds nothing kept
			paid := float64(now.Add(c.after).UnixMilli())
			if older, err := forgetRefund(ctx, tx, p, &paid); err != nil || older != c.older {
				t.Errorf("paid %v after the refund: older %v, want %v (%v)", c.after, older, c.older, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
