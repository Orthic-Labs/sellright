package replay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/licensing"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

func object(raw json.RawMessage) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m)
	return m
}

func text(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

func ptr[T any](v T) *T { return &v }

// rulesNamed is the Go half of scripts/oracle/licensing-rules.vec.ts. signer and service are read when a hook runs.
func rulesNamed(name string, service func() *licensing.Service) (r licensing.Rules, err error) {
	if name == "none" || name == "paired" || name == "no sandbox" {
		return r, nil
	}
	r.Tiers = map[string]licensing.TierCatalog{"acme": {Aliases: map[string]string{"family": "pro"}, Features: map[string][]string{"pro": {"export", "sync"}}}}
	r.Devices = map[string]licensing.DevicePolicy{"acme": {Marker: "pools-v1", Caps: map[string]int{"computer": 2, "mobile": 1, "living_room": 1}, PooledSeats: true, LeasablePools: []string{"computer", "mobile", "living_room"},
		PlatformPools: map[string]string{"tvos": "living_room"}, LeaseSeconds: ptr(int64(3600)), GraceSeconds: ptr(int64(60)),
		Sources: map[string]licensing.DeviceClass{"desktop": {Class: "desktop", Pool: "computer"}, "phone": {Class: "iphone", Pool: "mobile"}}}}
	if name == "pools" {
		return r, nil
	}
	if name != "scripted" {
		return r, fmt.Errorf("no rules named %q", name)
	}
	meta := func(raw json.RawMessage, key string) json.RawMessage { return object(raw)[key] }
	r.Policy = licensing.Policy{
		PreRoute: func(_ json.RawMessage, _ map[string]json.RawMessage, header func(string) string) *httpx.Error {
			if header("x-client") == "blocked" {
				return httpx.NewError(403, "", "client is blocked")
			}
			return nil
		},
		Extensions: func(path licensing.ExtensionPath, body json.RawMessage) (map[string]json.RawMessage, error) {
			out := map[string]json.RawMessage{}
			switch path {
			case licensing.ExtActivate:
				if raw := object(body)["platform"]; raw != nil {
					if v := text(raw); v != "mac" && v != "win" {
						return nil, httpx.NewError(400, "INVALID_REQUEST", `invalid request: platform Invalid option: expected one of "mac"|"win"`)
					}
					out["platform"] = raw
				}
			case licensing.ExtTrial:
				if raw := object(body)["campaign"]; raw != nil {
					if raw[0] != '"' {
						return nil, httpx.NewError(400, "INVALID_REQUEST", "invalid request: campaign Invalid input: expected string, received number")
					}
					out["campaign"] = raw
				}
			}
			return out, nil
		},
		Authorize: func(_ context.Context, _ *tenancy.Tx, q licensing.Request) (licensing.Decision, error) {
			if string(meta(q.License.Metadata, "sandbox")) == "true" {
				return licensing.Decision{Verdict: licensing.DenyNotFound}, nil
			}
			only, on := text(meta(q.License.Metadata, "only")), q.Platform
			if on == "" {
				on = text(q.Ext["platform"])
			}
			if on == "" && q.Pool != nil {
				on = *q.Pool
			}
			if only != "" && only != on {
				return licensing.Decision{Verdict: licensing.RejectedPlatform, Reason: "only " + only}, nil
			}
			return licensing.Decision{}, nil
		},
		Scope: func(_ licensing.Path, _ string, m json.RawMessage, _ *string) string { return text(meta(m, "scope")) },
		LeaseUnlimited: func(_ string, _ int64, m json.RawMessage, _ string) bool {
			return string(meta(m, "unlimited")) == "true"
		},
		Trial: func(q licensing.TrialRequest) licensing.TrialTerm {
			t := licensing.TrialTerm{Days: 3.5}
			if q.Resend {
				if t.Days = 14; meta(q.Prior, "days") != nil {
					_ = json.Unmarshal(meta(q.Prior, "days"), &t.Days)
				}
				return t
			}
			var campaign any
			if c := text(q.Ext["campaign"]); c != "" {
				t.Days, campaign = 7, c
			}
			t.Metadata = map[string]any{"days": t.Days, "campaign": campaign}
			return t
		},
	}
	unlocked := func(g licensing.Grant) (tier any, features json.RawMessage, token any, err error) {
		s := service()
		name, features, err := s.Rules.Unlocked(g.App, g.License.Metadata)
		if err != nil || name == "" {
			return nil, features, nil, err
		}
		device := "none"
		if g.DeviceID != nil {
			device = *g.DeviceID
		}
		e := licensing.Entitlement{LicenseID: g.License.ID, App: g.App, Tier: name, Features: features, DeviceID: device, Offered: g.Offered}
		if g.License.ExpiresAt != nil {
			e.ExpiresAt = ptr(g.License.ExpiresAt.Unix())
		}
		signed, err := s.Signer.Sign(e, g.Now)
		return name, features, signed, err
	}
	r.Provider = licensing.Provider{
		Activate: func(ctx context.Context, tx *tenancy.Tx, g licensing.Grant) ([]licensing.Field, error) {
			if strings.HasPrefix(*g.DeviceID, "veto") {
				return nil, &licensing.Veto{Status: 403, Code: "on_hold", Message: "this licence is on hold"}
			}
			if strings.HasPrefix(*g.DeviceID, "crash") {
				return nil, errors.New("provider failed")
			}
			tier, features, token, err := unlocked(g)
			if err != nil {
				return nil, err
			}
			recorded, err := licensing.RecordTokenIssued(ctx, tx, g.App, g.ActivationID)
			return []licensing.Field{{Key: "message", Value: "Welcome"}, {Key: "signedToken", Value: token}, {Key: "recorded", Value: recorded}, {Key: "entitlements", Value: struct {
				V        int             `json:"v"`
				Tier     any             `json:"tier"`
				Features json.RawMessage `json:"features"`
			}{1, tier, features}}}, err
		},
		Refresh: func(_ context.Context, _ *tenancy.Tx, g licensing.Grant) ([]licensing.Field, error) {
			if string(meta(g.License.Metadata, "frozen")) == "true" {
				return nil, &licensing.Veto{Status: 409, Code: "frozen", Message: "try later"}
			}
			_, _, token, err := unlocked(g)
			return []licensing.Field{{Key: "signedToken", Value: token}}, err
		},
		Deactivate: func(_ context.Context, _ *tenancy.Tx, _, token string) ([]licensing.Field, error) {
			if token == "locked" {
				return nil, &licensing.Veto{Status: 409, Code: "locked", Message: "support hold"}
			}
			return []licensing.Field{{Key: "released", Value: true}}, nil
		},
		Trial: func(_ context.Context, _ *tenancy.Tx, t licensing.TrialGrant) ([]licensing.Field, error) {
			if strings.HasPrefix(t.Email, "veto") {
				return nil, &licensing.Veto{Status: 403, Code: "no_trial", Message: "no trial for you"}
			}
			outcome := "issued"
			if t.Resend {
				outcome = "resend"
			}
			return []licensing.Field{{Key: "outcome", Value: outcome}}, nil
		},
	}
	return r, nil
}

// call runs a function plugins use and gives its result the shape the TypeScript engine's has.
func call(ctx context.Context, tx *tenancy.Tx, s *licensing.Service, fn string, raw json.RawMessage) (any, error) {
	var in struct {
		AppKey, LicenseKey, DeviceIDHash, Platform, LeaseID, LicenseID, ActivationID, DeviceID, ActivationSource, OrderID string
		DeviceLabel                                                                                                       *string
		OfferedVersions                                                                                                   []int
		Lines                                                                                                             []licensing.EditedLine
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	refused := func(r licensing.Refusal, reason string) any {
		if r == licensing.PlatformRejected {
			return map[string]any{"kind": r, "reason": reason}
		}
		return map[string]any{"kind": r}
	}
	kind := func(ok bool) any {
		if ok {
			return map[string]any{"kind": "ok"}
		}
		return map[string]any{"kind": "notfound"}
	}
	switch fn {
	case "lease":
		l, err := s.IssueLease(ctx, tx, in.AppKey, in.LicenseKey, licensing.Device{DeviceIDHash: in.DeviceIDHash, Platform: in.Platform, Label: in.DeviceLabel, Offered: in.OfferedVersions})
		if err != nil || l.Refusal != "" {
			return refused(l.Refusal, l.Reason), err
		}
		return map[string]any{"kind": "ok", "activationId": l.ActivationID, "activationToken": l.ActivationToken, "lease": l.Lease}, nil
	case "renew":
		l, err := s.RenewLease(ctx, tx, in.AppKey, in.DeviceIDHash, in.LeaseID, nil, nil)
		if err != nil || l.Refusal != "" {
			return refused(l.Refusal, l.Reason), err
		}
		return map[string]any{"kind": "ok", "lease": l.Lease}, nil
	case "revokeDevice":
		ok, err := s.RevokeDevice(ctx, tx, in.LicenseID, in.ActivationID)
		return kind(ok), err
	case "removeDevice":
		return kind(true), s.RemoveDevice(ctx, tx, in.AppKey, in.DeviceIDHash, in.LeaseID)
	case "activate":
		a, err := s.Activate(ctx, tx, in.AppKey, licensing.Activation{Key: in.LicenseKey, DeviceID: in.DeviceID, Source: in.ActivationSource})
		if err != nil || a.Refusal != "" {
			return refused(a.Refusal, a.Reason), err
		}
		return map[string]any{"kind": "ok", "activationId": a.ActivationID, "activationToken": a.ActivationToken}, nil
	case "recordToken":
		ok, err := licensing.RecordTokenIssued(ctx, tx, in.AppKey, in.ActivationID)
		return map[string]any{"ok": ok}, err
	case "stranded":
		lines, err := licensing.StrandedByEdit(ctx, tx, in.OrderID, in.Lines)
		if lines == nil {
			lines = []string{}
		}
		return map[string]any{"lines": lines}, err
	}
	return nil, fmt.Errorf("no function %q", fn)
}
