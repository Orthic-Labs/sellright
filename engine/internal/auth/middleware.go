package auth

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The admin chain, in this order: RequireAdminCredential, body limit, AdminCSRF, AgentGuard. The shop chain has ShopCSRF.
// Each checks its own path prefix, so all of them can be mounted on the root router.

// preSession are the admin routes a person calls before having a session; a token or secret in the body decides.
var preSession = set(
	"/v1/admin/login",
	"/v1/admin/logout",
	"/v1/admin/capabilities",
	"/v1/admin/passkeys/login/options",
	"/v1/admin/passkeys/login/verify",
	"/v1/admin/login/2fa",
	"/v1/admin/branding",
	"/v1/admin/password/forgot",
	"/v1/admin/password/reset",
	"/v1/admin/password/reset/check",
	"/v1/admin/handoff/token",
)

// staffAccept is public for the invitee, but not in preSession: an agent credential sent with it must still meet the
// deny set.
const staffAccept = "/v1/admin/staff/accept"

const cachePurge = "/v1/admin/cache/purge"

// CacheAdminTokenHeader carries the shared secret of the machine-only cache purge.
const CacheAdminTokenHeader = "X-Cache-Admin-Token"

func mutating(method string) bool {
	return method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch || method == http.MethodDelete
}

func (s *Service) fail(w http.ResponseWriter, r *http.Request, err error) {
	httpx.Fail(w, r, s.log, false, err)
}

func refuse(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	httpx.WriteError(w, r, httpx.NewError(status, code, message))
}

// RequireAdminCredential refuses an anonymous admin request before its body is read, so validation tells it nothing. It
// checks that a credential is present, not that it is valid.
func RequireAdminCredential(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := RequestPath(r)
		if adminPath(p) && r.Method != http.MethodOptions && !preSession[p] && p != staffAccept && AdminToken(r) == "" {
			purge, _ := Header(r, CacheAdminTokenHeader)
			if p != cachePurge || purge == "" {
				refuse(w, r, http.StatusUnauthorized, "NOT_AUTHENTICATED", "not authenticated")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// AdminCSRF checks the double-submit token on every admin mutation that carries a cookie session. The cache purge is
// exempt only on its exact, unencoded path: its handler accepts nothing but the shared token.
func AdminCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := RequestPath(r)
		if adminPath(p) && mutating(r.Method) && !csrfExemptAdmin(p) &&
			(r.Method != http.MethodPost || rawPath(r) != cachePurge) && !CSRFValid(r) {
			refuse(w, r, http.StatusForbidden, "CSRF_INVALID", "CSRF token missing or invalid")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func csrfExemptAdmin(p string) bool {
	switch p {
	case "/v1/admin/capabilities", "/v1/admin/branding": // read-only routes, never exempted in the source
		return false
	}
	return preSession[p] || p == staffAccept
}

var csrfExemptShop = set(
	"/v1/shop/auth/login",
	"/v1/shop/auth/register",
	"/v1/shop/auth/google",
	"/v1/shop/auth/passkey/login/options",
	"/v1/shop/auth/passkey/login/verify",
	"/v1/shop/auth/forgot-password",
	"/v1/shop/auth/reset-password",
	"/v1/shop/auth/verify-email",
)

// ShopCSRF checks storefront mutations that carry a customer cookie. A guest has no session to protect.
func ShopCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := RequestPath(r)
		if shopPath(p) && mutating(r.Method) && !csrfExemptShop[p] && customerCookie(r, CustomerCookie) != "" && !CustomerCSRFValid(r) {
			refuse(w, r, http.StatusForbidden, "CSRF_INVALID", "CSRF token missing or invalid")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// serviceCredentialRoutes authenticate with a credential of their own, so an unknown bearer is theirs to judge.
var serviceCredentialRoutes = set("POST /v1/admin/staff/accept", "POST /v1/admin/cache/purge", "POST /v1/admin/apps/releases")

// AgentGuard resolves the admin once for the whole request, refuses a dead credential on engine routes, confines an admin
// who must enrol or review passkeys, and applies the agent deny set. An agent mutation is recorded before its handler
// runs, so it is attributed even if the handler writes no audit row of its own.
func (s *Service) AgentGuard(table *RouteTable, routes *AgentRoutes) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := RequestPath(r)
			if !adminPath(path) || preSession[path] || AdminToken(r) == "" {
				next.ServeHTTP(w, r)
				return
			}
			admin, err := s.resolveRequest(r)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			matched, route := table.matches(r.Method, path)
			if admin == nil {
				if n := len(matched); n > 0 {
					if key := r.Method + " " + matched[n-1]; routes.builtin[key] && !serviceCredentialRoutes[key] {
						refuse(w, r, http.StatusUnauthorized, "NOT_AUTHENTICATED", "invalid or expired session")
						return
					}
				}
				next.ServeHTTP(w, r) // the handler still requires an admin; plugin routes authenticate themselves
				return
			}
			if route == "" {
				route = path
			}
			r = r.WithContext(WithPrincipal(r.Context(), admin))
			if admin.Kind != KindAgent {
				key := r.Method + " " + route
				if SecondFactorEnrollmentRequired(admin) && !enrollmentAllowed[key] {
					refuse(w, r, http.StatusForbidden, "TOTP_ENROLLMENT_REQUIRED", "two-factor authentication is required for your account — add a passkey or set up an authenticator app to continue")
					return
				}
				if admin.PasskeyReviewRequired && !passkeyReviewAllowed[key] {
					refuse(w, r, http.StatusForbidden, "PASSKEY_REVIEW_REQUIRED", "your password was reset — confirm which passkeys to keep before continuing")
					return
				}
				next.ServeHTTP(w, r)
				return
			}
			s.serveAgent(w, r, next, admin, routes, path, route, matched)
		})
	}
}

type agentAudit struct {
	Method string    `json:"method"`
	Path   string    `json:"path"`
	Route  string    `json:"route"`
	Group  DenyGroup `json:"group,omitempty"`
	Status int       `json:"status,omitempty"`
}

func (s *Service) serveAgent(w http.ResponseWriter, r *http.Request, next http.Handler, admin *AdminPrincipal, routes *AgentRoutes, path, route string, matched []string) {
	store := admin.Stores[0].StoreID // resolving an agent guarantees exactly one
	audit := agentAudit{Method: r.Method, Path: path, Route: route}
	if len(matched) == 0 {
		matched = []string{route}
	}
	for _, template := range matched { // a denied template wins over an allowed twin
		if audit.Group = routes.AgentDenied(r.Method, template, path); audit.Group != "" {
			break
		}
	}
	if audit.Group != "" {
		if _, err := s.agents.record(r.Context(), store, admin, "denied", audit); err != nil {
			s.fail(w, r, err)
			return
		}
		refuse(w, r, http.StatusForbidden, "AGENT_NOT_ALLOWED", denyMessage(audit.Group))
		return
	}
	if !mutating(r.Method) {
		next.ServeHTTP(w, r)
		return
	}
	id, err := s.agents.record(r.Context(), store, admin, "request", audit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rec := &statusRecorder{ResponseWriter: w}
	finished := false
	defer func() {
		if audit.Status = rec.status; !finished {
			audit.Status = http.StatusInternalServerError
		} else if audit.Status == 0 {
			audit.Status = http.StatusOK
		}
		// Best effort: the attribution row exists already. The client may be gone by now, so its context is not used.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer cancel()
		if err := s.agents.finish(ctx, store, id, audit); err != nil {
			s.log.Warn("agent request audit row has no status", "err", err, "auditId", id)
		}
	}()
	next.ServeHTTP(rec, r)
	finished = true
}

// agentLog writes the audit rows of agent requests.
type agentLog interface {
	record(ctx context.Context, store string, admin *AdminPrincipal, action string, data agentAudit) (id string, err error)
	finish(ctx context.Context, store, id string, data agentAudit) error
}

type dbAgentLog struct{ db Database }

func (l dbAgentLog) record(ctx context.Context, store string, admin *AdminPrincipal, action string, data agentAudit) (id string, err error) {
	b, err := json.Marshal(data)
	if err != nil {
		return "", err
	}
	err = l.db.WithStore(ctx, store, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "INSERT INTO audit_log (store_id, actor, entity, entity_id, action, data) VALUES ($1, $2, 'agent', $3, $4, $5::jsonb) RETURNING id::text",
			store, admin.Email, admin.ID, action, string(b)).Scan(&id)
	})
	return id, err
}

func (l dbAgentLog) finish(ctx context.Context, store, id string, data agentAudit) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return l.db.WithStore(ctx, store, func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, "UPDATE audit_log SET data = $1::jsonb WHERE id = $2 AND store_id = $3", string(b), id, store)
		return err
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (w *statusRecorder) WriteHeader(status int) {
	if w.status == 0 && status >= 200 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusRecorder) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusRecorder) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }

// AdminOnlyInProduction guards the published API contract, which lists the admin routes.
func (s *Service) AdminOnlyInProduction(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.Production {
			admin, err := s.resolveRequest(r)
			if err != nil {
				s.fail(w, r, err)
				return
			}
			if admin == nil {
				refuse(w, r, http.StatusUnauthorized, "NOT_AUTHENTICATED", "not authenticated")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

var loopbackPeer = regexp.MustCompile(`(?i)^(127\.\d+\.\d+\.\d+|::1|::ffff:127\.\d+\.\d+\.\d+)$`)
var forwardingHeaders = []string{"Forwarded", "X-Forwarded-For", "X-Real-Ip", "Cf-Connecting-Ip", "True-Client-Ip"}

// MetricsAccess guards the operator metrics (METRICS_ACCESS). "loopback" admits only a direct local peer: a request
// relayed by a proxy on this host carries a forwarding header. Anything not admitted looks like a missing route, except
// that "admin" answers 401.
func (s *Service) MetricsAccess(mode string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch mode {
			case "loopback":
				host, _, _ := net.SplitHostPort(r.RemoteAddr)
				relayed := slices.ContainsFunc(forwardingHeaders, func(h string) bool { _, ok := r.Header[h]; return ok })
				if loopbackPeer.MatchString(host) && !relayed {
					next.ServeHTTP(w, r)
					return
				}
			case "admin":
				admin, err := s.resolveRequest(r)
				if err != nil {
					s.fail(w, r, err)
					return
				}
				if admin != nil {
					next.ServeHTTP(w, r)
					return
				}
				refuse(w, r, http.StatusUnauthorized, "NOT_AUTHENTICATED", "not authenticated")
				return
			}
			refuse(w, r, http.StatusNotFound, "NOT_FOUND", "not found")
		})
	}
}
