// Package sezzle does what a Sezzle payment needs after the shopper was sent away: it takes Sezzle's webhooks down,
// works through them, captures or releases what was authorised, and brings refunds made at Sezzle into the ledger.
//
// A webhook is only a hint. It is stored before it is answered, and everything that follows from it comes from reading
// the order at Sezzle. A capture is decided under the order's locks, the decision is committed, and only then is Sezzle
// asked for it. A repeat after a crash or a lost answer finds that decision and sends the same request id, so an
// authorisation is captured or released, never both, and never twice.
//
// Sessions are opened and verified by internal/payments, together with the other gateways.
package sezzle

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/disputes"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	client "github.com/Orthic-Labs/sellright/engine/internal/gateway/sezzle"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/payments"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Payments is the part of payments.Service that records what Sezzle says.
type Payments interface {
	// Verify reads the attempt's order at Sezzle and records what it finds.
	Verify(ctx context.Context, storeID, attemptID string) (*payments.Verified, error)
	// Finish records an outcome this package brought about. The caller holds payments.LockKey.
	Finish(ctx context.Context, storeID, attemptID string, result gateway.PaymentResult) (*payments.View, error)
}

// Deps are the collaborators. Only StockChanged may be nil.
type Deps struct {
	DB           *tenancy.DB
	Locker       *locks.Locker
	Policies     *policy.Host
	Accounts     *gateway.Accounts
	Client       *client.Client
	Payments     Payments
	Refunds      *refunds.Service
	Reservations *reservation.Service
	Settlement   *settlement.Service
	Disputes     *disputes.Service
	Mail         *mail.Service
	Log          *slog.Logger
	StockChanged func(storeSlug string)
}

type Service struct{ Deps }

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Locker == nil || d.Policies == nil || d.Accounts == nil || d.Client == nil || d.Payments == nil || d.Refunds == nil || d.Reservations == nil || d.Settlement == nil ||
		d.Disputes == nil || d.Mail == nil || d.Log == nil {
		return nil, errors.New("sezzle: a dependency is missing")
	}
	return &Service{d}, nil
}

const (
	webhookActor  = "sezzle:webhook"
	eventActor    = "system:gateway"
	recoveryActor = "system:gateway-recovery"
)

func unresolved(status string) bool {
	return status == "processing" || status == "unknown" || status == "pending"
}

func orderSubject(id string) []locks.Subject { return []locks.Subject{locks.OrderSubject{OrderID: id}} }

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func object(raw json.RawMessage) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m) // anything else has no fields
	return m
}

func text(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

// scalar is String(v) for a JSON string or number, and "" for anything else.
func scalar(raw json.RawMessage) string {
	if s := text(raw); s != "" {
		return s
	}
	var f *float64
	if json.Unmarshal(raw, &f) != nil || f == nil || math.IsInf(*f, 0) {
		return ""
	}
	if _, ok := jsnum.SafeInteger(*f); !ok {
		return ""
	}
	b, err := json.Marshal(*f)
	if err != nil {
		return ""
	}
	return string(b)
}

func set(raw json.RawMessage) bool { return len(raw) > 0 && string(raw) != "null" }

func iso(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// reference is what the attempt's session was opened with. Imported attempts keep the old system's own.
func reference(a *payments.Attempt) string {
	if v := text(object(a.Context)["orderReference"]); v != "" {
		return v
	}
	return a.ID
}
