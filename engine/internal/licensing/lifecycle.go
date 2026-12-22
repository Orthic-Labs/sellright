package licensing

import (
	"encoding/json"
	"time"
)

type LicenseKind string

const (
	Trial    LicenseKind = "trial"
	Lifetime LicenseKind = "lifetime"
	Term     LicenseKind = "term"
)

// Stage says how final the right is.
type Stage string

const (
	TimeBound   Stage = "time_bound"
	Provisional Stage = "provisional" // a lifetime licence that can still be refunded
	Final       Stage = "final"
)

const (
	daySeconds       = 86_400
	confirmationDays = 30
	rollingTermDays  = 30
	finalExpiry      = 253_402_300_799 // 9999-12-31T23:59:59Z
)

// Windows changes the periods of PlanLifecycle; a nil field keeps the default.
type Windows struct{ ConfirmationDays, RollingTermDays, FinalExpiry *int64 }

// Lifecycle is what a token for a licence should say about its end.
type Lifecycle struct {
	Kind            LicenseKind
	Stage           Stage
	IssuedAt        int64
	ConfirmationDue *int64
	TokenExpiresAt  int64
	ValidUntil      *time.Time // for display only; apps trust the token
}

func unix(t time.Time) int64 { return t.Unix() }

// PlanLifecycle derives the token's end from the licence. A lifetime licence first gets one fixed window that starts
// when it was issued, not when it was activated: until then a refund is likely, and the app must ask again. After it the
// token lasts for good, so the caller must have checked that the licence is active.
func PlanLifecycle(createdAt time.Time, expiresAt *time.Time, metadata json.RawMessage, now time.Time, w Windows) Lifecycle {
	or := func(v *int64, def int64) int64 {
		if v != nil {
			return *v
		}
		return def
	}
	p := Lifecycle{IssuedAt: unix(createdAt)}
	if expiresAt != nil {
		p.Kind, p.Stage, p.TokenExpiresAt, p.ValidUntil = Term, TimeBound, unix(*expiresAt), expiresAt
		if metadataText(metadata, "kind") == "trial" {
			p.Kind = Trial
		} else {
			p.TokenExpiresAt = min(p.TokenExpiresAt, unix(now)+or(w.RollingTermDays, rollingTermDays)*daySeconds)
		}
		return p
	}
	due := p.IssuedAt + or(w.ConfirmationDays, confirmationDays)*daySeconds
	p.Kind, p.ConfirmationDue = Lifetime, &due
	if unix(now) < due {
		until := time.Unix(due, 0).UTC()
		p.Stage, p.TokenExpiresAt, p.ValidUntil = Provisional, due, &until
		return p
	}
	p.Stage, p.TokenExpiresAt = Final, or(w.FinalExpiry, finalExpiry)
	return p
}
