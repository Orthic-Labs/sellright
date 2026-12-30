package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"regexp"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

const (
	SessionCookie        = "sr_admin"
	CSRFCookie           = "sr_csrf"
	CustomerCookie       = "sr_cust"
	CustomerCSRFCookie   = "sr_cust_csrf"
	FederatedNonceCookie = "sr_fed_link"
	PasskeyNonceCookie   = "sr_pk_nonce"
)

// ParseCookies reads a Cookie header. A value that is not valid percent-encoding is dropped: it is not a credential. The
// last of two cookies with one name wins.
func ParseCookies(header string) map[string]string {
	out := map[string]string{}
	if header == "" {
		return out
	}
	for _, part := range strings.Split(header, ";") {
		if i := strings.IndexByte(part, '='); i > 0 {
			if v, ok := decodeURIComponent(jsnum.Trim(part[i+1:])); ok {
				out[jsnum.Trim(part[:i])] = v
			}
		}
	}
	return out
}

// Cookie returns one request cookie, or "".
func Cookie(r *http.Request, name string) string {
	h, _ := Header(r, "Cookie")
	return ParseCookies(h)[name]
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails: the runtime aborts the process instead
	return hex.EncodeToString(b)
}

// NewCSRF returns a fresh double-submit token.
func NewCSRF() string { return randomHex(16) }

func csrfEqual(header, cookie string) bool {
	return header != "" && cookie != "" && subtle.ConstantTimeCompare([]byte(header), []byte(cookie)) == 1
}

func csrfValid(r *http.Request, cookieName string) bool {
	// Only a usable bearer credential waives the check. "Authorization: x" does not.
	if jsnum.Trim(bearerOf(r)) != "" {
		return true
	}
	h, _ := Header(r, "X-Csrf-Token")
	return csrfEqual(h, Cookie(r, cookieName))
}

// CSRFValid checks an admin mutation. A bearer request is exempt: a browser never sends that header by itself.
func CSRFValid(r *http.Request) bool { return csrfValid(r, CSRFCookie) }

// CustomerCSRFValid is the same check for the storefront's cookies, under the names the request's store uses.
func CustomerCSRFValid(r *http.Request) bool {
	// Only a usable bearer credential waives the check, as above. It also spares the store lookup.
	if jsnum.Trim(bearerOf(r)) != "" {
		return true
	}
	h, _ := Header(r, "X-Csrf-Token")
	return csrfEqual(h, customerCookie(r, CustomerCSRFCookie))
}

// CustomerToken returns the customer session token from the bearer header, else the cookie, else "".
func CustomerToken(r *http.Request) string {
	if t := bearerOf(r); t != "" {
		return t
	}
	return customerCookie(r, CustomerCookie)
}

// AdminToken is the same for the admin session. It may hold an agent token.
func AdminToken(r *http.Request) string {
	if t := bearerOf(r); t != "" {
		return t
	}
	return Cookie(r, SessionCookie)
}

// secure is set for HTTPS as the client connected, and always in production in case a proxy lost the header.
func (c Config) secure(r *http.Request) string {
	if proto, _ := Header(r, "X-Forwarded-Proto"); proto == "https" || c.Production {
		return "; Secure"
	}
	return ""
}

func addCookie(w http.ResponseWriter, v string) { w.Header().Add("Set-Cookie", v) }

// The attribute order and spelling below are the TypeScript engine's bytes. http.SetCookie would reorder them.

// SetAuthCookies sets the admin session pair. The cookie lives as long as the absolute session lifetime.
func (c Config) SetAuthCookies(w http.ResponseWriter, r *http.Request, token, csrf string) {
	base := "Path=/; Max-Age=" + jsNumber(math.Ceil(c.AdminSessionTTLDays*24*3600)) + "; SameSite=Lax" + c.secure(r)
	addCookie(w, SessionCookie+"="+token+"; HttpOnly; "+base)
	addCookie(w, CSRFCookie+"="+csrf+"; "+base)
}

func ClearAuthCookies(w http.ResponseWriter) {
	addCookie(w, SessionCookie+"=; HttpOnly; Path=/; Max-Age=0; SameSite=Lax")
	addCookie(w, CSRFCookie+"=; Path=/; Max-Age=0; SameSite=Lax")
}

// CustomerCookieMaxAge is the default customer cookie lifetime in seconds. A caller that resolved the store's policy
// passes ceil(TTLMS/1000) instead: a cookie shorter than its session signs the customer out early.
func (c Config) CustomerCookieMaxAge() float64 { return math.Ceil(c.SessionTTLDays * 24 * 3600) }

// SetCustomerCookies signs a browser in under the names the request's store uses.
func (c Config) SetCustomerCookies(w http.ResponseWriter, r *http.Request, token, csrf string, maxAgeSeconds float64) {
	scheme := cookieScheme(r)
	if scheme == schemeUnknown {
		return
	}
	prefix, secure := "", c.secure(r)
	if scheme == schemeHost {
		prefix, secure = hostPrefix, "; Secure" // a browser refuses a __Host- cookie without it
	}
	base := "Path=/; Max-Age=" + jsNumber(maxAgeSeconds) + "; SameSite=Lax" + secure
	addCookie(w, prefix+CustomerCookie+"="+token+"; HttpOnly; "+base)
	addCookie(w, prefix+CustomerCSRFCookie+"="+csrf+"; "+base)
}

func ClearCustomerCookies(w http.ResponseWriter, r *http.Request) {
	scheme := cookieScheme(r)
	if scheme == schemeUnknown {
		return
	}
	prefix, secure := "", ""
	if scheme == schemeHost {
		prefix, secure = hostPrefix, "; Secure" // also needed to expire one
	}
	addCookie(w, prefix+CustomerCookie+"=; HttpOnly; Path=/; Max-Age=0; SameSite=Lax"+secure)
	addCookie(w, prefix+CustomerCSRFCookie+"=; Path=/; Max-Age=0; SameSite=Lax"+secure)
}

// SetFederatedNonce binds a mailed sign-in link to the browser that asked for it.
func (c Config) SetFederatedNonce(w http.ResponseWriter, r *http.Request, nonce string, maxAgeSeconds float64) {
	addCookie(w, FederatedNonceCookie+"="+nonce+"; HttpOnly; Path=/; Max-Age="+jsNumber(maxAgeSeconds)+"; SameSite=Lax"+c.secure(r))
}

func (c Config) ClearFederatedNonce(w http.ResponseWriter, r *http.Request) {
	addCookie(w, FederatedNonceCookie+"=; HttpOnly; Path=/; Max-Age=0; SameSite=Lax"+c.secure(r))
}

// SetPasskeyNonce binds a passkey challenge to the browser that started the ceremony.
func (c Config) SetPasskeyNonce(w http.ResponseWriter, r *http.Request, nonce string, maxAgeSeconds float64) {
	addCookie(w, PasskeyNonceCookie+"="+nonce+"; HttpOnly; Path=/; Max-Age="+jsNumber(maxAgeSeconds)+"; SameSite=Strict"+c.secure(r))
}

func (c Config) ClearPasskeyNonce(w http.ResponseWriter, r *http.Request) {
	addCookie(w, PasskeyNonceCookie+"=; HttpOnly; Path=/; Max-Age=0; SameSite=Strict"+c.secure(r))
}

var legacyTokenShape = regexp.MustCompile(`^[A-Za-z0-9_-]{1,}$`)

func legacyToken(s string) bool { return len(s) <= 2048 && legacyTokenShape.MatchString(s) }

// LegacyCustomerToken reads the carriers of the previous platform. They are untrusted transport, used only by the
// session migration.
func LegacyCustomerToken(r *http.Request) string {
	if h, _ := Header(r, "X-Vendure-Session-Token"); legacyToken(h) {
		return h
	}
	raw, _ := Header(r, "Cookie")
	cookies := ParseCookies(raw)
	if t := cookies["authToken"]; legacyToken(t) {
		return t
	}
	wrapped := cookies["__vendure_session"]
	if wrapped == "" || jsnum.Len(wrapped) > 8192 {
		return ""
	}
	var payload map[string]json.RawMessage
	var token string
	if json.Unmarshal(looseBase64(wrapped), &payload) != nil || json.Unmarshal(payload["token"], &token) != nil || !legacyToken(token) {
		return ""
	}
	return token
}

// ClearReadableLegacyToken removes only the script-readable copy; the signed HttpOnly cookie stays for a rollback.
func (c Config) ClearReadableLegacyToken(w http.ResponseWriter, r *http.Request) {
	addCookie(w, "authToken=; Path=/; Max-Age=0; SameSite=Lax"+c.secure(r))
}
