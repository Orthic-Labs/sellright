package payments

import (
	"context"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// AlertKind is the closed set of audit actions that mean money needs a person.
type AlertKind string

const (
	PaymentAfterCancel AlertKind = "payment_after_cancel" // written by the settlement, for any provider
	VerifyFailed       AlertKind = "stripe_verify_failed"
	DuplicatePayment   AlertKind = "duplicate_payment"
	ModeMismatch       AlertKind = "stripe_mode_mismatch"
	Unresolvable       AlertKind = "stripe_intent_unresolvable"
)

func (k AlertKind) title() string {
	switch k {
	case PaymentAfterCancel:
		return "Payment received for a cancelled order"
	case VerifyFailed:
		return "Stripe payment could not be verified"
	case DuplicatePayment:
		return "Duplicate payment captured"
	case ModeMismatch:
		return "Stripe event for a different mode"
	case Unresolvable:
		return "Stripe payment could not be resolved"
	}
	return string(k)
}

// Alert is captured or moving money that could not be applied. It must never be dropped quietly.
type Alert struct {
	Kind                                      AlertKind
	Actor, Detail                             string
	OrderID, OrderCode, ProviderRef, Currency *string
	Amount                                    *int64
	Data                                      map[string]any
	Quiet                                     bool // no mail, only the audit row
}

// RecordAlert writes the audit row staff see under Payment reconciliation, and mails the operators.
func (s *Service) RecordAlert(ctx context.Context, tx *tenancy.Tx, a Alert) error {
	data := map[string]any{"needsReconciliation": true, "orderCode": a.OrderCode, "providerRef": a.ProviderRef, "amount": a.Amount, "currency": a.Currency, "reason": a.Detail}
	for k, v := range a.Data {
		data[k] = v
	}
	entity := a.OrderID
	if entity == nil {
		entity = a.ProviderRef
	}
	if entity == nil {
		b, err := jsonx.Marshal(data)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO audit_log (store_id, actor, entity, action, data) VALUES ($1, $2, 'order', $3, $4::text::jsonb)", tx.StoreID(), a.Actor, string(a.Kind), string(b)); err != nil {
			return err
		}
	} else if err := effects.Audit(ctx, tx, a.Actor, "order", *entity, string(a.Kind), data); err != nil {
		return err
	}
	if a.Quiet {
		return nil
	}
	return s.Mail.SendPaymentAlert(ctx, tx, mail.PaymentAlert{Kind: string(a.Kind), Title: a.Kind.title(), Detail: a.Detail, ProviderRef: a.ProviderRef, OrderID: a.OrderID,
		OrderCode: a.OrderCode, Amount: a.Amount, Currency: a.Currency})
}

func (s *Service) observe(ctx context.Context, storeID, attemptID, status string) {
	gateway.RecordObservationDetached(ctx, s.DB, s.Log, storeID, gateway.AttemptKey{AttemptID: attemptID}, gateway.Observation{Status: status})
}

func iso(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
