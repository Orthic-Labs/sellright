package settlement

import (
	"context"
	"fmt"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// InvoiceKey names one Stripe invoice. LicenceLinked and PriorFirstCycle are this engine's own evidence that the
// subscription already had its first invoice.
type InvoiceKey struct {
	AccountID                      string
	Mode                           gateway.Mode
	InvoiceID, SubscriptionID      string
	LicenceLinked, PriorFirstCycle bool
}

type InvoiceDisposition string

const (
	DispositionNew               InvoiceDisposition = "new"
	DispositionPendingAtFrontier InvoiceDisposition = "pending_at_frontier"
	DispositionApplied           InvoiceDisposition = "applied"
	DispositionPaidNoEffect      InvoiceDisposition = "paid_no_effect"
	DispositionHandledNoEffect   InvoiceDisposition = "handled_no_effect"
	DispositionUnresolved        InvoiceDisposition = "unresolved"
	DispositionIgnored           InvoiceDisposition = "ignored_non_subscription"
	DispositionVoided            InvoiceDisposition = "voided"
)

type EntitlementAction string

const (
	EntitlementNormal EntitlementAction = "normal"
	EntitlementNone   EntitlementAction = "none"
	EntitlementHold   EntitlementAction = "hold"
	EntitlementDefer  EntitlementAction = "defer"
)

type MoneyAction string

const (
	MoneyNormal             MoneyAction = "normal"
	MoneyNone               MoneyAction = "none"
	MoneyRecordOrderPayment MoneyAction = "record_order_payment"
	MoneyRecordOrderless    MoneyAction = "record_orderless"
	MoneyHold               MoneyAction = "hold_money"
	MoneyDefer              MoneyAction = "defer"
)

type InvoiceDecision struct {
	Disposition                InvoiceDisposition
	Entitlement                EntitlementAction
	Money                      MoneyAction
	RuleID, Reason, FrontierID string
}

type InitialInvoice string

const (
	IsInitial         InitialInvoice = "initial"
	NotInitial        InitialInvoice = "not_initial"
	InitialUnresolved InitialInvoice = "unresolved"
)

// InvoiceHistory knows about invoices from before this engine took over. The engine never reads that history itself.
type InvoiceHistory interface {
	Disposition(ctx context.Context, tx *tenancy.Tx, key InvoiceKey, c Classification) (InvoiceDecision, error)
	InitialInvoice(ctx context.Context, tx *tenancy.Tx, key InvoiceKey) (InitialInvoice, error)
}

// LocalInvoiceHistory uses only this engine's rows and reads no evidence as "first invoice".
type LocalInvoiceHistory struct{}

func (LocalInvoiceHistory) Disposition(context.Context, *tenancy.Tx, InvoiceKey, Classification) (InvoiceDecision, error) {
	return InvoiceDecision{Disposition: DispositionNew, Entitlement: EntitlementNormal, Money: MoneyNormal}, nil
}

func (LocalInvoiceHistory) InitialInvoice(_ context.Context, _ *tenancy.Tx, key InvoiceKey) (InitialInvoice, error) {
	if key.LicenceLinked || key.PriorFirstCycle {
		return NotInitial, nil
	}
	return IsInitial, nil
}

// ClassificationOf is what Stripe's billing_reason alone says an invoice was for. ok is false for a reason that does not
// settle it, and for nil, when Stripe sent none.
func ClassificationOf(billingReason *string) (c Classification, ok bool) {
	if billingReason == nil {
		return "", false
	}
	switch *billingReason {
	case "subscription_create":
		return FirstCycle, true
	case "subscription_cycle":
		return Renewal, true
	case "subscription_update", "subscription_threshold", "manual", "upcoming", "automatic_pending_invoice_item_invoice":
		return Adjustment, true
	}
	return "", false
}

// ClassifyInvoice decides what a paid invoice was for from Stripe's billing_reason, nil when Stripe sent none. A reason
// that does not settle it falls back to whether this is the subscription's first invoice. hold, when set, says why a
// person must look: such an invoice never extends a licence on its own.
func ClassifyInvoice(ctx context.Context, tx *tenancy.Tx, history InvoiceHistory, key InvoiceKey, billingReason *string) (c Classification, hold string, err error) {
	if c, ok := ClassificationOf(billingReason); ok {
		return c, "", nil
	}
	answer, err := history.InitialInvoice(ctx, tx, key)
	if err != nil {
		return "", "", err
	}
	switch answer {
	case IsInitial:
		return FirstCycle, "", nil
	case NotInitial:
		if billingReason == nil {
			return Renewal, "", nil
		}
		return Adjustment, fmt.Sprintf("billing_reason \"%s\" on a non-initial invoice", *billingReason), nil
	case InitialUnresolved:
		return Unresolved, "initial invoice unresolved", nil
	default:
		return "", "", fmt.Errorf("unknown initial-invoice answer %q", string(answer))
	}
}
