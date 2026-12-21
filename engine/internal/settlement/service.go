package settlement

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Credit posts the store credit an order was accepted with, after its money is recorded.
type Credit interface {
	// RedeemAfterSettlement returns why the credit could not be posted, or nil when it was. A failure to post must be
	// undone inside and returned as a Reconciliation: the payment stands either way. An error is for a broken
	// transaction only.
	RedeemAfterSettlement(ctx context.Context, tx *tenancy.Tx, in CreditRedemption) (*CreditReconciliation, error)
}

type CreditRedemption struct {
	OrderID       string
	AppliedAmount int64
	Allocation    map[string][]int64 // order line id -> cents per unit
}

// CreditReconciliation says an order's money is recorded but its store credit is not. ErrorCode is a bounded code.
type CreditReconciliation struct{ OrderID, ErrorCode string }

// Rewards posts loyalty points for paid orders.
type Rewards interface {
	PostPaidOrderRewards(ctx context.Context, tx *tenancy.Tx, in PaidOrderRewards) error
	SettleDeferredEditEarn(ctx context.Context, tx *tenancy.Tx, orderID string) error
}

type PaidOrderRewards struct {
	OrderID                  string
	PaidAt                   time.Time
	StoreName, StoreCurrency string
	StoreConfig              json.RawMessage
}

// EditActivator makes a prepared order edit live once its payment settled. It returns false when no prepared edit was
// waiting for this payment.
type EditActivator interface {
	ActivatePreparedOrderEdit(ctx context.Context, tx *tenancy.Tx, in EditActivation) (bool, error)
}

type EditActivation struct {
	OrderID, PaymentID string
	PaymentAttemptID   *string
}

// Deps are the collaborators. Only Rewards and History may be nil.
type Deps struct {
	DB           *tenancy.DB
	Locker       *locks.Locker
	Reservations *reservation.Service
	Policies     *policy.Host
	Effects      *effects.Service
	Credit       Credit
	Edits        EditActivator
	Rewards      Rewards        // nil: loyalty_earn is not ported in this build and its rows stay pending
	History      InvoiceHistory // nil: LocalInvoiceHistory
	Log          *slog.Logger
	// StrictLockOrder fails an effect that would take locks out of order inside a settlement. Tests set it. Production
	// logs instead: refusing would undo the record of money that has moved.
	StrictLockOrder bool
}

// Service records settlements and runs their effects.
type Service struct {
	Deps
	handlers map[EffectKind]handler
}

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Locker == nil || d.Reservations == nil || d.Policies == nil || d.Effects == nil || d.Credit == nil || d.Edits == nil || d.Log == nil {
		return nil, errors.New("settlement: a required dependency is missing")
	}
	if d.History == nil {
		d.History = LocalInvoiceHistory{}
	}
	s := &Service{Deps: d}
	s.handlers = s.builtin()
	return s, nil
}

// Unported lists the effects this build cannot run. Their rows are written and stay pending, together with every later
// effect of the same operation; the worker never claims them, so they are neither lost nor worn out by retries.
func (s *Service) Unported() []EffectKind {
	var out []EffectKind
	for _, k := range EffectKinds() {
		if s.handlers[k] == nil && k != AdminReview {
			out = append(out, k)
		}
	}
	return out
}
