package cart

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// reopenActor is the actor recorded when a shopper takes a cart back.
const reopenActor = "shopper:cart-reopen"

// UnpaidOrder is what the Stripe search needs to know about an order.
type UnpaidOrder struct {
	ID, Code, Currency string
	GrandTotal         int64
	Metadata           json.RawMessage
}

// Stripe is the provider side of reopening a cart. No transaction is open while it is called.
type Stripe interface {
	// Discoverable is true when the store uses Stripe, so that intents this engine lost track of can exist and be found.
	Discoverable(ctx context.Context, st *Store) (bool, error)
	// DiscoverUntracked searches Stripe for intents of an order that has none on record. held is true when the search
	// failed: the order must then not be cancelled.
	DiscoverUntracked(ctx context.Context, storeID string, o UnpaidOrder) (held bool, err error)
	// CancelIntents cancels the order's open intents. One that has succeeded settles the order instead.
	CancelIntents(ctx context.Context, storeID, orderID, actor string) error
}

type reopenOutcome int

const (
	reopened          reopenOutcome = iota
	reopenNotFound                  // no such cart, or it was merged or has no order
	reopenPaid                      // the order is paid, or past payment
	reopenPaymentOpen               // money may be moving; the shopper continues at checkout
)

var errReopenRaced = errors.New("cart reopen raced")

// Reopen is POST /v1/shop/cart/{token}/reopen: the shopper left the payment step to change the cart. The unpaid order is
// cancelled and the same cart, lines included, is active again; the next checkout makes a new order.
//
// No money is stranded. Open intents are cancelled at Stripe first, and an order whose payment is in flight, unresolved
// or unknown is refused. The conditions are checked again under the order's locks just before the cancellation.
func (s *Service) Reopen(w http.ResponseWriter, r *http.Request) error {
	st, err := s.admit(r)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", httpx.NoStore)
	outcome, err := s.reopen(r.Context(), st, pathToken(r))
	var unreconciled *reservation.ReconciliationRequiredError
	if errors.As(err, &unreconciled) {
		return httpx.NewError(http.StatusConflict, reservation.ReconciliationRequiredCode, err.Error())
	}
	if err != nil {
		return err
	}
	switch outcome {
	case reopened:
	case reopenNotFound:
		return errNotFound
	case reopenPaid:
		return httpx.NewError(http.StatusConflict, "ORDER_ALREADY_PAID", "this order is already paid")
	case reopenPaymentOpen:
		return httpx.NewError(http.StatusConflict, "PAYMENT_IN_PROGRESS", "a payment for this order is in progress")
	default:
		return errors.New("cart: unknown reopen outcome")
	}
	var out *Response
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		row, err := ByToken(ctx, tx, pathToken(r), false)
		if err != nil {
			return err
		}
		if row == nil {
			return errNotFound
		}
		out, err = s.CartResponse(ctx, tx, st, row, ResponseOptions{Token: auth.CustomerToken(r)})
		return err
	})
	if err != nil {
		return answer(w, r, err)
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) reopen(ctx context.Context, st *Store, token string) (reopenOutcome, error) {
	var row *Row
	var order UnpaidOrder
	state, hasIntent, inFlight := "", false, false
	err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		row, err = readRow(ctx, tx, "SELECT "+rowColumns+" FROM cart WHERE token = $1 AND store_id = $2 LIMIT 1", token, tx.StoreID())
		if err != nil || row == nil || row.Status != string(Converted) || row.ConvertedOrderID == nil {
			return err
		}
		err = tx.QueryRow(ctx, `SELECT o.id::text, o.code, o.state::text, o.metadata, o.grand_total, o.currency,
			EXISTS (SELECT 1 FROM payment_attempt a WHERE a.order_id = o.id AND a.operation = 'intent'),
			EXISTS (SELECT 1 FROM payment_attempt a WHERE a.order_id = o.id AND a.status IN ('processing', 'unknown', 'pending'))
			  OR EXISTS (SELECT 1 FROM payment p WHERE p.order_id = o.id AND p.state IN ('Pending', 'Authorized'))
			FROM "order" o WHERE o.id = $1 AND o.store_id = $2 LIMIT 1`, *row.ConvertedOrderID, tx.StoreID()).
			Scan(&order.ID, &order.Code, &state, &order.Metadata, &order.GrandTotal, &order.Currency, &hasIntent, &inFlight)
		if tenancy.NoRows(err) {
			return nil
		}
		return err
	})
	switch {
	case err != nil:
		return 0, err
	case row == nil:
		return reopenNotFound, nil
	case live(row): // another tab was first
		return reopened, nil
	case state == "":
		return reopenNotFound, nil
	case state != "PendingPayment" && state != "Cancelled":
		return reopenPaid, nil
	}
	discoverable, err := s.Stripe.Discoverable(ctx, st)
	if err != nil {
		return 0, err
	}
	if state == "PendingPayment" {
		if inFlight {
			return reopenPaymentOpen, nil
		}
		if discoverable && !hasIntent {
			if held, err := s.Stripe.DiscoverUntracked(ctx, st.ID, order); err != nil || held {
				return reopenPaymentOpen, err
			}
		}
		if err := s.Stripe.CancelIntents(ctx, st.ID, order.ID, reopenActor); err != nil {
			return 0, err
		}
	}
	var outcome reopenOutcome
	var released int64
	err = s.Locker.WithLockedSet(ctx, st.ID, []locks.Subject{locks.OrderSubject{OrderID: order.ID}}, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) error {
		outcome, released = reopened, 0
		var current string
		err := tx.QueryRow(ctx, `SELECT state::text FROM "order" WHERE id = $1 LIMIT 1`, order.ID).Scan(&current)
		if tenancy.NoRows(err) {
			outcome = reopenNotFound
			return nil
		}
		if err != nil {
			return err
		}
		switch current {
		case "PendingPayment":
			// The shopper gives this order up now, so any age will do.
			ok, err := UnpaidCancellable(ctx, tx, order.ID, s.nowMS().Add(time.Minute), discoverable)
			if err != nil {
				return err
			}
			if !ok {
				outcome = reopenPaymentOpen
				return nil
			}
			if released, err = s.CancelUnpaid(ctx, tx, held, UnpaidCancel{OrderID: order.ID, Actor: reopenActor,
				Reason: json.RawMessage(`{"reason":"cart_reopened"}`), StripeDiscoverable: discoverable}); err != nil {
				return err
			}
		case "Cancelled":
		default:
			outcome = reopenPaid
			return nil
		}
		now := s.nowMS()
		expires, err := s.expiry(st, now)
		if err != nil {
			return err
		}
		n, err := tx.Exec(ctx, `UPDATE cart SET status = 'active', converted_order_id = NULL, revision = revision + 1, updated_at = $3, expires_at = $4
			WHERE id = $1 AND status = 'converted' AND converted_order_id = $2`, row.ID, order.ID, now, expires)
		if err == nil && n == 0 {
			return errReopenRaced // another tab reopened it; the cancellation above is rolled back
		}
		return err
	})
	switch {
	case errors.Is(err, errReopenRaced):
		return reopened, nil
	case errors.Is(err, locks.ErrUnstable):
		return reopenPaymentOpen, nil
	case err != nil:
		return 0, err
	}
	if released > 0 && s.StockChanged != nil {
		s.StockChanged(st.Slug)
	}
	return outcome, nil
}
