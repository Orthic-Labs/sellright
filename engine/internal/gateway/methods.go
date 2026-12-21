package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

// Method is a supported payment method.
type Method string

const (
	Manual   Method = "manual"
	COD      Method = "cod"
	Stripe   Method = "stripe"
	GiftCard Method = "gift_card"
	NMI      Method = "nmi"
	Sezzle   Method = "sezzle"
)

// Methods returns the closed set, in the source's order.
func Methods() []Method { return []Method{Manual, COD, Stripe, GiftCard, NMI, Sezzle} }

func Supported(m string) bool { return slices.Contains(Methods(), Method(m)) }

// MethodSetting is a store's configuration of one method. Mode is "" when the store never chose one.
type MethodSetting struct {
	Enabled bool
	Mode    Mode
}

// object decodes a JSON object with exact-case keys. encoding/json matches struct fields without case, which would
// read a key the TypeScript engine ignores.
func object(raw json.RawMessage) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

func path(raw json.RawMessage, keys ...string) json.RawMessage {
	for _, k := range keys {
		raw = object(raw)[k]
	}
	return raw
}

func str(raw json.RawMessage) (string, bool) {
	var s *string
	if json.Unmarshal(raw, &s) != nil || s == nil {
		return "", false
	}
	return *s, true
}

func isTrue(raw json.RawMessage) bool { return string(raw) == "true" }

// SettingFor reads payments.<method> from a store config. Methods fail closed: only true, or an object with enabled
// true, turns one on.
func SettingFor(config json.RawMessage, method Method) MethodSetting {
	raw := path(config, "payments", string(method))
	if isTrue(raw) {
		return MethodSetting{Enabled: true}
	}
	o := object(raw)
	s := MethodSetting{Enabled: isTrue(o["enabled"])}
	if m, ok := str(o["mode"]); ok && Mode(m).Valid() {
		s.Mode = Mode(m)
	}
	return s
}

func Enabled(config json.RawMessage, method string) bool {
	return Supported(method) && SettingFor(config, Method(method)).Enabled
}

// SettingPatch is an admin change to payments.<method>: either a plain toggle or named fields.
type SettingPatch struct {
	Toggle  *bool // set: a plain true or false; the other fields are ignored
	Enabled *bool
	Mode    *Mode
}

// MergeSetting applies a patch and keeps every other key of an object setting (the per-mode verifiedAt markers).
func MergeSetting(existing json.RawMessage, p SettingPatch) (json.RawMessage, error) {
	base := object(existing)
	if p.Toggle != nil && base == nil && !isArray(existing) {
		return jsonx.Marshal(*p.Toggle)
	}
	if base == nil {
		base = map[string]json.RawMessage{}
		if isTrue(existing) {
			base["enabled"] = existing
		}
	}
	enabled := p.Enabled
	if p.Toggle != nil {
		enabled = p.Toggle
	}
	if enabled != nil {
		base["enabled"], _ = jsonx.Marshal(*enabled)
	}
	if p.Mode != nil && p.Toggle == nil {
		base["mode"], _ = jsonx.Marshal(*p.Mode)
	}
	return jsonx.Marshal(base)
}

func isArray(raw json.RawMessage) bool {
	var a []json.RawMessage
	return json.Unmarshal(raw, &a) == nil && a != nil
}

// offline is a tender with no gateway. A shopper can never settle one by naming it; its refund is a ledger entry.
type offline Method

func (o offline) Method() Method       { return Method(o) }
func (offline) RequiresRedirect() bool { return false }
func (o offline) CreatePayment(context.Context, PaymentInput) PaymentResult {
	return Fail(string(o) + " is an internal/offline tender and cannot be settled from shopper checkout")
}
func (offline) RefundPayment(context.Context, RefundInput) RefundResult {
	return RefundResult{State: Settled}
}

// Registry maps every supported method to its provider.
type Registry struct{ byMethod map[Method]Provider }

// NewRegistry adds the offline tenders to the given gateway providers.
func NewRegistry(providers ...Provider) (*Registry, error) {
	r := &Registry{byMethod: map[Method]Provider{Manual: offline(Manual), COD: offline(COD), GiftCard: offline(GiftCard)}}
	for _, p := range providers {
		m := p.Method()
		if !Supported(string(m)) || r.byMethod[m] != nil {
			return nil, fmt.Errorf("payment method %q is unsupported or registered twice", string(m))
		}
		r.byMethod[m] = p
	}
	return r, nil
}

// Get returns nil, nil for a method that does not exist. A supported method nobody registered is an error, so it can
// never read as "nothing to do at the gateway".
func (r *Registry) Get(method string) (Provider, error) {
	if !Supported(method) {
		return nil, nil
	}
	p := r.byMethod[Method(method)]
	if p == nil {
		return nil, fmt.Errorf("payment method %q has no provider in this engine", method)
	}
	return p, nil
}
