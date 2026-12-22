package settlement

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/policy"
)

// Payload is what an effect needs to run later on its own. It holds identities only, never derived state, and is not
// changed once written. The type decides the effect kind.
type Payload interface {
	Kind() EffectKind
	order() string // the order it concerns, or ""
}

// ActorKind says who committed the edit behind an effect; "" when money caused it, or when it was written before the
// field existed.
type ActorKind string

const (
	Human ActorKind = "human"
	Agent ActorKind = "agent"
)

// Variant is the path an order was paid on.
type Variant string

const (
	Settle       Variant = "settle"        // a gateway settlement
	Checkout     Variant = "checkout"      // paid inside checkout: zero total or a full gift card
	DeferredEdit Variant = "deferred_edit" // points held back until an edit's balance was paid
)

type SubscriptionLink struct {
	OperationKind        string `json:"operationKind"`
	OperationID          string `json:"operationId"`
	StripeSubscriptionID string `json:"stripeSubscriptionId"`
}

type LicenseIssuePayload struct {
	OrderID    string  `json:"orderId"`
	CustomerID *string `json:"customerId"`
	PaidAt     string  `json:"paidAt"`
	// Link ties the licence to its subscription. Issue false links only: the order was not newly paid.
	Link           *SubscriptionLink `json:"link,omitempty"`
	Issue          *bool             `json:"issue,omitempty"`
	ReservationIDs []string          `json:"reservationIds,omitempty"` // what this settlement used up, for information
}

type LicenseExtendPayload struct {
	StripeSubscriptionID string `json:"stripeSubscriptionId"`
	InvoiceID            string `json:"invoiceId"`
	NoOrder              bool   `json:"noOrder,omitempty"`
}

type EditReconcilePayload struct {
	OrderID    string    `json:"orderId"`
	CustomerID *string   `json:"customerId"`
	PaidAt     string    `json:"paidAt"`
	ActorKind  ActorKind `json:"actorKind,omitempty"`
	Approval   *Approval `json:"issuanceApprovedBy,omitempty"`
}

// Approval is a person's permission to issue licences an effect was holding back, good for that effect and order only.
type Approval struct {
	AdminUserID string `json:"adminUserId"`
	Email       string `json:"email"`
	At          string `json:"at"`
	EffectID    string `json:"effectId"`
	OrderID     string `json:"orderId"`
}

type LoyaltyEarnPayload struct {
	Variant Variant `json:"variant"`
	OrderID string  `json:"orderId"`
	PaidAt  string  `json:"paidAt,omitempty"`
}

type NotificationPayload struct {
	Variant    Variant `json:"variant"`
	OrderID    string  `json:"orderId"`
	GuestEmail *string `json:"guestEmail"`
	ItemCount  int64   `json:"itemCount"`
}

type EntitlementReversalPayload struct {
	OrderID string                `json:"orderId"`
	Reason  policy.ReversalReason `json:"reason"`
}

// AdminReviewPayload asks a person to look at an operation. The Failed fields name the effect that gave up.
type AdminReviewPayload struct {
	Reason           string     `json:"reason,omitempty"`
	FailedEffectKind EffectKind `json:"failedEffectKind,omitempty"`
	FailedEffectID   string     `json:"failedEffectId,omitempty"`
	// The paid invoice a person has to look at, what it was taken for, and what the invoice history said about it.
	InvoiceID            string             `json:"invoiceId,omitempty"`
	Classification       Classification     `json:"classification,omitempty"`
	Disposition          InvoiceDisposition `json:"disposition,omitempty"`
	StripeSubscriptionID string             `json:"stripeSubscriptionId,omitempty"`
}

func (LicenseIssuePayload) Kind() EffectKind        { return LicenseIssue }
func (LicenseExtendPayload) Kind() EffectKind       { return LicenseExtend }
func (EditReconcilePayload) Kind() EffectKind       { return EditReconcile }
func (LoyaltyEarnPayload) Kind() EffectKind         { return LoyaltyEarn }
func (NotificationPayload) Kind() EffectKind        { return Notification }
func (EntitlementReversalPayload) Kind() EffectKind { return EntitlementReversal }
func (AdminReviewPayload) Kind() EffectKind         { return AdminReview }

func (p LicenseIssuePayload) order() string        { return p.OrderID }
func (LicenseExtendPayload) order() string         { return "" }
func (p EditReconcilePayload) order() string       { return p.OrderID }
func (p LoyaltyEarnPayload) order() string         { return p.OrderID }
func (p NotificationPayload) order() string        { return p.OrderID }
func (p EntitlementReversalPayload) order() string { return p.OrderID }
func (AdminReviewPayload) order() string           { return "" }

// EffectRequest asks Record for one effect row.
type EffectRequest struct {
	Payload Payload
	// Resolution marks a review task as final by design. A held outcome leaves it nil.
	Resolution *Resolution
}

type Resolution struct {
	Actor  string
	RuleID string
}

const isoTime = "2006-01-02T15:04:05.000Z"

// ISO is Date.toISOString.
func ISO(t time.Time) string { return t.UTC().Format(isoTime) }

func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, s)
	return t.Truncate(time.Millisecond), err
}

// decode reads a stored payload. A payload that does not name what the effect acts on is an error: the effect retries
// and then goes to a person, and never runs against nothing.
func decode[P Payload](raw json.RawMessage) (p P, err error) {
	if err = json.Unmarshal(raw, &p); err != nil {
		return p, fmt.Errorf("unreadable %s payload", p.Kind())
	}
	if p.Kind() != LicenseExtend && p.order() == "" {
		return p, errors.New("effect payload names no order")
	}
	return p, nil
}

// PaidOrder describes an order that just became paid.
type PaidOrder struct {
	OrderID    string
	CustomerID *string
	PaidAt     time.Time
	Variant    Variant // Settle or Checkout
	GuestEmail *string
	ItemCount  int64
}

// PaidOrderEffects are the effects of an order becoming paid.
func PaidOrderEffects(p PaidOrder) []EffectRequest {
	at := ISO(p.PaidAt)
	return []EffectRequest{
		{Payload: LicenseIssuePayload{OrderID: p.OrderID, CustomerID: p.CustomerID, PaidAt: at}},
		{Payload: LoyaltyEarnPayload{Variant: p.Variant, OrderID: p.OrderID, PaidAt: at}},
		{Payload: NotificationPayload{Variant: p.Variant, OrderID: p.OrderID, GuestEmail: p.GuestEmail, ItemCount: p.ItemCount}},
	}
}

// EditBalanceEffects are the effects of clearing an edited order's balance. actor is set only by the edit commit: an
// agent's edit must never issue a licence.
func EditBalanceEffects(orderID string, customerID *string, deferredEarn bool, actor ActorKind, now time.Time) []EffectRequest {
	out := []EffectRequest{{Payload: EditReconcilePayload{OrderID: orderID, CustomerID: customerID, PaidAt: ISO(now), ActorKind: actor}}}
	if deferredEarn {
		out = append(out, EffectRequest{Payload: LoyaltyEarnPayload{Variant: DeferredEdit, OrderID: orderID}})
	}
	return out
}
