// Package auth decides who a request is and what it may do: customer and admin sessions, agent tokens, cookies, CSRF,
// roles, permissions and the agent deny set. It is a port of packages/api/src/auth; both engines read and write the same
// rows and cookies, so switching between them signs nobody out.
//
// Every lookup error is returned to the caller, who answers with a refusal. No function here turns an error into "no
// session needed" or "allowed".
package auth

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// Config holds the settings of env.ts that sessions and cookies depend on.
type Config struct {
	Production            bool
	SessionTTLDays        float64
	SessionRenewable      bool
	SessionRenewWindow    float64 // days
	AdminSessionTTLDays   float64
	AdminSessionIdleHours float64 // 0 = no idle timeout
	AdminRequireTOTP      TOTPMode
	AgentTokenTTLDays     int // 0 = never expires
	MasterKey             string
	PasskeysOff           bool // PASSKEYS_ENABLED is not 1
}

// ConfigFromLookup reads the variables with env.ts's names, defaults and validation.
func ConfigFromLookup(get func(string) (string, bool)) (Config, error) {
	var errs []error
	number := func(name string, def float64, ok func(float64) bool) float64 {
		raw, set := get(name)
		if !set {
			return def
		}
		v, valid := jsnum.Number(raw)
		if !valid || math.IsInf(v, 0) || !ok(v) {
			errs = append(errs, fmt.Errorf("%s is not a valid number", name))
		}
		return v
	}
	enum := func(name, def string, allowed ...string) string {
		raw, set := get(name)
		if !set {
			return def
		}
		for _, a := range allowed {
			if raw == a {
				return raw
			}
		}
		errs = append(errs, fmt.Errorf("%s must be one of %s", name, strings.Join(allowed, ", ")))
		return def
	}
	positive := func(v float64) bool { return v > 0 }
	notNegative := func(v float64) bool { return v >= 0 }
	renewable, set := get("SESSION_RENEWABLE")
	if set && jsnum.Trim(renewable) != "" && renewable != "true" && renewable != "false" {
		errs = append(errs, errors.New("SESSION_RENEWABLE must be one of true, false"))
	}
	c := Config{
		Production:            enum("NODE_ENV", "development", "development", "test", "production") == "production",
		SessionTTLDays:        number("SESSION_TTL_DAYS", 30, positive),
		SessionRenewable:      renewable == "true",
		SessionRenewWindow:    number("SESSION_RENEW_WINDOW_DAYS", 7, positive),
		AdminSessionTTLDays:   number("ADMIN_SESSION_TTL_DAYS", 14, positive),
		AdminSessionIdleHours: number("ADMIN_SESSION_IDLE_HOURS", 12, notNegative),
		AdminRequireTOTP:      TOTPMode(enum("ADMIN_REQUIRE_TOTP", "off", "off", "privileged", "all")),
		AgentTokenTTLDays: int(number("ADMIN_AGENT_TOKEN_TTL_DAYS", 90, func(v float64) bool {
			_, whole := jsnum.SafeInteger(v)
			return whole && v >= 0
		})),
	}
	c.MasterKey, _ = get("SELLRIGHT_MASTER_KEY")
	c.PasskeysOff = enum("PASSKEYS_ENABLED", "1", "0", "1") != "1"
	return c, errors.Join(errs...)
}

const dayMS = 24 * 60 * 60 * 1000

// maxDateMS is the largest JavaScript time value; a later expiry is an invalid Date there and an error here.
const maxDateMS = 8.64e15

// millis is Date.getTime: Postgres keeps microseconds, a JavaScript Date does not. Comparing at any other precision
// would let one engine accept a session the other refuses.
func millis(t time.Time) int64 { return t.UnixMilli() }

// dateAt is new Date(ms), which drops the fraction of a millisecond.
func dateAt(ms float64) (time.Time, error) {
	if math.IsNaN(ms) || math.Abs(ms) > maxDateMS {
		return time.Time{}, errors.New("session expiry is out of range")
	}
	return time.UnixMilli(int64(ms)).UTC(), nil
}
