package policy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Customer is the signed-in shopper. A guest whose address matches an account is not one.
type Customer struct {
	ID, Email     string
	EmailVerified bool
}

type CheckoutLine struct {
	VariantID, SKU, ProductID string
	Quantity, UnitPrice       int64
}

// RequestIntent is what the shopper asked for, whether or not it ended up applying.
type RequestIntent struct {
	CouponCode, GiftCardCode string
	RedeemPoints             int64
}

// Refusal answers a checkout with exactly this status, code and message; Extra are siblings of the error object.
type Refusal struct {
	Status        int // 409 or 422
	Code, Message string
	Extra         Fields
}

// Fields is a JSON object that keeps the order its fields were given in, because clients see the bytes. It encodes as
// null when nil.
type Fields []Field

type Field struct {
	Key   string
	Value any
}

func (f Fields) MarshalJSON() ([]byte, error) {
	if f == nil {
		return []byte("null"), nil
	}
	b := []byte{'{'}
	for i, x := range f {
		k, err := jsonx.Marshal(x.Key)
		if err != nil {
			return nil, err
		}
		v, err := jsonx.Marshal(x.Value)
		if err != nil {
			return nil, err
		}
		if i > 0 {
			b = append(b, ',')
		}
		b = append(append(append(b, k...), ':'), v...)
	}
	return append(b, '}'), nil
}

// UnmarshalJSON reads an object. Values become what encoding/json decodes into any.
func (f *Fields) UnmarshalJSON(raw []byte) error {
	if *f = nil; string(raw) == "null" {
		return nil
	}
	keys, err := objectKeys(raw)
	if err != nil {
		return err
	}
	var values map[string]any
	if err := json.Unmarshal(raw, &values); err != nil {
		return err
	}
	*f = Fields{}
	for _, k := range keys {
		if v, left := values[k]; left { // a repeated key keeps its first place and its last value
			*f = append(*f, Field{k, v})
			delete(values, k)
		}
	}
	return nil
}

type EligibilityInput struct {
	Currency  string
	Lines     []CheckoutLine
	Extension json.RawMessage
	Customer  *Customer
	Intent    RequestIntent
	Held      *locks.Held
}

type CheckoutOrderInput struct {
	Order     Order // before any policy adjustment
	Lines     []CheckoutLine
	Extension json.RawMessage
	Customer  *Customer
	Intent    RequestIntent
	Held      *locks.Held
}

type PriceAdjustment struct {
	Code, Label string
	Amount      int64 // minor units, untaxed, may be negative, never zero
}

// CheckoutOrderResult changes the order just inserted. The zero value changes nothing.
type CheckoutOrderResult struct {
	Veto     *Veto
	Refusal  *Refusal // exclusive with Veto
	Metadata map[string]any
	Reserve  []ReservationRequest
	// ReplacePromotion swaps whatever promotion applied for a fixed merchandise discount, even of 0. One policy at most.
	ReplacePromotion *int64
	PriceAdjustment  *PriceAdjustment
}

type ReplayOrigin string

const (
	IdempotencyKey  ReplayOrigin = "idempotency_key"
	ConvertedCart   ReplayOrigin = "converted_cart"
	UniqueViolation ReplayOrigin = "unique_violation"
)

type ReplayInput struct {
	Existing  Order
	Extension json.RawMessage
	Customer  *Customer
	Origin    ReplayOrigin
	Held      *locks.Held
}

// ReplayDecision allows the stored order to be returned. When it does not, an empty Refusal field takes the default.
type ReplayDecision struct {
	Allow   bool
	Refusal Refusal
}

type FingerprintInput struct {
	Existing  Order
	Extension json.RawMessage
	Customer  *Customer
	Origin    ReplayOrigin
	Request   json.RawMessage // the normalized request, in the key order the engine hashes
	Held      *locks.Held
}

// Extension is one policy's parsed block.
type Extension struct {
	PolicyID string
	Value    json.RawMessage
}

type Extensions []Extension

func (e Extensions) of(id string) json.RawMessage {
	for _, x := range e {
		if x.PolicyID == id {
			return x.Value
		}
	}
	return nil
}

// ExtensionError is a request error: the checkout answers 400.
type ExtensionError struct{ Message string }

func (e *ExtensionError) Error() string { return e.Message }

// ContributionError reports a malformed or colliding checkout contribution. The checkout fails closed.
type ContributionError struct{ PolicyID, Key, Reason string }

func (e *ContributionError) Error() string {
	return fmt.Sprintf("payment policy %q metadata %q: %s", e.PolicyID, e.Key, e.Reason)
}

// ParseExtensions validates the request's extensions object (nil when absent). The result holds only parsed blocks, in
// registration order, so a fingerprint covers canonical data.
func (r *Registry) ParseExtensions(raw json.RawMessage) (Extensions, error) {
	blocks := map[string]json.RawMessage{}
	if len(raw) > 0 {
		keys, err := objectKeys(raw)
		if err != nil {
			return nil, &ExtensionError{"extensions must be an object"}
		}
		for _, k := range keys {
			if !slices.ContainsFunc(r.policies, func(p Policy) bool { return p.ID == k && p.ParseExtension != nil }) {
				return nil, &ExtensionError{fmt.Sprintf("unknown extension %q", k)}
			}
		}
		if err := json.Unmarshal(raw, &blocks); err != nil {
			return nil, err
		}
	}
	var out Extensions
	for _, p := range r.policies {
		if p.ParseExtension == nil {
			continue
		}
		v, ok := p.ParseExtension(blocks[p.ID])
		if !ok {
			return nil, &ExtensionError{fmt.Sprintf("invalid extension %q", p.ID)}
		}
		if v != nil {
			out = append(out, Extension{p.ID, v})
		}
	}
	return out, nil
}

// objectKeys keeps the request's order: the first unknown key is the one reported.
func objectKeys(raw json.RawMessage) (keys []string, err error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, fmt.Errorf("not an object: %w", err)
	}
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return nil, err
		}
		keys = append(keys, t.(string))
		var skip json.RawMessage
		if err := d.Decode(&skip); err != nil {
			return nil, err
		}
	}
	return keys, nil
}

func checkRefusal(id string, r Refusal) (Refusal, error) {
	if r.Status != 409 && r.Status != 422 {
		return r, &ContributionError{id, r.Code, "refusal status must be 409 or 422"}
	}
	if jsnum.Trim(r.Code) == "" || jsnum.Trim(r.Message) == "" {
		return r, &ContributionError{id, r.Code, "refusal code and message are required"}
	}
	return r, nil
}

func refuse(id string, r Refusal) error {
	r, err := checkRefusal(id, r)
	if err != nil {
		return err
	}
	return &RefusalError{r}
}

// CheckoutEligibility asks whether the request may proceed, before any discount, points or tax step and before the order
// exists. The first refusal is returned as a RefusalError.
func (h *Host) CheckoutEligibility(ctx context.Context, tx *tenancy.Tx, in EligibilityInput, ext Extensions) error {
	if err := in.Held.Assert(ctx, tx); err != nil {
		return err
	}
	for _, p := range h.policies {
		if p.CheckoutEligibility == nil {
			continue
		}
		in.Extension = ext.of(p.ID)
		refusal, err := call(ctx, tx, in.Held, p.ID, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) (*Refusal, error) {
			in := in
			in.Held = held
			return p.CheckoutEligibility(ctx, tx, in)
		}, nil)
		if err != nil {
			return err
		}
		if refusal != nil {
			return refuse(p.ID, *refusal)
		}
	}
	return nil
}

type OwnedAdjustment struct {
	PolicyID string
	PriceAdjustment
}

type CheckoutOutcome struct {
	Metadata         map[string]any
	Adjustments      []OwnedAdjustment
	ReplacePromotion *int64
}

// engineKeys are the order metadata keys the engine writes itself.
func engineKey(k string) bool {
	switch k {
	case "linked_via", "contact", "taxInclusive", "checkoutFingerprint", "legal_acceptance", "loyalty":
		return true
	}
	return false
}

// OnCheckoutOrder runs right after the order and its lines are inserted. It returns what the engine must apply; the
// reservations it asked for are already held.
func (h *Host) OnCheckoutOrder(ctx context.Context, tx *tenancy.Tx, in CheckoutOrderInput, ext Extensions) (CheckoutOutcome, error) {
	out := CheckoutOutcome{Metadata: map[string]any{}}
	if err := in.Held.Assert(ctx, tx); err != nil {
		return out, err
	}
	var requests []ownedRequest
	owner := map[string]string{}
	replacedBy := ""
	for _, p := range h.policies {
		if p.OnCheckoutOrder == nil {
			continue
		}
		in.Extension = ext.of(p.ID)
		res, err := call(ctx, tx, in.Held, p.ID, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) (CheckoutOrderResult, error) {
			in := in
			in.Held = held
			return p.OnCheckoutOrder(ctx, tx, in)
		}, nil)
		if err != nil {
			return out, err
		}
		switch {
		case res.Veto != nil && res.Refusal != nil:
			return out, &ContributionError{p.ID, "refusal", "veto and refusal are mutually exclusive"}
		case res.Veto != nil:
			return out, &VetoError{*res.Veto}
		case res.Refusal != nil:
			return out, refuse(p.ID, *res.Refusal)
		}
		for _, k := range sortedKeys(res.Metadata) {
			if engineKey(k) {
				return out, &ContributionError{p.ID, k, "engine-owned key"}
			}
			if first, taken := owner[k]; taken {
				return out, &ContributionError{p.ID, k, "already set by policy " + first}
			}
			owner[k], out.Metadata[k] = p.ID, res.Metadata[k]
		}
		for _, r := range res.Reserve {
			requests = append(requests, ownedRequest{p.ID, r})
		}
		if d := res.ReplacePromotion; d != nil {
			if *d < 0 {
				return out, &ContributionError{p.ID, "replacePromotion", "fixedDiscount must be a non-negative integer"}
			}
			if out.ReplacePromotion != nil {
				return out, &ContributionError{p.ID, "replacePromotion", "promotion already replaced by policy " + replacedBy}
			}
			out.ReplacePromotion, replacedBy = d, p.ID
		}
		if a := res.PriceAdjustment; a != nil {
			if a.Amount == 0 {
				return out, &ContributionError{p.ID, a.Code, "adjustment amount must be a non-zero integer"}
			}
			if jsnum.Trim(a.Label) == "" {
				return out, &ContributionError{p.ID, a.Code, "adjustment label is required"}
			}
			out.Adjustments = append(out.Adjustments, OwnedAdjustment{p.ID, *a})
		}
	}
	return out, h.reserve(ctx, tx, in.Held, in.Order.ID, requests)
}

// HasCheckoutOrderPolicy is true when a promotion may still be replaced after discount-dependent checks ran.
func (r *Registry) HasCheckoutOrderPolicy() bool {
	return slices.ContainsFunc(r.policies, func(p Policy) bool { return p.OnCheckoutOrder != nil })
}

// HasReplayPolicy is true when returning a stored order needs that order's own lock set.
func (r *Registry) HasReplayPolicy() bool {
	return slices.ContainsFunc(r.policies, func(p Policy) bool { return p.CheckoutReplay != nil || p.LegacyFingerprint != nil })
}

// CheckoutReplay asks every policy whether a stored order may be returned. nil allows; the first refusal wins.
func (h *Host) CheckoutReplay(ctx context.Context, tx *tenancy.Tx, in ReplayInput, ext Extensions) (*Refusal, error) {
	if err := in.Held.Assert(ctx, tx); err != nil {
		return nil, err
	}
	for _, p := range h.policies {
		if p.CheckoutReplay == nil {
			continue
		}
		in.Extension = ext.of(p.ID)
		d, err := call(ctx, tx, in.Held, p.ID, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) (ReplayDecision, error) {
			in := in
			in.Held = held
			return p.CheckoutReplay(ctx, tx, in)
		}, nil)
		if err != nil {
			return nil, err
		}
		if d.Allow {
			continue
		}
		r := d.Refusal
		if r.Status == 0 {
			r.Status = 422
		}
		if r.Code == "" {
			r.Code = "LEGAL_ACCEPTANCE_REQUIRED"
		}
		if r.Message == "" {
			r.Message = "checkout replay refused by payment policy"
		}
		r, err = checkRefusal(p.ID, r)
		return &r, err
	}
	return nil, nil
}

// LegacyFingerprints returns the fingerprints an earlier deployment may have stored for this request. Call it only after
// CheckoutReplay allowed the replay, and accept a candidate only when it equals the order's own stored fingerprint.
func (h *Host) LegacyFingerprints(ctx context.Context, tx *tenancy.Tx, in FingerprintInput, ext Extensions) ([]string, error) {
	if err := in.Held.Assert(ctx, tx); err != nil {
		return nil, err
	}
	var out []string
	for _, p := range h.policies {
		if p.LegacyFingerprint == nil {
			continue
		}
		in.Extension = ext.of(p.ID)
		candidate, err := call(ctx, tx, in.Held, p.ID, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) (string, error) {
			in := in
			in.Held = held
			return p.LegacyFingerprint(ctx, tx, in)
		}, nil)
		if err != nil {
			return nil, err
		}
		if candidate != "" {
			out = append(out, candidate)
		}
	}
	return out, nil
}
