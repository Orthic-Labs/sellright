package sezzle

import "time"

// Step is what to do about a session nobody finished.
type Step int

const (
	Wait     Step = iota + 1 // nothing, and Reason says why
	Capture                  // money is held for an order that is still owed exactly it
	Release                  // money is held for an order that must not get it
	Released                 // Sezzle shows the release that was decided before: only our side is still to be recorded
	Expire                   // the shopper never paid
)

type Decision struct {
	Step   Step
	Reason string
}

// Facts are the engine's side of a decision.
type Facts struct {
	Reference   string // what the session was opened with
	Amount      Money
	Payable     bool   // the attempt still pays what is due, exactly Amount
	Cancelled   string // the reason of a release that was decided before, or ""
	Age, Expiry time.Duration
	Now         time.Time
}

// Decide picks the step for an unresolved session. It never touches an order on which money already moved: a capture is
// for the ledger to record, and anything else is for a person.
func (o *Order) Decide(f Facts) Decision {
	switch {
	case !o.Matches(f.Reference, f.Amount):
		return Decision{Wait, "order_identity_or_amount_mismatch"}
	case f.Cancelled != "" && o.fullyReleased(f.Amount):
		return Decision{Released, f.Cancelled}
	case !o.Untouched():
		return Decision{Wait, "provider_ledger_requires_reconciliation"}
	case o.Approved() && o.Expired(f.Now):
		return Decision{Release, "authorization_expired"}
	case o.Approved() && !f.Payable:
		return Decision{Release, "order_not_payable"}
	case o.Approved():
		return Decision{Step: Capture}
	case f.Age >= f.Expiry:
		return Decision{Step: Expire}
	}
	return Decision{Wait, "session_open"}
}
