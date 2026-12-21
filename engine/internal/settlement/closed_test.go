package settlement

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Values another version wrote must stop the engine, never be guessed at.
func TestUnknownStoredValuesFailClosed(t *testing.T) {
	for _, k := range EffectKinds() {
		if got, err := parseEffectKind(string(k)); err != nil || got != k {
			t.Errorf("%s: %v", k, err)
		}
	}
	for _, s := range []Status{Pending, Processing, Done, Terminal} {
		if got, err := parseStatus(string(s)); err != nil || got != s {
			t.Errorf("%s: %v", s, err)
		}
	}
	mystery := "mystery"
	_, kindErr := parseEffectKind(mystery)
	_, statusErr := parseStatus(mystery)
	_, classErr := parseClassification(&mystery)
	if kindErr == nil || statusErr == nil || classErr == nil {
		t.Errorf("accepted: kind %v, status %v, classification %v", kindErr, statusErr, classErr)
	}
}

// Every effect kind has a handler or a decision not to have one: handlerFor panics on a kind it does not know.
func TestEveryEffectKindIsHandled(t *testing.T) {
	s := &Service{Deps: Deps{Effects: &effects.Service{}}}
	s.handlers = s.builtin()
	if got := s.Unported(); len(got) != 1 || got[0] != LoyaltyEarn {
		t.Errorf("without a loyalty port, unported is %v", got)
	}
	defer func() {
		if recover() == nil {
			t.Error("an unknown kind was given a handler decision")
		}
	}()
	s.handlerFor("mystery")
}

// A settlement's failing effect is undone alone (#493). Only an error that asks for the transaction to run again, or
// leaves it unusable, may take the payment with it.
func TestRestartErrors(t *testing.T) {
	for _, err := range []error{&locks.GrewError{}, &locks.NotHeldError{}, locks.ErrUnstable, errFenced, errLockOrder, tenancy.ErrPoolBusy, context.Canceled, context.DeadlineExceeded} {
		if !restartsTransaction(fmt.Errorf("wrapped: %w", err)) {
			t.Errorf("%v does not restart the transaction", err)
		}
	}
	if restartsTransaction(errors.New("issuance exploded")) {
		t.Error("an ordinary failure restarts the transaction")
	}
}
