package disputes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/nmi"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds/input"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// WebhookBodyLimit is the largest NMI event accepted.
const WebhookBodyLimit = 256 << 10

type received struct {
	Received bool   `json:"received"`
	Recorded *int64 `json:"recorded,omitempty"`
	Skipped  *int64 `json:"skipped,omitempty"`
}

type nmiChargeback struct {
	transactionID string
	amount        *int64
	reason        *string
}

type nmiEvent struct {
	id, kind    string
	chargebacks []nmiChargeback
}

// scalarText is String(v) for a JSON string or number.
func scalarText(raw json.RawMessage) (string, bool) {
	var s *string
	if json.Unmarshal(raw, &s) == nil && s != nil {
		return *s, true
	}
	var f *float64
	if json.Unmarshal(raw, &f) != nil || f == nil {
		return "", false
	}
	b, err := json.Marshal(*f) // a safe integer prints as JavaScript prints it
	return string(b), err == nil
}

// parseEvent checks only the fields the engine reads; NMI adds others freely. ok is false for a body that is not an event.
func parseEvent(raw []byte) (e nmiEvent, ok bool) {
	bounded := func(m map[string]json.RawMessage, key string, limit int) (string, bool) {
		v, sent := m[key]
		if !sent {
			return "", true
		}
		var s *string
		if json.Unmarshal(v, &s) != nil || s == nil || jsnum.Len(*s) > limit {
			return "", false
		}
		return *s, true
	}
	object := func(raw json.RawMessage) map[string]json.RawMessage {
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil {
			return nil
		}
		return m
	}
	top := object(raw)
	if top == nil {
		return e, false
	}
	var okID, okKind bool
	e.id, okID = bounded(top, "event_id", 200)
	e.kind, okKind = bounded(top, "event_type", 120)
	if !okID || !okKind {
		return e, false
	}
	bodyRaw, sent := top["event_body"]
	if !sent {
		return e, true
	}
	body := object(bodyRaw)
	if body == nil {
		return e, false
	}
	listRaw, sent := body["chargebacks"]
	if !sent {
		return e, true
	}
	var list []json.RawMessage
	if json.Unmarshal(listRaw, &list) != nil || list == nil {
		return e, false
	}
	for _, r := range list {
		m := object(r)
		if m == nil {
			return e, false
		}
		var c nmiChargeback
		if v, sent := m["id"]; sent {
			s, ok := scalarText(v)
			if !ok {
				return e, false
			}
			c.transactionID = jsnum.Trim(s)
		}
		if v, sent := m["amount"]; sent {
			s, ok := scalarText(v)
			if !ok {
				return e, false
			}
			if n, ok := jsnum.Number(s); ok && !math.IsInf(n, 0) { // decimal dollars
				if cents, ok := jsnum.SafeInteger(jsnum.Round(float64(n * 100))); ok {
					c.amount = &cents
				}
			}
		}
		if _, sent := m["reason"]; sent {
			s, ok := bounded(m, "reason", 500)
			if !ok {
				return e, false
			}
			c.reason = &s
		}
		e.chargebacks = append(e.chargebacks, c)
	}
	return e, true
}

// NMIWebhook is POST /v1/webhooks/nmi/{storeId}/{accountId}: chargebacks. The signature decides which account sent it; the
// path only narrows the search. An account whose key cannot be read right now is answered 503, never as a bad signature,
// so that NMI sends the event again.
func (s *Service) NMIWebhook(w http.ResponseWriter, r *http.Request) error {
	if r.ContentLength > WebhookBodyLimit {
		return tooLarge()
	}
	storeID, accountID := r.PathValue("storeId"), r.PathValue("accountId")
	if !input.UUID.MatchString(storeID) {
		return httpx.NewError(http.StatusNotFound, "UNKNOWN_ACCOUNT", "unknown account")
	}
	var accounts []gateway.Account
	outage := false
	for _, mode := range []gateway.Mode{gateway.Live, gateway.Test} {
		a, err := s.Accounts.Named(r.Context(), storeID, gateway.NMI, accountID, mode)
		switch {
		case err == nil:
			accounts = append(accounts, a)
		case !gateway.NotConfigured(err):
			outage = true
			s.Log.Error("NMI webhook: account lookup failed", "err", err, "storeId", storeID, "mode", mode)
		}
	}
	retry := httpx.NewError(http.StatusServiceUnavailable, "SERVICE_BUSY", "account lookup unavailable; retry")
	badSignature := httpx.NewError(http.StatusUnauthorized, "INVALID_SIGNATURE", "invalid signature")
	if len(accounts) == 0 && outage {
		return retry
	}
	if len(accounts) == 0 {
		return badSignature
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, WebhookBodyLimit+1))
	if err != nil {
		return err
	}
	if len(body) > WebhookBodyLimit {
		return tooLarge()
	}
	header, _ := auth.Header(r, "Webhook-Signature")
	var signed []gateway.Account
	for _, a := range accounts {
		if nmi.VerifySignature(body, header, a.PrivateKey, time.Now()) {
			signed = append(signed, a)
		}
	}
	if len(signed) == 0 && outage {
		return retry
	}
	if len(signed) != 1 {
		return badSignature
	}
	e, ok := parseEvent(body)
	if !ok {
		return httpx.NewError(http.StatusBadRequest, "INVALID_EVENT", "invalid event")
	}
	if e.kind != "chargeback.batch.complete" {
		return httpx.WriteJSON(w, http.StatusOK, received{Received: true})
	}
	recorded, skipped, repeated, err := s.recordBatch(context.WithoutCancel(r.Context()), storeID, signed[0], e)
	if err != nil {
		return err
	}
	if repeated {
		return httpx.WriteJSON(w, http.StatusOK, received{Received: true})
	}
	return httpx.WriteJSON(w, http.StatusOK, received{true, &recorded, &skipped})
}

// tooLarge has the code the source gives every refusal of its body limit on this route.
func tooLarge() error {
	return httpx.NewError(http.StatusRequestEntityTooLarge, "BAD_REQUEST", "bad request")
}

func (s *Service) recordBatch(ctx context.Context, storeID string, account gateway.Account, e nmiEvent) (recorded, skipped int64, repeated bool, err error) {
	stock := false
	slug := ""
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		if e.id != "" {
			b, err := jsonx.Marshal([]string{"nmi-event-v2", storeID, account.AccountID, string(account.Mode), e.id})
			if err != nil {
				return err
			}
			h := sha256.Sum256(b)
			n, err := tx.Exec(ctx, "INSERT INTO processed_event (id, store_id, type) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING", "nmi:v2:"+hex.EncodeToString(h[:]), storeID, e.kind)
			if err != nil {
				return err
			}
			if n == 0 {
				repeated = true
				return nil
			}
		}
		for _, c := range e.chargebacks {
			if c.transactionID == "" {
				skipped++
				continue
			}
			created, moved, err := s.recordChargeback(ctx, tx, account, e, c)
			if err != nil {
				return err
			}
			if created {
				recorded++
			} else {
				skipped++
			}
			stock = stock || moved
		}
		return tx.QueryRow(ctx, "SELECT slug FROM store WHERE id = $1 LIMIT 1", storeID).Scan(&slug)
	})
	if err == nil && stock && s.StockChanged != nil {
		s.StockChanged(slug)
	}
	return recorded, skipped, repeated, err
}

func (s *Service) recordChargeback(ctx context.Context, tx *tenancy.Tx, account gateway.Account, e nmiEvent, c nmiChargeback) (created, stock bool, err error) {
	// NMI's chargeback names the original transaction. Those ids repeat across accounts, so the payment must belong to the
	// account that signed; a payment with no recorded account proves nothing.
	rows, err := tx.Query(ctx, `SELECT p.id::text, p.order_id::text, o.code FROM payment p LEFT JOIN "order" o ON o.id = p.order_id AND o.store_id = p.store_id
		WHERE p.store_id = $1 AND p.provider_ref = $2 AND p.method = 'nmi' AND p.gateway_account = $3 AND p.gateway_mode = $4 LIMIT 2`, tx.StoreID(), c.transactionID, account.AccountID, string(account.Mode))
	if err != nil {
		return false, false, err
	}
	defer rows.Close()
	d := Dispute{Provider: gateway.NMI, ProviderRef: c.transactionID, Account: &account, Amount: c.amount, Reason: c.reason, Actor: nmiActor, Details: map[string]any{"eventId": null(e.id)}}
	n := 0
	for rows.Next() {
		n++
		if err := rows.Scan(&d.PaymentID, &d.OrderID, &d.OrderCode); err != nil {
			return false, false, err
		}
	}
	if err := rows.Err(); err != nil {
		return false, false, err
	}
	if n != 1 {
		d.PaymentID, d.OrderID, d.OrderCode = nil, nil, nil
		s.Log.Error("nmi chargeback for unknown transaction", "storeId", tx.StoreID(), "transactionId", c.transactionID, "gatewayAccount", account.AccountID, "gatewayMode", account.Mode)
	}
	r, err := s.Record(ctx, tx, d)
	if err != nil || !r.Created || r.OrderID == nil {
		return r.Created, false, err
	}
	out, stock, err := s.applyChargeback(ctx, tx, chargeback{*r.OrderID, r.DisputeID, c.transactionID, c.reason})
	if out == NotCancelledShipped {
		s.Log.Error("nmi chargeback on a fulfilled order — review immediately", "storeId", tx.StoreID(), "transactionId", c.transactionID, "orderCode", d.OrderCode)
	}
	return true, stock, err
}

type row struct {
	ID             string  `json:"id"`
	Provider       string  `json:"provider"`
	ProviderRef    string  `json:"providerRef"`
	GatewayAccount *string `json:"gatewayAccount"`
	GatewayMode    *string `json:"gatewayMode"`
	OrderID        *string `json:"orderId"`
	Amount         *int64  `json:"amount"`
	Currency       *string `json:"currency"`
	Reason         *string `json:"reason"`
	Status         string  `json:"status"`
	NotifiedAt     *string `json:"notifiedAt"`
	CreatedAt      string  `json:"createdAt"`
	OrderCode      *string `json:"orderCode"`
}

const isoTime = "2006-01-02T15:04:05.000Z"

// List is GET /v1/admin/disputes.
func (s *Service) List(w http.ResponseWriter, r *http.Request) error {
	var provider *string
	if q := r.URL.Query(); q.Has("provider") {
		v := q.Get("provider")
		if v != string(gateway.Stripe) && v != string(gateway.NMI) {
			return input.Invalid("provider")
		}
		provider = &v
	}
	admin, _, err := s.Auth.RequireAdmin(r)
	if err != nil {
		return err
	}
	st, err := auth.RequireStore(admin, r)
	if err != nil {
		return err
	}
	out := struct {
		Items []row `json:"items"`
	}{[]row{}}
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, `SELECT d.id::text, d.provider, d.provider_ref, d.gateway_account, d.gateway_mode, d.order_id::text, d.amount, d.currency, d.reason, d.status, d.notified_at,
			d.created_at, o.code FROM dispute d LEFT JOIN "order" o ON o.id = d.order_id AND o.store_id = d.store_id WHERE d.store_id = $1 AND ($2::text IS NULL OR d.provider = $2)
			ORDER BY d.created_at DESC LIMIT 200`, st.StoreID, provider)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x row
			var notified *time.Time
			var created time.Time
			if err := rows.Scan(&x.ID, &x.Provider, &x.ProviderRef, &x.GatewayAccount, &x.GatewayMode, &x.OrderID, &x.Amount, &x.Currency, &x.Reason, &x.Status, &notified, &created, &x.OrderCode); err != nil {
				return err
			}
			x.CreatedAt = created.UTC().Format(isoTime)
			if notified != nil {
				x.NotifiedAt = gateway.Ptr(notified.UTC().Format(isoTime))
			}
			out.Items = append(out.Items, x)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}
