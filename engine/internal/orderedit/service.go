package orderedit

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// UpdatedMail tells the customer what changed on their order.
type UpdatedMail struct {
	To                      string
	Store                   *loyalty.StoreFacts // what the mail is branded with; nil is the store as it is now
	Code, Currency          string
	AppKeys                 []*string // of the order's variants; one shared app brands the mail
	BeforeTotal, AfterTotal int64
	Changes                 []string
	Balance                 int64
	PayToken                string // not empty: the mail carries the link to pay the balance
	Reason                  *string
	OrderID, DedupeKey      string
}

// BalanceDueMail asks the customer to pay what an edit added.
type BalanceDueMail struct {
	To             string
	Code, Currency string
	AppKeys        []*string
	AmountDue      int64
	PayToken       string
	DedupeKey      string
}

// Mailer queues the edit's mail. It reports false when the store or the recipient does not take it.
type Mailer interface {
	OrderUpdated(ctx context.Context, tx *tenancy.Tx, m UpdatedMail) (bool, error)
	BalanceDue(ctx context.Context, tx *tenancy.Tx, m BalanceDueMail) (bool, error)
}

// Refunder issues an edit's refund. It talks to the payment provider, so it is called with no transaction open and with
// the order's refund lock held.
type Refunder interface {
	RefundLocked(ctx context.Context, storeID string, in refunds.Request) (*refunds.View, error)
}

// Deps are the collaborators. All are required.
type Deps struct {
	DB       *tenancy.DB
	Locker   *locks.Locker
	Policies *policy.Host
	Credit   *credit.Service
	Loyalty  *loyalty.Service
	Mail     Mailer
	Auth     *auth.Service
	// StockChanged republishes the store's availability. It is called after the commit.
	StockChanged func(storeSlug string)
	Log          *slog.Logger
}

// Links are the services that need this one themselves. They are set once, before the first request.
type Links struct {
	Settlement *settlement.Service
	Refunds    Refunder
	// RetireIntents cancels the order's open Stripe payments. One that survives makes the commit refuse.
	RetireIntents func(ctx context.Context, storeID, orderID, actor string) error
}

type Service struct {
	Deps
	Links
}

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Locker == nil || d.Policies == nil || d.Credit == nil || d.Loyalty == nil || d.Mail == nil || d.Auth == nil || d.StockChanged == nil || d.Log == nil {
		return nil, errors.New("orderedit: a dependency is missing")
	}
	return &Service{Deps: d}, nil
}

func (s *Service) Link(l Links) error {
	if l.Settlement == nil || l.Refunds == nil || l.RetireIntents == nil {
		return errors.New("orderedit: a dependency is missing")
	}
	s.Links = l
	return nil
}

var (
	_ settlement.EditActivator = (*Service)(nil)
	_ refunds.Edits            = (*Service)(nil)
)

func busy(err error) error {
	if errors.Is(err, locks.ErrUnstable) {
		return refuse(http.StatusServiceUnavailable, "ORDER_BUSY", "the order is busy — try again in a moment")
	}
	return err
}
