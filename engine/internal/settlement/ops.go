// Package settlement is the single writer of money records: payments, orderless invoice money, settlement operations and
// an order's move to Paid. A static rule (internal/staticrules) fails the build when any other package writes them.
//
// Record takes one operation. Its identity is the provider's or the business's fact (an invoice, a payment, an order, an
// order edit), never the code path that saw it, so seeing a fact again, by any path, changes nothing and causes nothing.
// The mutation, the operation row and the effect rows it may cause commit together in the caller's transaction.
//
// Money a provider has already moved is always recorded. Nothing here asks a policy before recording it; policies are
// asked only when an effect would change an entitlement.
package settlement

import (
	"fmt"
	"slices"
)

// Kind is the closed set of operations.
type Kind string

const (
	StripeInvoicePaid        Kind = "stripe_invoice_paid"
	PaymentSettled           Kind = "payment_settled"
	PaymentStateProgress     Kind = "payment_state_progress"
	OrderPaidTransition      Kind = "order_paid_transition"
	AdminDraftCreate         Kind = "admin_draft_create"
	OrderEditBalanceSettled  Kind = "order_edit_balance_settled"
	DuplicateCaptureRecorded Kind = "duplicate_capture_recorded"
	HistoricalImport         Kind = "historical_import"
	SyntheticSeed            Kind = "synthetic_seed"
	PaymentModeCorrected     Kind = "payment_mode_corrected"
	OrderPurgeKind           Kind = "order_purge"
	OperatorResolution       Kind = "operator_resolution"
	OrderRefunded            Kind = "order_refunded"
	DisputeOpened            Kind = "dispute_opened"
)

func Kinds() []Kind {
	return []Kind{StripeInvoicePaid, PaymentSettled, PaymentStateProgress, OrderPaidTransition, AdminDraftCreate, OrderEditBalanceSettled,
		DuplicateCaptureRecorded, HistoricalImport, SyntheticSeed, PaymentModeCorrected, OrderPurgeKind, OperatorResolution, OrderRefunded, DisputeOpened}
}

// EffectKind is the closed set of effects.
type EffectKind string

const (
	LicenseIssue        EffectKind = "license_issue"
	LicenseExtend       EffectKind = "license_extend"
	EditReconcile       EffectKind = "edit_reconcile"
	LoyaltyEarn         EffectKind = "loyalty_earn"
	Notification        EffectKind = "notification"
	EntitlementReversal EffectKind = "entitlement_reversal"
	AdminReview         EffectKind = "admin_review" // a task for a person; it is born terminal and never runs
)

// EffectKinds lists the effects in the order they run: within one operation a later kind waits for the earlier ones.
func EffectKinds() []EffectKind {
	return []EffectKind{LicenseIssue, LicenseExtend, EditReconcile, LoyaltyEarn, Notification, EntitlementReversal, AdminReview}
}

func (k EffectKind) rank() int { return slices.Index(EffectKinds(), k) }

func parseEffectKind(s string) (EffectKind, error) {
	if EffectKind(s).rank() < 0 {
		return "", fmt.Errorf("unknown effect kind %q", s)
	}
	return EffectKind(s), nil
}

type MutationType string

const (
	PaymentInsertType        MutationType = "payment_insert"
	PaymentStateType         MutationType = "payment_state"
	PaymentIdentityType      MutationType = "payment_gateway_identity"
	OrderPaidType            MutationType = "order_paid"
	OrderInsertType          MutationType = "order_insert"
	InvoicePaymentRecordType MutationType = "invoice_payment_record"
	OrderPurgeType           MutationType = "order_purge"
)

func MutationTypes() []MutationType {
	return []MutationType{PaymentInsertType, PaymentStateType, PaymentIdentityType, OrderPaidType, OrderInsertType, InvoicePaymentRecordType, OrderPurgeType}
}

// Classification is what a paid subscription invoice was for. It is decided once and stored on the operation.
type Classification string

const (
	FirstCycle Classification = "first_cycle"
	Renewal    Classification = "renewal"
	Adjustment Classification = "adjustment"
	Unresolved Classification = "unresolved"
)

func Classifications() []Classification {
	return []Classification{FirstCycle, Renewal, Adjustment, Unresolved}
}

func parseClassification(s *string) (*Classification, error) {
	if s == nil {
		return nil, nil
	}
	c := Classification(*s)
	if !slices.Contains(Classifications(), c) {
		return nil, fmt.Errorf("unknown invoice classification %q", *s)
	}
	return &c, nil
}

// Policy says what an operation kind is keyed by and what it may do.
type Policy struct {
	Identity  string // what Operation.ID is
	Mutations []MutationType
	Effects   []EffectKind
	// Monotone kinds only fill in or advance a payment. They have no operation row and no effects.
	Monotone bool
}

// PolicyOf is the operation table. A pair it does not list is refused, so a duplicate capture can never issue a licence
// and an import can never start fulfilment.
func PolicyOf(k Kind) (Policy, error) {
	switch k {
	case StripeInvoicePaid: // the classification narrows the effects
		return Policy{Identity: "Stripe invoice.id", Mutations: []MutationType{PaymentInsertType, OrderPaidType, InvoicePaymentRecordType},
			Effects: []EffectKind{LicenseIssue, LoyaltyEarn, Notification, LicenseExtend, EditReconcile, AdminReview}}, nil
	case PaymentSettled: // effects only when the payment clears the balance of an order that is already paid
		return Policy{Identity: "payment.id", Mutations: []MutationType{PaymentInsertType, PaymentStateType}, Effects: []EffectKind{EditReconcile, LoyaltyEarn}}, nil
	case PaymentStateProgress:
		return Policy{Identity: "payment.id", Mutations: []MutationType{PaymentInsertType, PaymentStateType, PaymentIdentityType}, Monotone: true}, nil
	case OrderPaidTransition:
		return Policy{Identity: "order.id", Mutations: []MutationType{OrderPaidType, OrderInsertType, PaymentInsertType}, Effects: []EffectKind{LicenseIssue, LoyaltyEarn, Notification}}, nil
	case AdminDraftCreate: // its own kind, so the order id stays free for the later order_paid_transition
		return Policy{Identity: "order.id", Mutations: []MutationType{OrderInsertType}}, nil
	case OrderEditBalanceSettled:
		return Policy{Identity: "order_edit.id", Mutations: []MutationType{PaymentInsertType, PaymentStateType}, Effects: []EffectKind{EditReconcile, LoyaltyEarn}}, nil
	case DuplicateCaptureRecorded: // the effect alerts an operator, nothing else
		return Policy{Identity: "payment.id of the duplicate row", Mutations: []MutationType{PaymentInsertType}, Effects: []EffectKind{Notification}}, nil
	case HistoricalImport:
		return Policy{Identity: "order.id / payment.id", Mutations: []MutationType{PaymentInsertType, OrderInsertType}}, nil
	case SyntheticSeed:
		return Policy{Identity: "order.id", Mutations: []MutationType{OrderInsertType}}, nil
	case PaymentModeCorrected:
		return Policy{Identity: "payment.id", Mutations: []MutationType{PaymentIdentityType}, Monotone: true}, nil
	case OrderPurgeKind:
		return Policy{Identity: "order.id", Mutations: []MutationType{OrderPurgeType}}, nil
	case OrderRefunded: // once per order: Refunded is final
		return Policy{Identity: "order.id", Effects: []EffectKind{EntitlementReversal}}, nil
	case DisputeOpened: // the entitlement goes when a chargeback opens; money is never moved here
		return Policy{Identity: "stripe_dispute:<dispute id>", Effects: []EffectKind{EntitlementReversal}}, nil
	case OperatorResolution:
		return Policy{Identity: "<target_kind>:<target_id>:<resolution_id>", Mutations: []MutationType{InvoicePaymentRecordType, PaymentInsertType, OrderPaidType},
			Effects: []EffectKind{LicenseIssue, LicenseExtend, LoyaltyEarn, Notification, EditReconcile}}, nil
	default:
		return Policy{}, fmt.Errorf("unknown settlement operation kind %q", string(k))
	}
}

// AuthorizedEffects is what an invoice of this classification may cause. A hold for review is always possible.
func AuthorizedEffects(c Classification) ([]EffectKind, error) {
	switch c {
	case FirstCycle: // edit_reconcile: a first invoice that lands on an order already paid
		return []EffectKind{LicenseIssue, LoyaltyEarn, Notification, EditReconcile, AdminReview}, nil
	case Renewal:
		return []EffectKind{LicenseExtend, AdminReview}, nil
	case Adjustment, Unresolved:
		return []EffectKind{AdminReview}, nil
	default:
		return nil, fmt.Errorf("unknown invoice classification %q", string(c))
	}
}

// paymentIdentity kinds are keyed by the payment row they insert, so inserting nothing means there was no new fact.
func (k Kind) paymentIdentity() bool { return k == PaymentSettled || k == DuplicateCaptureRecorded }

// consumes is true for kinds that can pay an order and so use up what it had reserved.
func (k Kind) consumes() bool {
	switch k {
	case PaymentSettled, OrderPaidTransition, StripeInvoicePaid, OrderEditBalanceSettled:
		return true
	}
	return false
}
