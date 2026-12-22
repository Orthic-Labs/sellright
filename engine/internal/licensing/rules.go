package licensing

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Rules is what a deployment decides about its apps. The engine names no app: without rules every licence has a flat
// number of seats, every request is allowed, and trials last fourteen days.
type Rules struct {
	Devices  map[string]DevicePolicy // by app key
	Tiers    map[string]TierCatalog  // by app key
	Policy   Policy
	Provider Provider
}

// DevicePolicy limits an app's devices per pool instead of per licence.
type DevicePolicy struct {
	// Marker is stamped on new licences as metadata.device_policy. A licence of no seats without it was sold as unlimited
	// and stays unlimited.
	Marker        string
	Caps          map[string]int    // active devices per pool; a pool that is not listed has no cap
	LeasablePools []string          // nil: computer and mobile
	PooledSeats   bool              // issue licences with 0 seats, so that only the caps count
	PlatformPools map[string]string // additions and overrides
	LeaseSeconds  *int64            // nil: 7 days
	GraceSeconds  *int64            // offline use past the lease's end; nil: 14 days
	// Sources maps the server's own route or proof to a class and pool. nil: desktop only.
	Sources map[string]DeviceClass
}

type DeviceClass struct{ Class, Pool string }

const (
	poolComputer  = "computer"
	poolMobile    = "mobile"
	poolCompanion = "companion" // a watch: it is served by the phone it is paired with, and never takes a seat itself
)

func (r Rules) pool(app, platform string) string {
	if p := r.Devices[app].PlatformPools[platform]; p != "" {
		return p
	}
	switch platform {
	case "macos", "windows", "linux":
		return poolComputer
	case "ios", "ipados", "android":
		return poolMobile
	case "watchos":
		return poolCompanion
	}
	return ""
}

func (r Rules) leasable(app, pool string) bool {
	pools := r.Devices[app].LeasablePools
	if pools == nil {
		pools = []string{poolComputer, poolMobile}
	}
	return slices.Contains(pools, pool)
}

func (r Rules) cap(app, pool string) int {
	if n, ok := r.Devices[app].Caps[pool]; ok {
		return n
	}
	return math.MaxInt
}

// bounded reports whether pool caps apply to a licence.
func (r Rules) bounded(app string, seats int64, metadata json.RawMessage) bool {
	p, ok := r.Devices[app]
	return ok && (seats > 0 || metadataText(metadata, "device_policy") == p.Marker)
}

func (r Rules) classOf(app, source string) (DeviceClass, bool) {
	p, ok := r.Devices[app]
	if !ok {
		return DeviceClass{}, false
	}
	if p.Sources == nil {
		return DeviceClass{"desktop", poolComputer}, source == "desktop"
	}
	c, ok := p.Sources[source]
	return c, ok
}

func (r Rules) leaseSeconds(app string) (ttl, grace int64) {
	ttl, grace = 7*daySeconds, 14*daySeconds
	if p := r.Devices[app]; p.LeaseSeconds != nil {
		ttl = *p.LeaseSeconds
	}
	if p := r.Devices[app]; p.GraceSeconds != nil {
		grace = *p.GraceSeconds
	}
	return ttl, grace
}

// stamp adds the app's device policy marker to a new licence's metadata.
func (r Rules) stamp(app string, metadata json.RawMessage) (json.RawMessage, error) {
	p, ok := r.Devices[app]
	if !ok {
		return metadata, nil
	}
	m := fields(metadata)
	if m == nil {
		m = map[string]json.RawMessage{}
	}
	marker, err := jsonx.Marshal(p.Marker)
	if err != nil {
		return nil, err
	}
	m["device_policy"] = marker
	return jsonx.Marshal(m)
}

func fields(raw json.RawMessage) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m) // anything but an object has no fields
	return m
}

func metadataText(metadata json.RawMessage, key string) string {
	var s string
	_ = json.Unmarshal(fields(metadata)[key], &s)
	return s
}

// TierCatalog says what an app's plans unlock.
type TierCatalog struct {
	Aliases  map[string]string   // metadata.tier -> the tier that authorizes
	Features map[string][]string // by tier
}

// Tier resolves a stored plan name. An unknown one is its own tier.
func (r Rules) Tier(app, plan string) string {
	if t, ok := r.Tiers[app].Aliases[plan]; ok {
		return t
	}
	return plan
}

// Unlocked is what a licence gives: its tier, "" for none, and its features as a JSON list.
func (r Rules) Unlocked(app string, metadata json.RawMessage) (tier string, features json.RawMessage, err error) {
	if plan := metadataText(metadata, "tier"); plan != "" {
		tier = r.Tier(app, plan)
	}
	var own []json.RawMessage
	if raw := fields(metadata)["features"]; json.Unmarshal(raw, &own) == nil && own != nil {
		text := string(raw)
		features, err = jsval.Canonical(&text)
		return tier, features, err
	}
	list := []string{}
	if tier != "" && r.Tiers[app].Features[tier] != nil {
		list = r.Tiers[app].Features[tier]
	}
	features, err = jsonx.Marshal(list)
	return tier, features, err
}

// Path is where a right is granted or refreshed.
type Path string

const (
	PathActivate     Path = "activate"
	PathRefresh      Path = "refresh"
	PathUpdateFeed   Path = "update_feed"
	PathLeaseIssue   Path = "lease_issue"
	PathLeaseRenew   Path = "lease_renew"
	PathStoreKitLink Path = "storekit_link"
	PathWindowsLink  Path = "windows_link" // a plugin's own route
)

// ExtensionPath is a request whose body may carry fields of the policy's own.
type ExtensionPath string

const (
	ExtActivate   ExtensionPath = "activate"
	ExtRefresh    ExtensionPath = "refresh"
	ExtLeaseIssue ExtensionPath = "lease_issue"
	ExtTrial      ExtensionPath = "trial"
)

// Request is a grant or a refresh put to the policy.
type Request struct {
	Path     Path
	License  License
	Platform string  // lease_issue, storekit_link, windows_link
	Pool     *string // lease_issue: the derived pool; otherwise the activation's
	Ext      map[string]json.RawMessage
	Now      time.Time
}

type Verdict int

const (
	Allow            Verdict = iota
	DenyNotFound             // the caller answers as if the licence did not exist
	RejectedPlatform         // activate, lease_issue and storekit_link show Reason; the others answer as DenyNotFound
)

type Decision struct {
	Verdict Verdict
	Reason  string
}

// Policy holds the decisions a deployment makes. A nil field keeps the default.
type Policy struct {
	// PreRoute runs before the rate limit and any lookup of an activation. A returned error is the answer.
	PreRoute func(body json.RawMessage, ext map[string]json.RawMessage, header func(string) string) *httpx.Error
	// Extensions reads the policy's own request fields. Its error is the answer: an *httpx.Error, or anything else for a 500.
	Extensions func(path ExtensionPath, body json.RawMessage) (map[string]json.RawMessage, error)
	// Authorize runs in the grant's transaction, under the licence's row lock.
	Authorize func(ctx context.Context, tx *tenancy.Tx, r Request) (Decision, error)
	// Scope is the entitlement_scope claim, "" for none.
	Scope func(path Path, app string, metadata json.RawMessage, pool *string) string
	// LeaseUnlimited lifts the pool cap for a licence.
	LeaseUnlimited func(app string, seats int64, metadata json.RawMessage, pool string) bool
	Trial          func(TrialRequest) TrialTerm
}

type TrialRequest struct {
	StoreID, App, Email string
	Resend              bool
	Prior               json.RawMessage // the existing trial's metadata, on a resend
	Ext                 map[string]json.RawMessage
	Now                 time.Time
}

type TrialTerm struct {
	Days     float64
	Metadata map[string]any // added to {tier: pro, kind: trial}
}

const trialDays = 14

func (r Rules) trial(q TrialRequest) TrialTerm {
	if r.Policy.Trial == nil {
		return TrialTerm{Days: trialDays}
	}
	return r.Policy.Trial(q)
}

// Authorize asks the policy about a right granted by another package.
func (s *Service) Authorize(ctx context.Context, tx *tenancy.Tx, q Request) (Decision, error) {
	return s.Rules.authorize(ctx, tx, q)
}

func (r Rules) authorize(ctx context.Context, tx *tenancy.Tx, q Request) (Decision, error) {
	if r.Policy.Authorize == nil {
		return Decision{}, nil
	}
	if q.Ext == nil {
		q.Ext = map[string]json.RawMessage{}
	}
	return r.Policy.Authorize(ctx, tx, q)
}

func (r Rules) scope(path Path, app string, metadata json.RawMessage, pool *string) string {
	if r.Policy.Scope == nil {
		return ""
	}
	return r.Policy.Scope(path, app, metadata, pool)
}

// Field is one field of an answer.
type Field = jsval.Field

// Veto is an error a provider returns to refuse a request. Everything the request did is rolled back.
type Veto struct {
	Status        int
	Code, Message string
}

func (v *Veto) Error() string { return v.Message }

// Provider adds to the answers of the licence routes, for example a signed token, or refuses them with a Veto. Its hooks
// run in the transaction that did the work, after it; Deactivate runs before. A returned field replaces one of the same
// name.
type Provider struct {
	Activate   func(ctx context.Context, tx *tenancy.Tx, g Grant) ([]Field, error)
	Refresh    func(ctx context.Context, tx *tenancy.Tx, g Grant) ([]Field, error)
	Deactivate func(ctx context.Context, tx *tenancy.Tx, app, activationToken string) ([]Field, error)
	Trial      func(ctx context.Context, tx *tenancy.Tx, t TrialGrant) ([]Field, error)
}

// Grant is an activation as its provider sees it.
type Grant struct {
	App             string
	License         License
	ActivationID    string
	ActivationToken string  // activate only
	DeviceID        *string // nil when a refresh did not name it
	Now             time.Time
	Ext             map[string]json.RawMessage
	Offered         []int
}

type TrialGrant struct {
	App, Email, LicenseKey, CustomerID string
	Resend                             bool
}
