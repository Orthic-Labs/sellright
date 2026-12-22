package orderedit

import (
	"context"
	"net/http"
	"slices"
	"strconv"

	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Retry deals with an edit's refund that the provider declined. The order's ordinary refund form cannot: such a refund
// would not count as the edit's, and the order would read as owing the money again.
type Retry struct {
	StoreID, Code, EditID, Actor string
	Credit                       bool // give up the refund and leave the amount as a credit
	PaymentID                    *string
}

type Retried struct {
	EditID     string  `json:"editId"`
	State      string  `json:"state"`
	AmountDue  int64   `json:"amountDue"`
	Settlement outcome `json:"settlement"`
}

type retryPlan struct {
	order    *orderRow
	edit     *editRow
	st       outcome
	due      int64
	payments []refundable
	attempt  int
}

func (s *Service) RetryRefund(ctx context.Context, in Retry) (*Retried, error) {
	orderID, err := s.orderID(ctx, in.StoreID, in.Code)
	if err != nil {
		return nil, err
	}
	var out *Retried
	err = s.locked(ctx, in.StoreID, in.Code, orderID, func(ctx context.Context) error {
		var p *retryPlan
		if err := s.Locker.WithLockedSet(ctx, in.StoreID, []locks.Subject{locks.OrderSubject{OrderID: orderID}}, func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) (err error) {
			out, p, err = s.planRetry(ctx, tx, in)
			return err
		}); err != nil {
			return busy(err)
		}
		if p == nil {
			return nil
		}
		st, action := outcome{"type": leaveCredit, "status": "credit", "amount": -p.due, "message": "refund abandoned; left as credit on the order"}, "edit_refund_credit"
		if !in.Credit {
			action = "edit_refund_retry"
			pay := in.PaymentID
			if pay == nil {
				pay = p.st.ref("paymentId")
			}
			id, reason := feasible(p.order.State, p.payments, -p.due, pay)
			if reason != "" {
				return conflict("REFUND_NOT_POSSIBLE", reason, "reason", reason)
			}
			back, why := -p.due, orderstate.EditRefundReason(value(p.edit.reason))
			req := refunds.Request{OrderID: orderID, Actor: in.Actor, IdempotencyKey: "order-edit:" + or(p.edit.key, "null") + ":retry:" + strconv.Itoa(p.attempt), PaymentID: id, Amount: &back, Reason: &why, OrderEdit: true,
				EditLines: editLines(removedOf(p.edit.after), back)}
			if p.st.text("phase") != "" {
				req.EditID = p.edit.id
			}
			var err error
			if st, err = s.request(ctx, in.StoreID, req, p.st.with(outcome{"type": refundNow, "paymentId": id, "amount": back}), declinedAgain); err != nil {
				return err
			}
		}
		st, o, due, err := s.settle(ctx, in.StoreID, orderID, p.edit.id, in.Actor, action, st)
		if err == nil {
			out = &Retried{p.edit.id, o.State, due, st}
		}
		return err
	})
	return out, err
}

func (s *Service) completed(ctx context.Context, tx *tenancy.Tx, orderID, editID string) (*Retried, *retryPlan, error) {
	var r Result
	err := s.answer(ctx, tx, orderID, editID, &r)
	return &Retried{editID, r.State, r.AmountDue, r.Settlement}, nil, err
}

// planRetry either finishes the edit within the transaction or says which refund to ask for.
func (s *Service) planRetry(ctx context.Context, tx *tenancy.Tx, in Retry) (*Retried, *retryPlan, error) {
	o, err := loadOrder(ctx, tx, "t.code", in.Code, true)
	if err != nil {
		return nil, nil, err
	}
	if o == nil || o.DeletedAt != nil {
		return nil, nil, refuse(http.StatusNotFound, "ORDER_NOT_FOUND", "order not found")
	}
	if orderstate.ReconciliationRequired(o.Metadata) {
		return nil, nil, unreconciled()
	}
	edit, err := loadEdit(ctx, tx, "order_id = $2 AND id = $3", o.ID, in.EditID)
	if err != nil {
		return nil, nil, err
	}
	if edit == nil {
		return nil, nil, refuse(http.StatusNotFound, "EDIT_NOT_FOUND", "order edit not found")
	}
	st, err := liveOutcome(ctx, tx, readOutcome(edit.settlement))
	if err != nil {
		return nil, nil, err
	}
	stage, err := staged(ctx, tx, o.ID, edit.id)
	if err != nil {
		return nil, nil, err
	}
	if stage != nil {
		if stage.state.text("phase") == money.EditActivated {
			return s.completed(ctx, tx, o.ID, edit.id)
		}
		if id := stage.state.text("refundId"); id != "" {
			if settled, err := exists(ctx, tx, "SELECT 1 FROM refund WHERE id = $1 AND state = 'Settled'", id); err != nil {
				return nil, nil, err
			} else if settled {
				if _, err := s.activate(ctx, tx, match{orderID: o.ID, refundID: id}); err != nil {
					return nil, nil, err
				}
				return s.completed(ctx, tx, o.ID, edit.id)
			}
		}
		if stage.state.text("status") == "reconciliation_required" && !in.Credit {
			// Its money has settled, but it could not take effect then. Nothing is asked of the provider again.
			if err := s.restore(ctx, tx, stage); err != nil {
				return nil, nil, err
			}
			if _, err := s.activate(ctx, tx, match{orderID: o.ID, refundID: stage.state.text("refundId"), attemptID: stage.state.text("paymentAttemptId")}); err != nil {
				return nil, nil, err
			}
			return s.completed(ctx, tx, o.ID, edit.id)
		}
		if in.Credit {
			if stage.proposal.Requirement.Type != refundNow {
				return nil, nil, conflict("ORDER_EDIT_HAS_NO_REFUND", "This edit did not ask for a refund, so there is none to leave as credit.")
			}
			if err := s.leaveCredit(ctx, tx, o, stage); err != nil {
				return nil, nil, err
			}
			return s.completed(ctx, tx, o.ID, edit.id)
		}
		if in.PaymentID != nil && *in.PaymentID != st.text("paymentId") {
			return nil, nil, conflict("ORDER_EDIT_REFUND_INVALID", "Retry must use accepted original payment.")
		}
	}
	if st.text("type") != refundNow || st.text("status") != "failed" {
		return nil, nil, conflict("REFUND_NOT_RETRYABLE", "this edit has no failed refund to recover")
	}
	p := &retryPlan{order: o, edit: edit, st: st}
	if stage != nil {
		p.due = -stage.proposal.Requirement.RequiredRefund
	} else if p.due, err = orderstate.AmountDue(ctx, tx, o.ID, o.GrandTotal); err != nil {
		return nil, nil, err
	}
	if p.due >= 0 {
		return nil, nil, conflict("NOTHING_OWED", "nothing is currently owed back on this order")
	}
	if p.payments, _, err = settledPayments(ctx, tx, o.ID); err != nil {
		return nil, nil, err
	}
	err = tx.QueryRow(ctx, "SELECT count(*)::int + 1 FROM payment_attempt WHERE store_id = $1 AND starts_with(idempotency_key, $2)", tx.StoreID(), edit.refundKey()+":retry:").Scan(&p.attempt)
	return nil, p, err
}

// restore takes back an amendment that an older release wrote on an edit without a refund. Nothing can fulfil it, so the
// edit goes back to what was accepted.
func (s *Service) restore(ctx context.Context, tx *tenancy.Tx, e *stagedEdit) error {
	req := e.proposal.Requirement
	if isNull(e.amendment) || req.Type == refundNow {
		return nil
	}
	if _, err := tx.Exec(ctx, "UPDATE order_edit SET after = after - 'settlementAmendment' WHERE store_id = $1 AND id = $2", tx.StoreID(), e.id); err != nil {
		return err
	}
	st := outcome{"type": req.Type, "phase": money.EditReady, "status": "none"}
	if status := map[string]string{leaveDue: "due", sendPayLink: "sent", leaveCredit: "credit"}[req.Type]; status != "" {
		st["status"] = status
	}
	if req.RequiredTender > 0 {
		st["phase"] = money.EditAwaitingTender
	}
	if id := e.state.ref("paymentAttemptId"); id != nil {
		st["paymentAttemptId"] = *id
	}
	return storeOutcome(ctx, tx, e.id, st)
}

// leaveCredit turns a prepared edit's failed refund into a credit. The accepted proposal stays; an amendment is stored
// beside it. Every attempt at the refund must be known to have failed.
func (s *Service) leaveCredit(ctx context.Context, tx *tenancy.Tx, o *orderRow, e *stagedEdit) error {
	rows, err := tx.Query(ctx, `SELECT a.id::text, a.status, r.id::text, r.state::text FROM payment_attempt a LEFT JOIN refund r ON r.attempt_id = a.id
		WHERE a.store_id = $1 AND a.order_id = $2 AND `+attemptsOf("$3"), tx.StoreID(), o.ID, e.refundKey())
	if err != nil {
		return err
	}
	defer rows.Close()
	want := e.state.ref("refundId")
	var refundID, attemptID *string
	open := false
	for rows.Next() {
		var attempt, status string
		var refund, state *string
		if err := rows.Scan(&attempt, &status, &refund, &state); err != nil {
			return err
		}
		open = open || status != "failed" || refund != nil && *state != "Failed"
		if want != nil && sameText(refund, want) {
			refundID, attemptID = refund, &attempt
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if open || want != nil && refundID == nil {
		return conflict("REFUND_UNRESOLVED", "Reconcile every refund attempt before leaving credit.")
	}
	amendment := money.BuildEditAmendment(e.proposal, refundID, attemptID)
	b, err := jsonx.Marshal(amendment)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "UPDATE order_edit SET after = after || jsonb_build_object('settlementAmendment', $3::text::jsonb) WHERE store_id = $1 AND id = $2", tx.StoreID(), e.id, string(b)); err != nil {
		return err
	}
	if err := storeOutcome(ctx, tx, e.id, e.state.with(outcome{"amendmentDigest": amendment.Digest, "type": leaveCredit, "phase": money.EditReady, "status": "credit"})); err != nil {
		return err
	}
	_, err = s.activate(ctx, tx, match{orderID: o.ID})
	return err
}

// settledPayments lists what can still be refunded, and the settled total. A duplicate payment is refunded on its own.
func settledPayments(ctx context.Context, tx *tenancy.Tx, orderID string) (out []refundable, settled int64, err error) {
	rows, err := tx.Query(ctx, `SELECT p.id::text, p.method, p.amount, coalesce(p.metadata->'duplicate' = 'true'::jsonb, false),
		(SELECT coalesce(sum(r.amount), 0)::bigint FROM refund r WHERE r.payment_id = p.id AND r.order_id = p.order_id AND r.state <> 'Failed')
		FROM payment p WHERE p.order_id = $1 AND p.state = 'Settled'`, orderID)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out = []refundable{}
	for rows.Next() {
		var r refundable
		var duplicate bool
		var refunded int64
		if err := rows.Scan(&r.ID, &r.Method, &r.Amount, &duplicate, &refunded); err != nil {
			return nil, 0, err
		}
		settled += r.Amount
		if r.Available = r.Amount - refunded; !duplicate && r.Available > 0 {
			out = append(out, r)
		}
	}
	return slices.Clip(out), settled, rows.Err()
}
