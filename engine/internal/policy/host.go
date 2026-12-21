package policy

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Registry is the fixed list of policies, in the order they are asked. Build it first: the locker needs LockPlans and
// the reservation service needs Projections.
type Registry struct{ policies []Policy }

func NewRegistry(policies ...Policy) (*Registry, error) {
	for i, p := range policies {
		if p.ID == "" || p.BeforePaymentAttempt == nil {
			return nil, fmt.Errorf("payment policy %q needs an id and BeforePaymentAttempt", p.ID)
		}
		if slices.ContainsFunc(policies[:i], func(q Policy) bool { return q.ID == p.ID }) {
			return nil, fmt.Errorf("payment policy %q is already registered", p.ID)
		}
	}
	return &Registry{slices.Clone(policies)}, nil
}

// LockPlans are the contributors to pass to locks.New.
func (r *Registry) LockPlans() []locks.Contributor {
	var out []locks.Contributor
	for _, p := range r.policies {
		if p.LockPlan == nil {
			continue
		}
		out = append(out, func(ctx context.Context, tx *tenancy.Tx, subject locks.Subject) (plan locks.Plan, err error) {
			err = isolate(p.ID, func(fn func(context.Context, *tenancy.Tx) error) error { return locks.Savepoint(ctx, tx, fn) },
				func(ctx context.Context, tx *tenancy.Tx) error {
					plan, err = p.LockPlan(ctx, tx, subject)
					return err
				})
			return plan, err
		})
	}
	return out
}

// Projections are the reservation observers to pass to reservation.New, which isolates each call itself.
func (r *Registry) Projections() []reservation.Projection {
	var out []reservation.Projection
	for _, p := range r.policies {
		if p.OnReservationTransition != nil {
			out = append(out, reservation.Projection{PolicyID: p.ID, OnTransition: p.OnReservationTransition})
		}
	}
	return out
}

// Host runs the hooks.
type Host struct {
	*Registry
	locker       *locks.Locker
	reservations *reservation.Service
}

func NewHost(r *Registry, locker *locks.Locker, reservations *reservation.Service) (*Host, error) {
	if r == nil || locker == nil || reservations == nil {
		return nil, errors.New("policy: registry, locker and reservations are required")
	}
	return &Host{r, locker, reservations}, nil
}

// isolate runs one hook in a savepoint and turns every failure, a panic included, into an UnavailableError.
func isolate(id string, savepoint func(func(context.Context, *tenancy.Tx) error) error, fn func(context.Context, *tenancy.Tx) error) error {
	err := savepoint(func(ctx context.Context, tx *tenancy.Tx) (err error) {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("panic: %v", r)
			}
		}()
		return fn(ctx, tx)
	})
	if err != nil {
		return &UnavailableError{PolicyID: id, Reason: err}
	}
	return nil
}

// call runs a hook with a Held valid inside its savepoint. check refuses a malformed answer, which counts as none.
func call[T any](ctx context.Context, tx *tenancy.Tx, held *locks.Held, id string, hook func(context.Context, *tenancy.Tx, *locks.Held) (T, error), check func(T) error) (out T, err error) {
	var inner *locks.Held
	err = isolate(id, func(fn func(context.Context, *tenancy.Tx) error) error {
		return held.Savepoint(ctx, tx, func(ctx context.Context, sp *tenancy.Tx, h *locks.Held) error {
			inner = h
			return fn(ctx, sp)
		})
	}, func(ctx context.Context, sp *tenancy.Tx) error {
		out, err = hook(ctx, sp, inner)
		if err == nil && check != nil {
			err = check(out)
		}
		return err
	})
	return out, err
}

type ownedRequest struct {
	policyID string
	request  ReservationRequest
}

// reserve creates the requested holds once every policy has allowed. Two policies may not hold the same thing.
func (h *Host) reserve(ctx context.Context, tx *tenancy.Tx, held *locks.Held, orderID string, requests []ownedRequest) error {
	first := map[[2]string]string{}
	for _, r := range requests {
		key := [2]string{r.request.Kind, r.request.OwnerKey}
		if id, taken := first[key]; taken {
			return &CompositionError{r.request.Kind, r.request.OwnerKey, []string{id, r.policyID}}
		}
		first[key] = r.policyID
	}
	for _, r := range requests {
		if _, err := h.reservations.Reserve(ctx, tx, held, reservation.Request{OrderID: orderID, Kind: r.request.Kind, OwnerKey: r.request.OwnerKey,
			Holder: r.request.Holder, ReleaseOnFullRefund: r.request.ReleaseOnFullRefund}); err != nil {
			return err
		}
	}
	return nil
}

var errNoDecision = errors.New("the policy returned no decision")

// BeforePaymentAttempt asks every policy, in order, then creates the holds they requested. Call it under the order's
// lock set, before any attempt row, replay lookup or provider call. The first veto is returned as a VetoError.
func (h *Host) BeforePaymentAttempt(ctx context.Context, tx *tenancy.Tx, in AttemptInput) error {
	if err := in.Held.Assert(ctx, tx); err != nil {
		return err
	}
	if orderstate.ReconciliationRequired(in.Order.Metadata) {
		return &reservation.ReconciliationRequiredError{}
	}
	var requests []ownedRequest
	for _, p := range h.policies {
		d, err := call(ctx, tx, in.Held, p.ID, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) (AttemptDecision, error) {
			in := in
			in.Held = held
			return p.BeforePaymentAttempt(ctx, tx, in)
		}, func(d AttemptDecision) error {
			if d.Allow == (d.Veto != nil) {
				return errNoDecision
			}
			return nil
		})
		if err != nil {
			return err
		}
		if d.Veto != nil {
			return &VetoError{*d.Veto}
		}
		for _, r := range d.Reserve {
			requests = append(requests, ownedRequest{p.ID, r})
		}
	}
	return h.reserve(ctx, tx, in.Held, in.Order.ID, requests)
}

// CheckAttempt loads the order's reservations and runs BeforePaymentAttempt.
func (h *Host) CheckAttempt(ctx context.Context, tx *tenancy.Tx, held *locks.Held, provider Provider, purpose Purpose, order Order) error {
	rows, err := ReservationsOf(ctx, tx, order.ID)
	if err != nil {
		return err
	}
	return h.BeforePaymentAttempt(ctx, tx, AttemptInput{Provider: provider, Purpose: purpose, Order: order, Reservations: rows, Held: held})
}

// CheckPlacement is CheckAttempt for a tender recorded without a provider: zero total, gift card or manual payment. A
// veto must roll the caller's whole transaction back.
func (h *Host) CheckPlacement(ctx context.Context, tx *tenancy.Tx, provider Provider, order Order) error {
	switch provider {
	case ZeroTotal, GiftCard, Manual:
	default:
		return fmt.Errorf("%q is not a placement tender", provider)
	}
	return h.locker.WithLockedSetInTx(ctx, tx, []locks.Subject{locks.OrderSubject{OrderID: order.ID}}, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) error {
		return h.CheckAttempt(ctx, tx, held, provider, Placement, order)
	})
}

// BeforeCapture runs just before the engine captures a Sezzle authorization. The first cancel wins. On an error the
// capture must not be sent.
func (h *Host) BeforeCapture(ctx context.Context, tx *tenancy.Tx, in CaptureInput) (CaptureDecision, error) {
	if err := in.Held.Assert(ctx, tx); err != nil {
		return CaptureDecision{}, err
	}
	if orderstate.ReconciliationRequired(in.Order.Metadata) {
		return CaptureDecision{}, &reservation.ReconciliationRequiredError{}
	}
	for _, p := range h.policies {
		if p.BeforeCapture == nil {
			continue
		}
		d, err := call(ctx, tx, in.Held, p.ID, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) (CaptureDecision, error) {
			in := in
			in.Held = held
			return p.BeforeCapture(ctx, tx, in)
		}, func(d CaptureDecision) error {
			if d.Action == Capture || d.Action == CancelCapture && d.Reason != "" {
				return nil
			}
			return errNoDecision
		})
		if err != nil || d.Action == CancelCapture {
			return d, err
		}
	}
	return CaptureDecision{Action: Capture}, nil
}

// AuthorizeInvoiceEffect decides whether a paid invoice may change an entitlement. The first terminal decision wins.
func (h *Host) AuthorizeInvoiceEffect(ctx context.Context, tx *tenancy.Tx, in InvoiceEffectInput) (InvoiceDecision, error) {
	if err := in.Held.Assert(ctx, tx); err != nil {
		return InvoiceDecision{}, err
	}
	for _, p := range h.policies {
		if p.AuthorizeInvoiceEffect == nil {
			continue
		}
		d, err := call(ctx, tx, in.Held, p.ID, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) (InvoiceDecision, error) {
			in := in
			in.Held = held
			return p.AuthorizeInvoiceEffect(ctx, tx, in)
		}, func(d InvoiceDecision) error {
			if d.Action == ApplyEffect || d.Action == TerminalEffect && d.Code != "" {
				return nil
			}
			return errNoDecision
		})
		if err != nil || d.Action == TerminalEffect {
			return d, err
		}
	}
	return InvoiceDecision{Action: ApplyEffect}, nil
}

// RevalidateForIssuance asks again when licences are about to be written. The first refusal blocks issuance and leaves
// money and order state alone. Metadata patches merge; one key from two policies is a CompositionError.
func (h *Host) RevalidateForIssuance(ctx context.Context, tx *tenancy.Tx, in IssuanceInput) (IssuanceVerdict, error) {
	if err := in.Held.Assert(ctx, tx); err != nil {
		return IssuanceVerdict{}, err
	}
	merged, owner := map[string]any{}, map[string]string{}
	var collision error
	for _, p := range h.policies {
		if p.RevalidateForIssuance == nil {
			continue
		}
		v, err := call(ctx, tx, in.Held, p.ID, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) (IssuanceVerdict, error) {
			in := in
			in.Held = held
			return p.RevalidateForIssuance(ctx, tx, in)
		}, func(v IssuanceVerdict) error {
			if !v.OK && v.Code == "" {
				return errNoDecision
			}
			return nil
		})
		if err != nil || !v.OK {
			return v, err
		}
		for _, k := range sortedKeys(v.MetadataPatch) {
			if first, taken := owner[k]; taken && collision == nil {
				collision = &CompositionError{"licence.metadata", k, []string{first, p.ID}}
			}
			owner[k], merged[k] = p.ID, v.MetadataPatch[k]
		}
	}
	if collision != nil { // reported after every policy was asked: a refusal by a later one wins
		return IssuanceVerdict{}, collision
	}
	if len(merged) == 0 {
		merged = nil
	}
	return IssuanceVerdict{OK: true, MetadataPatch: merged}, nil
}

// ShapeResponse lets a policy describe the outcome of a recorded payment. A failing hook means no override: the money is
// already in this transaction and must commit.
func (h *Host) ShapeResponse(ctx context.Context, tx *tenancy.Tx, in ResponseInput) (*ResponseOverride, error) {
	if err := in.Held.Assert(ctx, tx); err != nil {
		return nil, err
	}
	for _, p := range h.policies {
		if p.ShapeResponse == nil {
			continue
		}
		o, err := call(ctx, tx, in.Held, p.ID, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) (*ResponseOverride, error) {
			in := in
			in.Held = held
			return p.ShapeResponse(ctx, tx, in)
		}, nil)
		if err == nil && o != nil {
			if o.Message == "" {
				o.Message = o.Code
			}
			return o, nil
		}
	}
	return nil, nil
}

// ReverseEntitlement tells every policy the order's money went back.
func (h *Host) ReverseEntitlement(ctx context.Context, tx *tenancy.Tx, in ReversalInput) error {
	if err := in.Held.Assert(ctx, tx); err != nil {
		return err
	}
	for _, p := range h.policies {
		if p.OnEntitlementReversal == nil {
			continue
		}
		if _, err := call(ctx, tx, in.Held, p.ID, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) (struct{}, error) {
			in := in
			in.Held = held
			return struct{}{}, p.OnEntitlementReversal(ctx, tx, in)
		}, nil); err != nil {
			return err
		}
	}
	return nil
}

func sortedKeys(m map[string]any) []string { return slices.Sorted(maps.Keys(m)) }
