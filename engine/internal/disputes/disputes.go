// Package disputes records chargebacks. A dispute is recorded once per provider identity, told to the operators once, and
// takes the order's entitlements away when it opens. Money is never moved here: the provider already took it.
package disputes

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Deps are the collaborators. Only StockChanged may be nil.
type Deps struct {
	DB           *tenancy.DB
	Locker       *locks.Locker
	Accounts     *gateway.Accounts
	Settlement   *settlement.Service
	Reservations *reservation.Service
	Loyalty      *loyalty.Service
	Mail         *mail.Service
	Auth         *auth.Service
	Log          *slog.Logger
	StockChanged func(storeSlug string)
}

type Service struct{ Deps }

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Locker == nil || d.Accounts == nil || d.Settlement == nil || d.Reservations == nil || d.Loyalty == nil || d.Mail == nil || d.Auth == nil || d.Log == nil {
		return nil, errors.New("disputes: a dependency is missing")
	}
	return &Service{d}, nil
}

// Dispute is what a provider reported.
type Dispute struct {
	Provider                              gateway.Method
	ProviderRef, Actor                    string
	Account                               *gateway.Account // NMI only, and required for it: ids repeat across its accounts
	PaymentID, OrderID, OrderCode, Reason *string
	Currency                              *string
	Amount                                *int64
	Status                                string // "" is open
	Details                               map[string]any
}

// Recorded is the result of Record. Created is false when the provider repeated itself; nothing was done then.
type Recorded struct {
	Created   bool
	DisputeID string
	OrderID   *string
}

func null(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Record inserts the dispute and, the first time only, writes the audit row, the merchant event and the operator mail.
func (s *Service) Record(ctx context.Context, tx *tenancy.Tx, d Dispute) (Recorded, error) {
	var account, mode *string
	switch {
	case d.Provider == gateway.NMI:
		if d.Account == nil || jsnum.Trim(d.Account.AccountID) == "" || !d.Account.Mode.Valid() {
			return Recorded{}, errors.New("NMI dispute requires an authenticated gateway account and mode")
		}
		account, mode = &d.Account.AccountID, gateway.Ptr(string(d.Account.Mode))
	case d.Account != nil:
		return Recorded{}, errors.New("Dispute gateway identity is only supported for NMI")
	}
	if d.Status == "" {
		d.Status = "open"
	}
	var details *string
	if d.Details != nil {
		b, err := jsonx.Marshal(d.Details)
		if err != nil {
			return Recorded{}, err
		}
		details = gateway.Ptr(string(b))
	}
	out := Recorded{Created: true, OrderID: d.OrderID}
	err := tx.QueryRow(ctx, `INSERT INTO dispute (store_id, provider, provider_ref, gateway_account, gateway_mode, payment_id, order_id, amount, currency, reason, status, details)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::text::jsonb) ON CONFLICT DO NOTHING RETURNING id::text`, tx.StoreID(), string(d.Provider), d.ProviderRef, account, mode,
		d.PaymentID, d.OrderID, d.Amount, d.Currency, d.Reason, d.Status, details).Scan(&out.DisputeID)
	if tenancy.NoRows(err) {
		out = Recorded{}
		err = tx.QueryRow(ctx, `SELECT id::text, order_id::text FROM dispute WHERE store_id = $1 AND provider = $2 AND provider_ref = $3
			AND gateway_account IS NOT DISTINCT FROM $4 AND gateway_mode IS NOT DISTINCT FROM $5 LIMIT 1`, tx.StoreID(), string(d.Provider), d.ProviderRef, account, mode).Scan(&out.DisputeID, &out.OrderID)
		if tenancy.NoRows(err) {
			err = nil
		}
		return out, err
	}
	if err != nil {
		return Recorded{}, err
	}
	audit := map[string]any{"provider": d.Provider, "providerRef": d.ProviderRef, "amount": d.Amount, "reason": d.Reason, "orderCode": d.OrderCode}
	event := map[string]any{"code": d.OrderCode, "provider": d.Provider, "disputeId": d.ProviderRef, "amount": d.Amount, "reason": d.Reason}
	dedupe := "dispute_alert:" + string(d.Provider) + ":" + d.ProviderRef
	if d.Account != nil {
		for _, m := range []map[string]any{audit, event} {
			m["gatewayAccount"], m["gatewayMode"], m["disputeRecordId"] = account, mode, out.DisputeID
		}
		dedupe = "dispute_alert:nmi:v2:" + out.DisputeID
	}
	entity := d.ProviderRef
	if d.OrderID != nil {
		entity = *d.OrderID
	}
	if err := effects.Audit(ctx, tx, d.Actor, "order", entity, "dispute_opened", audit); err != nil {
		return Recorded{}, err
	}
	if err := events.Emit(ctx, tx, "order.dispute_opened", event); err != nil {
		return Recorded{}, err
	}
	n, err := s.Mail.SendDisputeAlert(ctx, tx, mail.DisputeAlert{Provider: string(d.Provider), ProviderRef: d.ProviderRef, Status: d.Status, DedupePrefix: dedupe, OrderCode: d.OrderCode,
		Currency: d.Currency, Reason: d.Reason, Amount: d.Amount})
	if err != nil || n == 0 {
		return out, err
	}
	_, err = tx.Exec(ctx, "UPDATE dispute SET notified_at = $3 WHERE id = $1 AND store_id = $2", out.DisputeID, tx.StoreID(), effects.Now())
	return out, err
}

// ReverseEntitlement queues taking back what the order granted. id names the dispute, so a repeat adds nothing.
func (s *Service) ReverseEntitlement(ctx context.Context, tx *tenancy.Tx, id, orderID string) error {
	_, err := s.Settlement.Record(ctx, tx, settlement.Operation{Kind: settlement.DisputeOpened, ID: id, OrderID: orderID, Deferred: true,
		Effects: []settlement.EffectRequest{{Payload: settlement.EntitlementReversalPayload{OrderID: orderID, Reason: policy.Chargeback}}}})
	return err
}

// StripeDispute is a charge.dispute.created event.
type StripeDispute struct {
	ID, IntentID   string // IntentID "" when the event names none
	Reason, Status *string
	Amount         *int64
}

// RecordStripe records a Stripe dispute and reverses the order's entitlement. The order itself is left to staff.
func (s *Service) RecordStripe(ctx context.Context, tx *tenancy.Tx, d StripeDispute) error {
	in := Dispute{Provider: gateway.Stripe, ProviderRef: d.ID, Amount: d.Amount, Reason: d.Reason, Actor: "stripe:webhook"}
	if d.Status != nil {
		in.Status = *d.Status
	}
	var metadata json.RawMessage
	if d.IntentID != "" {
		err := tx.QueryRow(ctx, `SELECT p.id::text, p.order_id::text, o.code, o.metadata FROM payment p LEFT JOIN "order" o ON o.id = p.order_id AND o.store_id = p.store_id
			WHERE p.store_id = $1 AND p.method = 'stripe' AND p.provider_ref = $2 LIMIT 1`, tx.StoreID(), d.IntentID).Scan(&in.PaymentID, &in.OrderID, &in.OrderCode, &metadata)
		if err != nil && !tenancy.NoRows(err) {
			return err
		}
	}
	r, err := s.Record(ctx, tx, in)
	if err != nil || !r.Created || r.OrderID == nil || orderstate.ReconciliationRequired(metadata) {
		return err
	}
	return s.ReverseEntitlement(ctx, tx, "stripe_dispute:"+d.ID, *r.OrderID)
}
