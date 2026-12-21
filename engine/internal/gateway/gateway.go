// Package gateway holds what every payment provider client shares: the outcome types, the provider interface, account
// resolution and the wire helpers. The provider clients are in the nmi and stripe subpackages.
//
// The one rule everything here serves: an outcome that is not known must say so. A timeout, a dropped connection, an
// unreadable body or a 5xx after a money request was sent is Pending. Calling it Declined invites a second charge;
// calling it Settled ships goods for money that never moved.
package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
)

// State is the closed set of provider outcomes. The zero value is not a state.
type State string

const (
	Settled    State = "Settled"    // the money moved
	Authorized State = "Authorized" // held, not captured
	Pending    State = "Pending"    // unknown or in flight: hold the order and reconcile, never charge again
	Declined   State = "Declined"   // the provider refused, or the approved charge was confirmed reversed
	Failed     State = "Failed"     // no charge: refused before sending, or an error the provider reports as unprocessed
)

// Outcome is what a caller may do about a State.
type Outcome int

const (
	Approved   Outcome = iota + 1
	NotCharged         // another attempt is safe
	Unknown            // another attempt is not safe
)

// Outcome classifies s. A state outside the set is Unknown with an error, so a caller that ignores the error still
// does not charge again.
func (s State) Outcome() (Outcome, error) {
	switch s {
	case Settled, Authorized:
		return Approved, nil
	case Declined, Failed:
		return NotCharged, nil
	case Pending:
		return Unknown, nil
	default:
		return Unknown, fmt.Errorf("unknown payment state %q", string(s))
	}
}

// PaymentResult is one provider answer. Metadata is the JSON stored on the payment row; nil means the source sets none.
type PaymentResult struct {
	State        State
	ProviderRef  *string
	Metadata     json.RawMessage
	ErrorMessage *string
}

// NeedsReconciliation reads the flag the recovery job and the operator list select on.
func (r PaymentResult) NeedsReconciliation() bool {
	var m struct {
		N bool `json:"needsReconciliation"`
	}
	return json.Unmarshal(r.Metadata, &m) == nil && m.N
}

// RefundResult is Settled, Pending or Failed. Pending keeps the refund reservation; Failed releases it.
type RefundResult struct {
	State        State
	ProviderRef  *string
	ErrorMessage *string
}

type Mode string

const (
	Test Mode = "test"
	Live Mode = "live"
)

func (m Mode) Valid() bool { return m == Test || m == Live }

// PaymentInput asks a provider to take or verify a payment for exactly Amount. The engine computes the amount; the
// provider only confirms it.
type PaymentInput struct {
	OrderCode      string
	StoreID        string
	AttemptID      string
	Account        *Account // nmi and sezzle
	BillingAddress map[string]any
	Amount         int64 // minor units
	Currency       string
	Token          json.RawMessage // the client's payment token, provider specific, never card data
	StripeMode     Mode            // required for stripe: a missing mode must fail, not default to test
}

type RefundInput struct {
	Account     *Account
	ProviderRef string // the settled payment
	Amount      int64
	Currency    string
	StripeMode  Mode
	StoreID     string
	// IdempotencyKey is the same for every retry of one logical refund and different for every other refund.
	IdempotencyKey string
}

// Provider is one payment method. Implementations never follow the caller's cancellation into a money request: a
// shopper closing the tab must not turn a charge in flight into an unknown one. Each call has its own deadline.
type Provider interface {
	Method() Method
	RequiresRedirect() bool
	CreatePayment(ctx context.Context, in PaymentInput) PaymentResult
	RefundPayment(ctx context.Context, in RefundInput) RefundResult
}

// Ptr returns a pointer to v.
func Ptr[T any](v T) *T { return &v }

// Fail is a payment refused before anything was sent.
func Fail(msg string) PaymentResult { return PaymentResult{State: Failed, ErrorMessage: &msg} }

// ValidInput is the shared precondition of every account-based money request. Stores are bound to their own account
// here, so one store's order can never be charged through another store's credentials.
func ValidInput(acc *Account, method Method, storeID string, amount int64, currency string) bool {
	return acc != nil && acc.Method == method && (storeID == "" || storeID == acc.StoreID) &&
		amount > 0 && amount <= 1<<53-1 && currency == "USD"
}

var ErrTestEndpoint = errors.New("a test provider endpoint is refused unless NODE_ENV=test and the host is loopback")

// Credential is re-exported so provider packages and callers name one type.
type Credential = secrets.Secret
