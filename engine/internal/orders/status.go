// Package orders reads an order for the people who may see it: the shopper with the receipt link and the signed-in
// customer. It also holds the one definition of the three statuses every surface shows. It writes nothing.
package orders

import (
	"fmt"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
)

// The statuses on the wire. They are derived when an order is read; only Status is also a (generated) column.

type Status string

const (
	Open      Status = "open"
	Completed Status = "completed"
	Cancelled Status = "cancelled"
	Archived  Status = "archived"
)

func Statuses() []Status { return []Status{Open, Completed, Cancelled, Archived} }

type PaymentStatus string

const (
	PaymentPending    PaymentStatus = "pending"
	PaymentAuthorized PaymentStatus = "authorized"
	PaymentPaid       PaymentStatus = "paid"
	PartiallyRefunded PaymentStatus = "partially_refunded"
	Refunded          PaymentStatus = "refunded"
	PaymentVoided     PaymentStatus = "voided"
	PaymentFailed     PaymentStatus = "failed"
	BalanceDue        PaymentStatus = "balance_due" // an edit raised the total of an order that was paid
)

func PaymentStatuses() []PaymentStatus {
	return []PaymentStatus{PaymentPending, PaymentAuthorized, PaymentPaid, PartiallyRefunded, Refunded, PaymentVoided, PaymentFailed, BalanceDue}
}

type FulfillmentStatus string

const (
	Unfulfilled        FulfillmentStatus = "unfulfilled"
	PartiallyFulfilled FulfillmentStatus = "partially_fulfilled"
	Fulfilled          FulfillmentStatus = "fulfilled"
	PartiallyDelivered FulfillmentStatus = "partially_delivered"
	Delivered          FulfillmentStatus = "delivered"
)

func FulfillmentStatuses() []FulfillmentStatus {
	return []FulfillmentStatus{Unfulfilled, PartiallyFulfilled, Fulfilled, PartiallyDelivered, Delivered}
}

// DeriveStatus is the rule of the generated order.status column.
func DeriveStatus(state orderstate.State, deleted bool) (Status, error) {
	switch {
	case deleted:
		return Archived, nil
	case state == orderstate.Cancelled:
		return Cancelled, nil
	case state == orderstate.PendingPayment:
		return Open, nil
	case state == orderstate.Paid || state == orderstate.PartiallyRefunded || state == orderstate.Refunded:
		return Completed, nil
	}
	return "", fmt.Errorf("unknown order state %q", string(state))
}

// DerivePaymentStatus reads payment states, newest first. due is what the order still owes; nil when an import left that
// unknown. A settled payment on a cancelled order reads as paid, because the money did move.
func DerivePaymentStatus(state orderstate.State, newestFirst []string, due *int64) (PaymentStatus, error) {
	has := func(states ...string) bool {
		for _, p := range newestFirst {
			for _, s := range states {
				if p == s {
					return true
				}
			}
		}
		return false
	}
	switch state {
	case orderstate.Paid, orderstate.PartiallyRefunded:
		if due != nil && *due > 0 {
			return BalanceDue, nil
		}
		if state == orderstate.Paid {
			return PaymentPaid, nil
		}
		return PartiallyRefunded, nil
	case orderstate.Refunded:
		return Refunded, nil
	case orderstate.Cancelled:
		switch {
		case has("Settled"):
			return PaymentPaid, nil
		case has("Authorized"):
			return PaymentVoided, nil
		case has("Declined", "Failed"):
			return PaymentFailed, nil
		}
		return PaymentPending, nil
	case orderstate.PendingPayment:
		if len(newestFirst) > 0 {
			switch newestFirst[0] {
			case "Authorized":
				return PaymentAuthorized, nil
			case "Declined", "Failed":
				return PaymentFailed, nil
			}
		}
		return PaymentPending, nil
	}
	return "", fmt.Errorf("unknown order state %q", string(state))
}

// LineCount is what one order line has to ship and has shipped.
type LineCount struct{ Quantity, Fulfilled, Cancelled int64 }

// DeriveFulfillmentStatus reads the lines first; shipments only tell fulfilled from delivered. An order with nothing
// left to ship is fulfilled.
func DeriveFulfillmentStatus(lines []LineCount, shipments []string) FulfillmentStatus {
	var total, shipped int64
	for _, l := range lines {
		total += max(l.Quantity-l.Cancelled, 0)
		shipped += l.Fulfilled
	}
	switch {
	case total <= 0:
		return Fulfilled
	case shipped <= 0:
		return Unfulfilled
	case shipped < total:
		return PartiallyFulfilled
	}
	active, delivered := 0, 0
	for _, s := range shipments {
		if s != "Cancelled" {
			active++
		}
		if s == "Delivered" {
			delivered++
		}
	}
	switch {
	case delivered == 0:
		return Fulfilled
	case delivered == active:
		return Delivered
	}
	return PartiallyDelivered
}

// wirePaymentState is one payment's state as a client sees it.
func wirePaymentState(state string) string {
	if state == "Settled" {
		return "captured"
	}
	return strings.ToLower(state)
}
