package account

import (
	"context"
	"net/http"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Erase is DELETE /v1/shop/account. Orders are financial records: they stay, without anything that names the person. It
// needs a proven address, because it also reaches rows found by address alone, and no running subscription, which would go
// on charging.
//
// Every table that references customer needs a step here, or the delete at the end fails; TestErasureCoversTheSchema reads
// the references from the live schema.
func (s *Service) Erase(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	if auth.CustomerToken(r) == "" {
		return unauthenticated()
	}
	if !auth.CustomerCSRFValid(r) {
		return fail(http.StatusForbidden, "CSRF_INVALID", "invalid CSRF token")
	}
	if err := s.withLockedOwner(r, st, erase); err != nil {
		return err
	}
	auth.ClearCustomerCookies(w, r)
	return httpx.WriteJSON(w, http.StatusOK, struct {
		Deleted bool `json:"deleted"`
	}{true})
}

func erase(ctx context.Context, tx *tenancy.Tx, c *auth.Customer) error {
	if !c.EmailVerified {
		return fail(http.StatusForbidden, "EMAIL_NOT_VERIFIED", "Verify your email before deleting your account.")
	}
	var subscribed bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM subscription WHERE store_id = $1 AND customer_id = $2 AND status <> 'canceled')", tx.StoreID(), c.ID).Scan(&subscribed); err != nil {
		return err
	}
	if subscribed {
		return fail(http.StatusConflict, "ACTIVE_SUBSCRIPTION_EXISTS", "cancel your active subscription before deleting your account")
	}
	where, args := owns(tx, c)
	text := func(scan func(...any) error) (s string, err error) { return s, scan(&s) }
	erased, err := collect(ctx, tx, text, `SELECT o.id::text FROM "order" o WHERE `+where, args...)
	if err != nil {
		return err
	}
	// Read before the orders lose the address and link that prove whose licences these are.
	proof, more := auth.OrderProvenanceSQL("o", 3, c)
	licences, err := collect(ctx, tx, text, `SELECT l.id::text FROM license l LEFT JOIN "order" o ON o.id = l.order_id WHERE l.store_id = $1 AND l.customer_id = $2 AND `+proof, append([]any{tx.StoreID(), c.ID}, more...)...)
	if err != nil {
		return err
	}
	store, id := tx.StoreID(), c.ID
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE "order" SET customer_id = NULL, shipping_address = NULL, billing_address = NULL, metadata = (coalesce(metadata, '{}'::jsonb) || jsonb_build_object('anonymized_at', now()))
			- 'contact' - 'email' - 'phone' - 'customerEmail' - 'guestEmail' - 'customerName' - 'customerNote' WHERE store_id = $1 AND id = ANY($2::text[]::uuid[])`, []any{store, erased}},
		{`UPDATE order_edit SET before = before - 'shippingAddress' - 'billingAddress' - 'addresses', after = after - 'shippingAddress' - 'billingAddress' - 'addresses', reason = NULL
			WHERE store_id = $1 AND order_id = ANY($2::text[]::uuid[])`, []any{store, erased}},
		{`UPDATE imported_order_modification SET shipping_address_change = NULL, billing_address_change = NULL, source_record = '{}'
			WHERE store_id = $1 AND order_id = ANY($2::text[]::uuid[]) AND (shipping_address_change IS NOT NULL OR billing_address_change IS NOT NULL)`, []any{store, erased}},
		{`UPDATE audit_log SET data = coalesce(data, '{}'::jsonb) - 'before' - 'after' - 'reason' WHERE store_id = $1 AND entity = 'order' AND action = 'edit_address' AND entity_id = ANY($2::text[])`, []any{store, erased}},
		// Afterwards nobody could find these devices again.
		{`UPDATE license_activation SET state = 'revoked', revoked_at = $3, updated_at = $3, generation = generation + 1 WHERE store_id = $1 AND license_id = ANY($2::text[]::uuid[]) AND state = 'active'`, []any{store, licences, now()}},
		// An order linked by an old, unproven address belongs to somebody else: only the link goes.
		{`UPDATE "order" SET customer_id = NULL WHERE store_id = $1 AND customer_id = $2`, []any{store, id}},
		{"UPDATE gift_card SET customer_id = NULL WHERE store_id = $1 AND customer_id = $2", []any{store, id}},
		{"UPDATE promotion_usage SET customer_id = NULL WHERE store_id = $1 AND customer_id = $2", []any{store, id}},
		{"UPDATE subscription SET customer_id = NULL WHERE store_id = $1 AND customer_id = $2", []any{store, id}},
		{"UPDATE license SET customer_id = NULL WHERE store_id = $1 AND customer_id = $2", []any{store, id}},
		{"UPDATE storekit_purchase SET customer_id = NULL WHERE store_id = $1 AND customer_id = $2", []any{store, id}}, // stays with its licence
		{"DELETE FROM sheerid_verification WHERE store_id = $1 AND customer_id = $2", []any{store, id}},
		{"DELETE FROM loyalty_ledger WHERE store_id = $1 AND customer_id = $2", []any{store, id}},
		{"DELETE FROM product_review WHERE store_id = $1 AND (customer_id = $2 OR author_email = $3)", []any{store, id, c.Email}},
		{"DELETE FROM payment_method WHERE store_id = $1 AND customer_id = $2", []any{store, id}},
		{"DELETE FROM customer_token WHERE store_id = $1 AND customer_id = $2", []any{store, id}},
		{"DELETE FROM session WHERE store_id = $1 AND customer_id = $2", []any{store, id}},
		{"UPDATE cart SET customer_id = NULL WHERE store_id = $1 AND customer_id = $2", []any{store, id}},
		{"DELETE FROM address WHERE store_id = $1 AND customer_id = $2", []any{store, id}},
		{"DELETE FROM customer_address_draft WHERE store_id = $1 AND customer_id = $2", []any{store, id}},
		{"UPDATE email_outbox SET recipient = 'erased@deleted.invalid', payload = jsonb_build_object('erased', true) WHERE store_id = $1 AND (recipient = $2 OR payload ->> 'replyTo' = $2)", []any{store, c.Email}}, // the team's copy of a contact message names the writer
		{"DELETE FROM subscriber WHERE store_id = $1 AND email = $2", []any{store, c.Email}},
		{"DELETE FROM restock_request WHERE store_id = $1 AND email = $2", []any{store, c.Email}},
		{"DELETE FROM contact_submission WHERE store_id = $1 AND email = $2", []any{store, c.Email}},
		{"UPDATE cart SET email = NULL WHERE store_id = $1 AND lower(btrim(email)) = $2", []any{store, c.Email}},
		// The audit trail stays, under the customer's id instead of the address.
		{"UPDATE audit_log SET actor = 'customer:' || $3 WHERE store_id = $1 AND actor = $2", []any{store, c.Email, id}},
		{"UPDATE audit_log SET data = data - 'email' - 'previousEmail' WHERE store_id = $1 AND entity = 'customer' AND entity_id = $2 AND action = 'email_changed'", []any{store, id}},
		{"DELETE FROM customer WHERE store_id = $1 AND id = $2", []any{store, id}},
	} {
		if _, err := tx.Exec(ctx, step.sql, step.args...); err != nil {
			return err
		}
	}
	return nil
}
