// Package policy lets an application compiled into the engine decide payment questions at fixed points inside the
// engine's own transactions.
//
// The engine owns attempts, reservations, provider calls and money records. A hook sees rows already locked under the
// Held it is given, never calls a provider and never writes a payment. Three outcomes stay distinct: a veto or refusal
// is the policy's answer and rolls the caller's transaction back; an UnavailableError means the policy gave no answer.
// Neither may ever undo money a provider has already moved, which is why no hook runs between a capture and its record.
package policy

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Provider is the tender an attempt is for. GiftCard, Manual and ZeroTotal are placement tenders: no provider is called.
type Provider string

const (
	NMI       Provider = "nmi"
	Stripe    Provider = "stripe"
	Sezzle    Provider = "sezzle"
	GiftCard  Provider = "gift_card"
	Manual    Provider = "manual"
	ZeroTotal Provider = "zero_total"
)

type Purpose string

const (
	Checkout  Purpose = "checkout"  // the order is PendingPayment
	Balance   Purpose = "balance"   // the order is paid and owes more after an edit
	Placement Purpose = "placement" // the tender is recorded in the transaction that creates or pays the order
)

type Order struct {
	ID, StoreID, Code string
	State             orderstate.State
	Currency          string
	GrandTotal        int64
	CustomerID        *string
	Metadata          json.RawMessage
}

// Veto refuses one request. It is stateless: the next request asks again. Code is the wire code, Message is shown to the
// shopper, State fills the response's state field when set.
type Veto struct {
	Code, Message string
	State         *string
}

// ReservationRequest asks the engine to hold something for the order. There is no expiry: a provider may move money for
// the order at any later time.
type ReservationRequest struct {
	Kind     string // namespaced by the policy
	OwnerKey string
	Holder   json.RawMessage // nil means {}; the engine never reads it

	ReleaseOnFullRefund bool
}

type AttemptInput struct {
	Provider     Provider
	Purpose      Purpose
	Order        Order
	Reservations []reservation.Row // every reservation of the order, any state
	Held         *locks.Held
}

// AttemptDecision must say Allow or carry a Veto. The zero value is neither and counts as no answer.
type AttemptDecision struct {
	Allow   bool
	Veto    *Veto
	Reserve []ReservationRequest
}

type CaptureInput struct {
	Order        Order
	AttemptID    string
	Amount       int64
	Currency     string
	ProviderRef  string // the Sezzle order the capture targets
	Reservations []reservation.Row
	Held         *locks.Held
}

type CaptureAction string

const (
	Capture       CaptureAction = "capture"
	CancelCapture CaptureAction = "cancel" // release the authorization instead
)

type CaptureDecision struct {
	Action CaptureAction
	Reason string // a machine code, stored on the attempt; required with CancelCapture
}

// InvoiceCycle is what a paid subscription invoice means for the licence.
type InvoiceCycle string

const (
	FirstCycle InvoiceCycle = "first_cycle"
	Renewal    InvoiceCycle = "renewal"
)

type InvoiceEffectKind string

const (
	Issuance         InvoiceEffectKind = "issuance"
	RenewalExtension InvoiceEffectKind = "renewal_extension"
)

type Subscription struct {
	ID, Status         string // Status is "absent" when no row exists
	LicenseID, OrderID *string
}

type License struct {
	ID, Status              string
	ExpiresAt, UpdatesUntil *time.Time
	Metadata                json.RawMessage
}

type InvoiceEffectInput struct {
	OperationID    string
	Effect         InvoiceEffectKind
	Cycle          InvoiceCycle
	InvoiceID      string
	SubscriptionID string
	Subscription   Subscription
	License        *License
	Order          *Order
	Held           *locks.Held
}

type InvoiceAction string

const (
	ApplyEffect    InvoiceAction = "apply"
	TerminalEffect InvoiceAction = "terminal" // needs a human; the money stays recorded
)

type AdminTask struct{ Title, Detail string }

type InvoiceDecision struct {
	Action InvoiceAction
	Code   string
	Task   AdminTask
}

type IssuanceInput struct {
	Order        Order
	Reservations []reservation.Row
	Held         *locks.Held
}

type Audit struct {
	Action string
	Data   map[string]any
}

// IssuanceVerdict blocks issuance unless OK. MetadataPatch is merged into the metadata of every licence of the order.
type IssuanceVerdict struct {
	OK            bool
	MetadataPatch map[string]any
	Code          string
	Audit         *Audit
}

type ReversalReason string

const (
	FullRefund ReversalReason = "full_refund"
	Chargeback ReversalReason = "chargeback"
)

type ReversalInput struct {
	OrderID     string
	Reason      ReversalReason
	OperationID string
	Held        *locks.Held
}

// ResponseInput describes money already recorded; the hook may only describe the answer.
type ResponseInput struct {
	Order             Order
	RecordedPaymentID *string
	Held              *locks.Held
}

// ResponseOverride replaces the payment route's success body with a 409.
type ResponseOverride struct {
	Code    string
	Message string // "" means Code
	State   *string
}

// Policy is one application's hooks. BeforePaymentAttempt is required; a nil hook is not consulted.
type Policy struct {
	ID string

	// ParseExtension validates this policy's block of the checkout request; nil raw means the block was absent, and a nil
	// result means the policy treats it as absent. Without the hook any block is refused.
	ParseExtension       func(raw json.RawMessage) (parsed json.RawMessage, ok bool)
	CheckoutEligibility  func(ctx context.Context, tx *tenancy.Tx, in EligibilityInput) (*Refusal, error)
	OnCheckoutOrder      func(ctx context.Context, tx *tenancy.Tx, in CheckoutOrderInput) (CheckoutOrderResult, error)
	CheckoutReplay       func(ctx context.Context, tx *tenancy.Tx, in ReplayInput) (ReplayDecision, error)
	LegacyFingerprint    func(ctx context.Context, tx *tenancy.Tx, in FingerprintInput) (string, error)
	BeforePaymentAttempt func(ctx context.Context, tx *tenancy.Tx, in AttemptInput) (AttemptDecision, error)
	BeforeCapture        func(ctx context.Context, tx *tenancy.Tx, in CaptureInput) (CaptureDecision, error)
	// AuthorizeInvoiceEffect and RevalidateForIssuance run with the effect, never in the transaction that records money.
	AuthorizeInvoiceEffect func(ctx context.Context, tx *tenancy.Tx, in InvoiceEffectInput) (InvoiceDecision, error)
	RevalidateForIssuance  func(ctx context.Context, tx *tenancy.Tx, in IssuanceInput) (IssuanceVerdict, error)
	// OnReservationTransition mirrors a reservation change into the policy's own rows, in the same transaction.
	OnReservationTransition func(ctx context.Context, tx *tenancy.Tx, t reservation.Transition) error
	ShapeResponse           func(ctx context.Context, tx *tenancy.Tx, in ResponseInput) (*ResponseOverride, error)
	OnEntitlementReversal   func(ctx context.Context, tx *tenancy.Tx, in ReversalInput) error
	// LockPlan names more rows to lock for a subject. It must only read.
	LockPlan func(ctx context.Context, tx *tenancy.Tx, subject locks.Subject) (locks.Plan, error)
}

// Default allows every attempt: the engine without an application policy.
func Default() Policy {
	return Policy{ID: "sellright-default", BeforePaymentAttempt: func(context.Context, *tenancy.Tx, AttemptInput) (AttemptDecision, error) {
		return AttemptDecision{Allow: true}, nil
	}}
}

// VetoError carries a policy's veto. The caller's transaction must roll back.
type VetoError struct{ Veto Veto }

func (e *VetoError) Error() string { return e.Veto.Message }

// RefusalError carries a checkout refusal with its own wire shape. The checkout must roll back.
type RefusalError struct{ Refusal Refusal }

func (e *RefusalError) Error() string { return e.Refusal.Message }

// UnavailableError reports a hook that gave no answer: it failed, panicked or returned a malformed decision. Nothing it
// wrote remains. It has no Unwrap, so a deadlock inside a hook is not mistaken for one of the engine's own statements.
type UnavailableError = reservation.PolicyUnavailableError

// CompositionError reports two policies that claimed one thing.
type CompositionError struct {
	Kind, OwnerKey string
	PolicyIDs      []string
}

func (e *CompositionError) Error() string {
	return fmt.Sprintf("composition conflict on (%s, %s) requested by policies %s", e.Kind, e.OwnerKey, strings.Join(e.PolicyIDs, ", "))
}
