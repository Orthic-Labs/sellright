package auth

// TOTPMode is ADMIN_REQUIRE_TOTP.
type TOTPMode string

const (
	TOTPOff        TOTPMode = "off"        // only stores that ask for it
	TOTPPrivileged TOTPMode = "privileged" // installation admins, owners and managers
	TOTPAll        TOTPMode = "all"        // every human admin
)

func privileged(r Role) bool { return r == RoleOwner || r == RoleManager }

// TOTPRequiredFor reports whether policy demands a second factor. Agents never have one.
func TOTPRequiredFor(p *AdminPrincipal, mode TOTPMode) bool {
	if p.Kind != KindHuman {
		return false
	}
	if mode == TOTPAll {
		return true
	}
	for _, st := range p.Stores {
		if privileged(st.Role) && (st.RequireTOTP || mode == TOTPPrivileged) {
			return true
		}
	}
	return mode == TOTPPrivileged && p.IsInstallationAdmin
}

// SecondFactorEnrollmentRequired reports a session that may only enrol. A passkey satisfies the requirement by itself.
func SecondFactorEnrollmentRequired(p *AdminPrincipal) bool {
	return p != nil && p.TOTPRequired && !p.TOTPEnabled && !p.PasskeyEnabled
}

// enrollmentAllowed are the routes an admin who must still enrol may call.
var enrollmentAllowed = set(
	"GET /v1/admin/me",
	"GET /v1/admin/2fa",
	"POST /v1/admin/2fa/setup",
	"POST /v1/admin/2fa/enable",
	"GET /v1/admin/passkeys",
	"POST /v1/admin/passkeys/register/options",
	"POST /v1/admin/passkeys/register/verify",
	"POST /v1/admin/step-up",
	"POST /v1/admin/logout",
)

// passkeyReviewAllowed are the routes left while a password reset has the account's passkeys under review.
var passkeyReviewAllowed = set(
	"GET /v1/admin/me",
	"GET /v1/admin/passkeys",
	"POST /v1/admin/passkeys/review",
	"POST /v1/admin/logout",
)

func set(keys ...string) map[string]bool {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}
