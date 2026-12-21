package settlement

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The two reasons an edit's licences are held for a person. Only these can be approved.
const (
	EditPrincipalUnresolved = "EDIT_PRINCIPAL_UNRESOLVED"
	AgentIssuanceRefused    = "AGENT_ISSUANCE_REFUSED"
)

const approvedAction = "edit_issuance_approved"

// ApprovalError is a refused approval with its HTTP status and wire code.
type ApprovalError struct {
	Status        int
	Code, Message string
}

func (e *ApprovalError) Error() string { return e.Message }

type Approver struct{ AdminUserID, Email string }

type Approved struct {
	EffectID, OrderID string
	ApprovedNow       bool // false when it was approved before; this call then issued nothing
	Status            Status
}

// validApproval returns the approval a run may rely on. It must name this effect and this order and have its audit row:
// a payload alone is never enough.
func validApproval(ctx context.Context, tx *tenancy.Tx, e Effect, p EditReconcilePayload) (*Approval, error) {
	a := p.Approval
	if a == nil || a.AdminUserID == "" || a.Email == "" || a.At == "" || a.EffectID != e.ID || a.OrderID != p.OrderID {
		return nil, nil
	}
	found, err := column(ctx, tx, `SELECT id::text FROM audit_log WHERE store_id = $1 AND entity = 'order_pending_effect' AND entity_id = $2 AND action = $3
		AND data->>'adminUserId' = $4 AND data->>'orderId' = $5 LIMIT 1`, tx.StoreID(), e.ID, approvedAction, a.AdminUserID, p.OrderID)
	if err != nil || len(found) == 0 {
		return nil, err
	}
	return a, nil
}

func editOrder(e Effect) (orderID string, ok bool) {
	var p struct {
		OrderID string `json:"orderId"`
	}
	return p.OrderID, e.Kind == EditReconcile && json.Unmarshal(e.Payload, &p) == nil && p.OrderID != ""
}

// ApproveIssuance lets a person release licences an edit was refused. The approval, the licences, the effect's done and
// the closed review task commit together. The policies and the balance are still checked.
//
// The worker locks the effect row first and the order set second; this takes them the other way round, so it must never
// wait for the effect row while it holds the set. It asks for the row NOWAIT and starts over when a worker has it.
func (s *Service) ApproveIssuance(ctx context.Context, storeID, effectID string, by Approver) (out Approved, err error) {
	notHeld := func(message string) error { return &ApprovalError{409, "EFFECT_NOT_HELD", message} }
	const byID = "SELECT " + effectColumns + " FROM order_pending_effect WHERE id = $1 AND store_id = $2 LIMIT 1"
	var seen []Effect
	if err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		seen, err = queryEffects(ctx, tx, byID, effectID, storeID)
		return err
	}); err != nil {
		return out, err
	}
	if len(seen) == 0 {
		return out, &ApprovalError{404, "EFFECT_NOT_FOUND", "Effect not found"}
	}
	orderID, ok := editOrder(seen[0])
	if !ok {
		return out, notHeld("Effect is not a held order-edit issuance")
	}
	err = s.Locker.WithLockedSet(ctx, storeID, []locks.Subject{orderSubject(orderID)}, func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) error {
		current, err := queryEffects(ctx, tx, byID+" FOR UPDATE NOWAIT", effectID, storeID)
		if err != nil {
			return err
		}
		if len(current) == 0 {
			return notHeld("Effect is not a held order-edit issuance")
		}
		e := current[0]
		if id, ok := editOrder(e); !ok || id != orderID {
			return notHeld("Effect is not a held order-edit issuance")
		}
		var p EditReconcilePayload
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			return errors.New("unreadable edit_reconcile payload")
		}
		if p.Approval != nil && e.Status != Terminal {
			out = Approved{effectID, orderID, false, e.Status}
			return nil
		}
		if e.Status != Terminal || e.LastError == nil || *e.LastError != EditPrincipalUnresolved && *e.LastError != AgentIssuanceRefused {
			return notHeld("Effect is not held for issuance approval")
		}
		if err := recordApproval(ctx, tx, effectID, Approval{by.AdminUserID, by.Email, ISO(effects.Now()), effectID, orderID}); err != nil {
			return err
		}
		if err := effects.Audit(ctx, tx, by.Email, "order_pending_effect", effectID, approvedAction, map[string]any{"adminUserId": by.AdminUserID, "email": by.Email,
			"effectId": effectID, "orderId": orderID, "operationId": e.OperationID, "heldReason": *e.LastError}); err != nil {
			return err
		}
		if ok, err := Requeue(ctx, tx, effectID); err != nil {
			return err
		} else if !ok {
			return notHeld("Effect is not held for issuance approval")
		}
		if err := s.RunNow(ctx, tx, []string{effectID}); err != nil {
			return err
		}
		after, err := queryEffects(ctx, tx, byID, effectID, storeID)
		if err != nil || len(after) == 0 {
			return errors.Join(err, errMissingEffect(len(after)))
		}
		out = Approved{effectID, orderID, true, after[0].Status}
		return nil
	}, locks.MaxRestarts(8))
	if errors.Is(err, locks.ErrUnstable) {
		err = &ApprovalError{409, "EFFECT_BUSY", "Effect is being processed; retry the approval"}
	}
	return out, err
}

func errMissingEffect(found int) error {
	if found == 0 {
		return errors.New("the approved effect vanished")
	}
	return nil
}
