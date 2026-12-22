// Package refunds gives money back: one staff request becomes one reserved refund row, one provider call and one set of
// effects, whatever crashes or repeats in between.
//
// A refund is reserved in a committed transaction before the provider is called, and no transaction is open during the
// call. An answer that is not clear leaves the refund Pending: it still counts against the payment, and it is looked up
// at the provider, never sent again under another key. The request, the provider's webhook and the operator's check all
// end in Finalize, so stock, licences, points, store credit and mail happen once.
package refunds

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Error is a refusal with its HTTP status. The message is shown to staff and gives the wire code.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

func refuse(status int, message string) error { return &Error{status, message} }

func conflict(message string) error { return refuse(http.StatusConflict, message) }

// Edits is the order-edit side of a refund that hands back what an edit took off the total. NoEdits is used until the
// order-edit package exists.
type Edits interface {
	// RemovedUnits is what an accepted edit that is not live yet will take away, by order line.
	RemovedUnits(ctx context.Context, tx *tenancy.Tx, orderID, editID string) (map[string]int64, error)
	// BindRefund ties the reserved refund to the edit that asked for it.
	BindRefund(ctx context.Context, tx *tenancy.Tx, orderID, editID, refundID string) error
	// ActivateForRefund makes the edit live once its refund settled. The money has moved: a failure to activate must be
	// kept on the edit and not returned.
	ActivateForRefund(ctx context.Context, tx *tenancy.Tx, orderID, refundID string) error
}

// NoEdits refuses to start a refund for a staged edit, and leaves a staged edit waiting when its refund settles.
type NoEdits struct{}

var errNoEdits = errors.New("staged order edits are not served by this engine")

func (NoEdits) RemovedUnits(context.Context, *tenancy.Tx, string, string) (map[string]int64, error) {
	return nil, errNoEdits
}
func (NoEdits) BindRefund(context.Context, *tenancy.Tx, string, string, string) error {
	return errNoEdits
}
func (NoEdits) ActivateForRefund(context.Context, *tenancy.Tx, string, string) error { return nil }

// Deps are the collaborators. Only StockChanged and AnchorImported may be nil.
type Deps struct {
	DB           *tenancy.DB
	Locker       *locks.Locker
	Accounts     *gateway.Accounts
	Providers    *gateway.Registry
	Reservations *reservation.Service
	Settlement   *settlement.Service
	Loyalty      *loyalty.Service
	Mail         *mail.Service
	Edits        Edits
	Auth         *auth.Service
	Log          *slog.Logger
	StockChanged func(storeSlug string) // called after the commit
	// AnchorImported freezes the proven placement of an imported order that was paid with store credit, before its first
	// refund, on tx and under the order's locks. nil refuses such a refund (ErrImportedOrigin).
	AnchorImported func(ctx context.Context, tx *tenancy.Tx, orderID string) error
}

// Service requests and settles refunds. It keeps no state.
type Service struct{ Deps }

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Locker == nil || d.Accounts == nil || d.Providers == nil || d.Reservations == nil || d.Settlement == nil || d.Loyalty == nil ||
		d.Mail == nil || d.Edits == nil || d.Auth == nil || d.Log == nil {
		return nil, errors.New("refunds: a dependency is missing")
	}
	return &Service{d}, nil
}

func (s *Service) stockChanged(slug string) {
	if s.StockChanged != nil && slug != "" {
		s.StockChanged(slug)
	}
}

func orderSubject(id string) []locks.Subject { return []locks.Subject{locks.OrderSubject{OrderID: id}} }

// PendingEditError says that an accepted edit still has to go live before the order's money can change.
type PendingEditError struct{}

const PendingEditCode = "ORDER_EDIT_PENDING"

func (*PendingEditError) Error() string {
	return "Resolve the prepared order edit before changing its economics."
}

// AssertNoPendingEdit returns a PendingEditError when an edit other than allow is staged.
func AssertNoPendingEdit(ctx context.Context, tx *tenancy.Tx, orderID, allow string) error {
	rows, err := tx.Query(ctx, "SELECT id::text, settlement FROM order_edit WHERE store_id = $1 AND order_id = $2", tx.StoreID(), orderID)
	if err != nil {
		return err
	}
	defer rows.Close()
	pending := false
	for rows.Next() {
		var id string
		var settlement json.RawMessage
		if err := rows.Scan(&id, &settlement); err != nil {
			return err
		}
		pending = pending || id != allow && orderstate.PendingEditStage(settlement)
	}
	if err := rows.Err(); err != nil || !pending {
		return err
	}
	return &PendingEditError{}
}
