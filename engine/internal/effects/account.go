package effects

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const claimHours = 72 // the link rides the receipt; an expired one is recovered through forgot-password

func normalizeEmail(s string) string { return jsnum.Lower(jsnum.Trim(s)) }

// BootstrapAccount gives a guest who bought an app a passwordless account, links the order and its unowned licences to
// it, and queues one claim e-mail. A product or variant opts in with metafields.softwareAccount = true. It never signs
// anyone in and leaves the address unverified: typing an address at checkout proves nothing about who reads it. An order
// that already has a customer is left alone, which is what makes a repeat harmless.
func (s *Service) BootstrapAccount(ctx context.Context, tx *tenancy.Tx, orderID string, knownCustomer *string) error {
	var customer *string
	var metadata json.RawMessage
	err := tx.QueryRow(ctx, `SELECT customer_id::text, metadata FROM "order" WHERE id = $1 AND store_id = $2 LIMIT 1 FOR UPDATE`, orderID, tx.StoreID()).Scan(&customer, &metadata)
	if tenancy.NoRows(err) {
		return nil
	}
	if err != nil || customer != nil || knownCustomer != nil {
		return err
	}
	contact, _ := nested(object(metadata), "contact")["email"].(string)
	email := normalizeEmail(contact)
	if email == "" {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT v.app_key FROM order_line l JOIN product_variant v ON v.id = l.variant_id JOIN product p ON p.id = v.product_id
		WHERE l.order_id = $1 AND l.store_id = $2 AND (v.metafields->'softwareAccount' = 'true'::jsonb OR p.metafields->'softwareAccount' = 'true'::jsonb)`, orderID, tx.StoreID())
	if err != nil {
		return err
	}
	defer rows.Close()
	var apps []*string
	for rows.Next() {
		var app *string
		if err := rows.Scan(&app); err != nil {
			return err
		}
		apps = append(apps, app)
	}
	if err := rows.Err(); err != nil || len(apps) == 0 {
		return err
	}
	id, created, err := findOrCreateCustomer(ctx, tx, email)
	if err != nil {
		return err
	}
	now := Now()
	if _, err := tx.Exec(ctx, `UPDATE "order" SET customer_id = $3, updated_at = $4 WHERE id = $1 AND store_id = $2`, orderID, tx.StoreID(), id, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "UPDATE license SET customer_id = $3, updated_at = $4 WHERE order_id = $1 AND store_id = $2 AND customer_id IS NULL", orderID, tx.StoreID(), id, now); err != nil {
		return err
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return err
	}
	token := base64.RawURLEncoding.EncodeToString(secret)
	hash := sha256.Sum256([]byte(token))
	if _, err := tx.Exec(ctx, "INSERT INTO customer_token (store_id, customer_id, kind, token_hash, expires_at) VALUES ($1, $2, 'set_password', $3, $4)",
		tx.StoreID(), id, hex.EncodeToString(hash[:]), now.Add(claimHours*time.Hour)); err != nil {
		return err
	}
	var name string
	var config json.RawMessage
	if err := tx.QueryRow(ctx, "SELECT name, config FROM store WHERE id = $1", tx.StoreID()).Scan(&name, &config); err != nil {
		return err
	}
	app := singleApp(apps)
	_, err = EnqueueEmail(ctx, tx, Email{Kind: "account_access", Recipient: email, From: s.fromAddress(config, app), DedupeKey: "account_access:" + orderID,
		Message: accountAccessMessage(name, s.storefrontURL(config, app)+"/set-password?token="+token, created)})
	return err
}

func findOrCreateCustomer(ctx context.Context, tx *tenancy.Tx, email string) (id string, created bool, err error) {
	const find = "SELECT id::text FROM customer WHERE store_id = $1 AND email = $2 LIMIT 1"
	err = tx.QueryRow(ctx, find, tx.StoreID(), email).Scan(&id)
	if !tenancy.NoRows(err) {
		return id, false, err
	}
	err = tx.QueryRow(ctx, "INSERT INTO customer (store_id, email, email_verified) VALUES ($1, $2, false) ON CONFLICT DO NOTHING RETURNING id::text", tx.StoreID(), email).Scan(&id)
	if !tenancy.NoRows(err) {
		return id, true, err
	}
	// Another order for the same address created it first.
	if err = tx.QueryRow(ctx, find, tx.StoreID(), email).Scan(&id); tenancy.NoRows(err) {
		err = errors.New("passwordless account bootstrap insert returned no id")
	}
	return id, false, err
}

func accountAccessMessage(store, url string, created bool) Message {
	heading, name := "Your purchase is linked to your account", escape(store)
	lead := "Your purchase was linked to the " + name + " account for this email. Use the link below within 72 hours to access it — it works once."
	if created {
		heading = "Your account is ready"
		lead = "Your purchase created a " + name + " account for this email. Set a password within 72 hours to claim it — the link works once."
	}
	return Message{
		Subject: subject(store, heading),
		HTML: `<!doctype html><html><body style="font-family:-apple-system,Segoe UI,Roboto,sans-serif;max-width:560px;margin:0 auto;padding:24px;color:#222">
    <h2 style="margin:0 0 16px">` + heading + `</h2>
    <p>` + lead + `</p>
    <p><a href="` + escape(url) + `" style="display:inline-block;padding:10px 16px;background:#222;color:#fff;text-decoration:none;border-radius:6px">Access your account</a></p>
    <p>If you didn't make this purchase, ignore this email.</p>
    <hr style="border:none;border-top:1px solid #eee;margin:24px 0">
    <p style="color:#888;font-size:12px">` + name + `</p>
  </body></html>`,
		Text: heading + "\n\n" + lead + " " + url + "\n\n— " + store,
	}
}
