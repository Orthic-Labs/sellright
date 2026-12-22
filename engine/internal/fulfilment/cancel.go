package fulfilment

import (
	"context"
	"errors"
	"net/http"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// refused says why an order stays as it is, to one order of a bulk request. code "" derives from the message.
type refused struct{ code, message string }

func (e *refused) Error() string { return e.message }

// cancelUnpaid gives back what an unpaid order holds: stock, points and its payment reservation. It never touches money: a
// paid order goes through a refund, which handles the payment and its licences.
func (s *Service) cancelUnpaid(ctx context.Context, tx *tenancy.Tx, held *locks.Held, slug, actor string, o *order, discoverable bool) error {
	switch may, err := orderstate.CanTransition(o.state, orderstate.Cancelled); {
	case err != nil:
		return err
	case !may:
		return &refused{message: "cannot cancel from " + string(o.state)}
	}
	var pending *refunds.PendingEditError
	if err := refunds.AssertNoPendingEdit(ctx, tx, o.id, ""); errors.As(err, &pending) {
		return &refused{"ORDER_EDIT_PENDING", pending.Error()}
	} else if err != nil {
		return err
	}
	lines, err := orderLines(ctx, tx, o.id)
	if err != nil {
		return err
	}
	if err := lockStock(ctx, tx, lines); err != nil {
		return err
	}
	changed := false
	for _, l := range lines {
		n := l.open()
		if n <= 0 {
			continue
		}
		// The released units count as cancelled, so that a later refund cannot release them again.
		if _, err := tx.Exec(ctx, "UPDATE order_line SET cancelled_qty = cancelled_qty + $3 WHERE id = $1 AND store_id = $2", l.id, tx.StoreID(), n); err != nil {
			return err
		}
		if l.variantID != nil {
			if err := release(ctx, tx, *l.variantID, n); err != nil {
				return err
			}
			changed = true
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE "order" SET state = 'Cancelled', updated_at = $3 WHERE id = $1 AND store_id = $2`, o.id, tx.StoreID(), effects.Now()); err != nil {
		return err
	}
	if _, err := s.Loyalty.ReleaseOrder(ctx, tx, o.id, actor, nil); err != nil {
		return err
	}
	if err := record(ctx, tx, audit{actor: actor, entity: "order", id: o.id, action: "cancel", from: string(o.state), to: string(orderstate.Cancelled)}); err != nil {
		return err
	}
	// Settled now when no provider work is open, else left for the sweep.
	if _, _, err := s.Reservations.Release(ctx, tx, held, o.id, "order_cancelled", discoverable); err != nil {
		return err
	}
	if changed {
		tx.AfterCommit(func() { s.StockChanged(slug) })
	}
	return nil
}

// release gives allocated units back.
func release(ctx context.Context, tx *tenancy.Tx, variantID string, n int64) error {
	_, err := tx.Exec(ctx, "UPDATE stock SET allocated = greatest(allocated - $3, 0) WHERE variant_id = $1 AND store_id = $2", variantID, tx.StoreID(), n)
	return err
}

// Cancel is POST /v1/admin/orders/{code}/cancel.
func (s *Service) Cancel(w http.ResponseWriter, r *http.Request) error {
	if _, err := body(r, reqin.Shape(field("reason", reqin.Optional(reqin.String())))); err != nil {
		return err
	}
	admin, st, err := s.staff(r, write, "cancel_orders")
	if err != nil {
		return err
	}
	code := pathValue(r, "code")
	discoverable, err := s.discoverable(r.Context(), st.StoreID)
	if err != nil {
		return err
	}
	var id string
	found, err := s.inOrderSet(r.Context(), st.StoreID, code, true, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held, o *order) error {
		id = o.id
		if orderstate.ReconciliationRequired(o.metadata) {
			return httpx.NewError(http.StatusConflict, unreconciled("").ErrorCode, unreconciled("").Error)
		}
		if open, err := orderstate.HasUnresolvedPayment(ctx, tx, o.id); err != nil {
			return err
		} else if open {
			return fault(http.StatusConflict, "Resolve the pending payment before cancelling")
		}
		if o.state != orderstate.PendingPayment {
			return fault(http.StatusConflict, "paid order — use Refund (state "+string(o.state)+")")
		}
		err := s.cancelUnpaid(ctx, tx, held, st.Slug, admin.Email, o, discoverable)
		var no *refused
		if errors.As(err, &no) {
			return httpx.NewError(http.StatusConflict, no.code, no.message)
		}
		return err
	})
	if err != nil {
		return err
	}
	if !found {
		return fault(http.StatusNotFound, "order not found")
	}
	if err := s.Stripe.CancelIntents(r.Context(), st.StoreID, id, admin.Email); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		Code  string `json:"code"`
		State string `json:"state"`
	}{code, string(orderstate.Cancelled)})
}

// CancelMany is POST /v1/admin/orders/bulk-cancel. The orders are locked and committed one at a time, never together.
func (s *Service) CancelMany(w http.ResponseWriter, r *http.Request) error {
	b, err := body(r, reqin.Shape(field("codes", codes(100))))
	if err != nil {
		return err
	}
	admin, st, err := s.staff(r, write, "cancel_orders")
	if err != nil {
		return err
	}
	discoverable, err := s.discoverable(r.Context(), st.StoreID)
	if err != nil {
		return err
	}
	results := []result{}
	for _, code := range distinct(b.List("codes")) {
		var id string
		found, err := s.inOrderSet(r.Context(), st.StoreID, code, true, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held, o *order) error {
			id = o.id
			if orderstate.ReconciliationRequired(o.metadata) {
				no := unreconciled(code)
				return &refused{no.ErrorCode, no.Error}
			}
			if open, err := orderstate.HasUnresolvedPayment(ctx, tx, o.id); err != nil {
				return err
			} else if open {
				return &refused{message: "Resolve the pending payment before cancelling"}
			}
			switch o.state {
			case orderstate.PendingPayment:
				return s.cancelUnpaid(ctx, tx, held, st.Slug, admin.Email, o, discoverable)
			case orderstate.Cancelled:
				return &refused{message: "already cancelled"}
			}
			return &refused{message: "paid order — use Refund (state " + string(o.state) + ")"}
		})
		var no *refused
		switch {
		case errors.As(err, &no):
			out := result{Code: code, Error: no.message}
			if no.code == unreconciled("").ErrorCode {
				out.ErrorCode = no.code
			}
			results = append(results, out)
			continue
		case err != nil:
			return err
		case !found:
			results = append(results, result{Code: code, Error: "order not found"})
			continue
		}
		if err := s.Stripe.CancelIntents(r.Context(), st.StoreID, id, admin.Email); err != nil {
			return err
		}
		results = append(results, result{Code: code, OK: true})
	}
	return writeResults(w, results)
}
