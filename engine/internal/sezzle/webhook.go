package sezzle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/disputes"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	client "github.com/Orthic-Labs/sellright/engine/internal/gateway/sezzle"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds/input"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// WebhookBodyLimit is the largest event accepted.
const WebhookBodyLimit = 256 << 10

// tooLarge has the code the source gives every refusal of its body limit on this route.
func tooLarge() error {
	return httpx.NewError(http.StatusRequestEntityTooLarge, "BAD_REQUEST", "bad request")
}

// Webhook is POST /v1/webhooks/sezzle/{storeId}/{accountId}. The signature decides which of the account's modes sent it.
// The answer says only that the event is stored. While an account's key cannot be read the answer is 503, so that Sezzle
// sends the event again: it is never called unsigned.
func (s *Service) Webhook(w http.ResponseWriter, r *http.Request) error {
	if r.ContentLength > WebhookBodyLimit {
		return tooLarge()
	}
	storeID, accountID := r.PathValue("storeId"), r.PathValue("accountId")
	unknown := httpx.NewError(http.StatusNotFound, "UNKNOWN_ACCOUNT", "Unknown account")
	if !input.UUID.MatchString(storeID) {
		return unknown
	}
	modes := []gateway.Mode{""} // a configured account has one
	if accountID == gateway.DBAccountID {
		modes = []gateway.Mode{gateway.Live, gateway.Test}
	}
	var accounts []gateway.Account
	outage := false
	for _, mode := range modes {
		a, err := s.Accounts.Named(r.Context(), storeID, gateway.Sezzle, accountID, mode)
		switch {
		case err == nil:
			accounts = append(accounts, a)
		case !gateway.NotConfigured(err):
			outage = true
			s.Log.Error("Sezzle webhook: account lookup failed", "err", err, "storeId", storeID, "mode", mode)
		}
	}
	retry := httpx.NewError(http.StatusServiceUnavailable, "SERVICE_BUSY", "account lookup unavailable; retry")
	switch {
	case len(accounts) == 0 && outage:
		return retry
	case len(accounts) == 0:
		return unknown
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, WebhookBodyLimit+1))
	if err != nil {
		return err
	}
	if len(body) > WebhookBodyLimit {
		return tooLarge()
	}
	signature, _ := auth.Header(r, "Sezzle-Signature")
	var account *gateway.Account
	for i := range accounts {
		if client.VerifySignature(body, signature, accounts[i].PrivateKey) {
			account = &accounts[i]
			break
		}
	}
	if account == nil && outage {
		return retry
	}
	if account == nil {
		return httpx.NewError(http.StatusUnauthorized, "INVALID_SIGNATURE", "Invalid signature")
	}
	n, ok := client.ParseNotice(body)
	if !ok {
		return httpx.NewError(http.StatusBadRequest, "INVALID_EVENT", "Invalid event")
	}
	eventID := ""
	if n.EventID != nil {
		eventID = *n.EventID
	} else { // the same body sent again is the same event
		h := sha256.Sum256(body)
		eventID = "body:" + hex.EncodeToString(h[:])[:48]
	}
	err = s.DB.WithStore(context.WithoutCancel(r.Context()), storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		if err := journal(ctx, tx, *account, eventID, n); err != nil || n.Dispute == nil {
			return err
		}
		return s.recordDispute(ctx, tx, *account, eventID, n)
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]bool{"received": true})
}

// journal stores the event. One that is known already is left as it is, whatever became of it.
func journal(ctx context.Context, tx *tenancy.Tx, a gateway.Account, eventID string, n client.Notice) error {
	details := struct {
		ReceivedAt  string                `json:"receivedAt"`
		DataType    *string               `json:"dataType"`
		OrderID     *string               `json:"orderUuid"`
		ReferenceID *string               `json:"referenceId"` // a hint: the worker reads the real one from the order
		Malformed   bool                  `json:"malformed,omitempty"`
		Dispute     *client.DisputeNotice `json:"dispute,omitempty"`
	}{iso(effects.Now()), n.DataType, n.OrderID, n.ReferenceID, n.Malformed, n.Dispute}
	b, err := jsonx.Marshal(details)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO gateway_event (store_id, method, account_id, mode, event_id, event_type, provider_ref, details)
		VALUES ($1, 'sezzle', $2, $3, $4, $5, $6, $7::text::jsonb) ON CONFLICT DO NOTHING`, tx.StoreID(), a.AccountID, string(a.Mode), eventID, n.Kind, n.Subject(), string(b))
	return err
}

// recordDispute tells the operators. It gives nothing back and cancels nothing: a dispute needs a person. When the order
// is not known, or two payments could be meant, the dispute is recorded without one. Another account's payment is never
// taken for this one's.
func (s *Service) recordDispute(ctx context.Context, tx *tenancy.Tx, a gateway.Account, eventID string, n client.Notice) error {
	d := disputes.Dispute{Provider: gateway.Sezzle, Actor: webhookActor, Amount: n.Dispute.Amount, Currency: n.Dispute.Currency, Reason: n.Dispute.Type, Status: deref(n.Dispute.Status),
		Details: map[string]any{"eventId": eventID, "eventType": n.Kind, "dueDate": n.Dispute.DueDate}}
	if d.Reason == nil {
		d.Reason = &n.Kind
	}
	order, dispute := "unknown", eventID
	if n.OrderID != nil {
		order = *n.OrderID
	}
	if n.DisputeID != nil {
		dispute = *n.DisputeID
	}
	d.ProviderRef = "sezzle:" + order + ":" + dispute
	if n.OrderID != nil {
		var found json.RawMessage
		err := tx.QueryRow(ctx, `SELECT coalesce(json_agg(json_build_array(p.id, p.order_id, o.code)), '[]') FROM (SELECT id, order_id FROM payment WHERE store_id = $1 AND provider_ref = $2 AND method = 'sezzle'
			AND gateway_account = $3 AND gateway_mode = $4 LIMIT 2) p LEFT JOIN "order" o ON o.id = p.order_id AND o.store_id = $1`, tx.StoreID(), *n.OrderID, a.AccountID, string(a.Mode)).Scan(&found)
		if err != nil {
			return err
		}
		var rows [][3]*string
		if err := json.Unmarshal(found, &rows); err != nil {
			return err
		}
		if len(rows) == 1 {
			d.PaymentID, d.OrderID, d.OrderCode = rows[0][0], rows[0][1], rows[0][2]
		}
	}
	_, err := s.Disputes.Record(ctx, tx, d)
	return err
}
