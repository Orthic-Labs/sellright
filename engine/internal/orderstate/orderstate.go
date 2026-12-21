// Package orderstate holds an order's payment lifecycle and the money facts every payment path reads the same way: what
// counts as paid, what is still owed, and what blocks a change of money.
package orderstate

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"unicode/utf16"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// State is the closed set of order states. Shipping progress lives on fulfillment rows, not here.
type State string

const (
	PendingPayment    State = "PendingPayment"
	Paid              State = "Paid"
	PartiallyRefunded State = "PartiallyRefunded"
	Refunded          State = "Refunded"
	Cancelled         State = "Cancelled"
)

// States lists every member.
func States() []State { return []State{PendingPayment, Paid, PartiallyRefunded, Refunded, Cancelled} }

// Parse refuses a stored value outside the set.
func Parse(s string) (State, error) {
	if !slices.Contains(States(), State(s)) {
		return "", fmt.Errorf("unknown order state %q", s)
	}
	return State(s), nil
}

func next(from State) ([]State, error) {
	switch from {
	case PendingPayment:
		return []State{Paid, Cancelled}, nil
	case Paid:
		return []State{PartiallyRefunded, Refunded, Cancelled}, nil
	case PartiallyRefunded:
		return []State{Refunded}, nil
	case Refunded, Cancelled:
		return nil, nil
	default:
		return nil, fmt.Errorf("unknown order state %q", string(from))
	}
}

// CanTransition reports whether the lifecycle allows from -> to. An unknown state is an error, never "no": a caller
// reads "no" as "already past this state".
func CanTransition(from, to State) (bool, error) {
	if _, err := next(to); err != nil {
		return false, err
	}
	allowed, err := next(from)
	return slices.Contains(allowed, to), err
}

// InPaidLifecycle is true while the order's money is held and its goods are owed.
func (s State) InPaidLifecycle() bool { return s == Paid || s == PartiallyRefunded }

// UsableTenderSQL is the one definition of money that counts toward an order: a settled payment that is not a flagged
// duplicate capture. A duplicate is refundable, but the order never needed it. alias must be a trusted literal.
func UsableTenderSQL(alias string) string {
	return alias + ".state = 'Settled' AND coalesce((" + alias + ".metadata->>'duplicate')::boolean, false) = false"
}

const (
	// EditRefundPrefix starts the reason shown for a refund an order edit issued. The tag is refund.metadata.source.
	EditRefundPrefix = "[order-edit]"
	EditRefundSource = "order_edit"
)

// EditRefundReason is the display reason, capped at 500 UTF-16 units like the source.
func EditRefundReason(reason string) string {
	if reason = jsnum.Trim(reason); reason == "" {
		reason = "order edit"
	}
	u := utf16.Encode([]rune(EditRefundPrefix + " " + reason))
	return string(utf16.Decode(u[:min(len(u), 500)]))
}

func IsEditRefund(metadata json.RawMessage) bool {
	var m struct {
		Source any `json:"source"`
	}
	return json.Unmarshal(metadata, &m) == nil && m.Source == EditRefundSource
}

// CountedEditRefundSQL selects the refunds that raise the amount due: not failed, issued by an order edit, and not
// linked to a staged edit that has yet to activate (#485). Until activation the order keeps its old total, so adding
// such a refund back would read as money owed. alias must be a trusted literal naming a refund row.
func CountedEditRefundSQL(alias string) string {
	return alias + `.state <> 'Failed' AND ` + alias + `.metadata->>'source' = '` + EditRefundSource + `'
		AND NOT EXISTS (
			SELECT 1 FROM order_edit e
			WHERE e.store_id = ` + alias + `.store_id AND e.order_id = ` + alias + `.order_id
			  AND e.settlement->>'refundId' = ` + alias + `.id::text AND e.settlement ? 'phase'
			  AND e.settlement->>'phase' <> 'activated')`
}

// AmountDue is what the order still owes: its total, less the usable tenders, plus the money edits gave back. Charge
// this, never grandTotal: an earlier gift card or partial capture has already paid part of the order.
func AmountDue(ctx context.Context, tx *tenancy.Tx, orderID string, grandTotal int64) (int64, error) {
	var settled int64
	err := tx.QueryRow(ctx, "SELECT coalesce(sum(p.amount), 0)::bigint FROM payment p WHERE p.store_id = $1 AND p.order_id = $2 AND "+UsableTenderSQL("p"),
		tx.StoreID(), orderID).Scan(&settled)
	if err != nil {
		return 0, err
	}
	refunded, err := EditRefundedTotal(ctx, tx, orderID)
	return grandTotal - settled + refunded, err
}

// EditRefundedTotal is the money edits gave back. The edit lowered grandTotal by the same amount, so it must not read as
// owed again. Item and return refunds never change grandTotal and are left out on purpose.
func EditRefundedTotal(ctx context.Context, tx *tenancy.Tx, orderID string) (total int64, err error) {
	err = tx.QueryRow(ctx, "SELECT coalesce(sum(r.amount), 0)::bigint FROM refund r WHERE r.store_id = $1 AND r.order_id = $2 AND "+CountedEditRefundSQL("r"),
		tx.StoreID(), orderID).Scan(&total)
	return total, err
}

// PendingEditStage is true for the settlement of an order edit that was accepted but is not live yet: the order still
// shows its old economics.
func PendingEditStage(settlement json.RawMessage) bool {
	var s map[string]any
	if json.Unmarshal(settlement, &s) != nil {
		return false
	}
	phase, _ := s["phase"].(string)
	switch phase {
	case "prepared", "awaiting_refund", "awaiting_tender", "ready", "failed":
		return true
	}
	return false
}

// HasPendingEdit reports a staged edit on the order.
func HasPendingEdit(ctx context.Context, tx *tenancy.Tx, orderID string) (bool, error) {
	rows, err := tx.Query(ctx, "SELECT settlement FROM order_edit WHERE store_id = $1 AND order_id = $2", tx.StoreID(), orderID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	pending := false
	for rows.Next() {
		var settlement json.RawMessage
		if err := rows.Scan(&settlement); err != nil {
			return false, err
		}
		pending = pending || PendingEditStage(settlement)
	}
	return pending, rows.Err()
}

// ReconciliationRequired is true for an imported order whose financial history was never reconciled. The marker's
// presence counts, whatever its value. No money on such an order may change, but money already moved is still recorded.
func ReconciliationRequired(metadata json.RawMessage) bool {
	var top, vendure map[string]json.RawMessage
	if json.Unmarshal(metadata, &top) != nil || json.Unmarshal(top["vendure"], &vendure) != nil {
		return false
	}
	_, marked := vendure["financialReconciliationV1"]
	return marked
}

// HasUnresolvedPayment reports provider work whose outcome is unknown. The caller holds the order row lock.
func HasUnresolvedPayment(ctx context.Context, tx *tenancy.Tx, orderID string) (found bool, err error) {
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM payment_attempt WHERE store_id = $1 AND order_id = $2 AND status IN ('processing', 'pending', 'unknown'))
		OR EXISTS (SELECT 1 FROM payment WHERE store_id = $1 AND order_id = $2 AND state IN ('Pending', 'Authorized'))`, tx.StoreID(), orderID).Scan(&found)
	return found, err
}

// HasConfirmableIntent reports a Stripe intent a shopper could still confirm. An order edit must retire it first.
func HasConfirmableIntent(ctx context.Context, tx *tenancy.Tx, orderID string) (found bool, err error) {
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM payment_attempt WHERE store_id = $1 AND order_id = $2 AND operation = 'intent'
		AND status IN ('open', 'failed', 'action_required'))`, tx.StoreID(), orderID).Scan(&found)
	return found, err
}
