package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

type Role string

const (
	RoleOwner    Role = "owner"
	RoleManager  Role = "manager"
	RoleStaff    Role = "staff"
	RoleReadOnly Role = "read_only"
)

type Kind string

const (
	KindHuman Kind = "human"
	KindAgent Kind = "agent" // an API-token identity
)

// StoreAccess is one store an admin may use, with the role and permissions held there.
type StoreAccess struct {
	StoreID         string
	Slug            string
	Name            string
	Currency        string
	TaxRate         int
	ShippingTaxable bool
	Role            Role
	Permissions     json.RawMessage // as stored; nil when null
	RequireTOTP     bool            // the store requires a second factor from its owners and managers
	SellsNothing    bool            // no products, cart or checkout
	Portfolio       bool            // a site of galleries, whether it sells or not
}

// AdminPrincipal is the admin or agent a request authenticated as.
type AdminPrincipal struct {
	ID         string
	Email      string
	Kind       Kind
	APIToken   bool    // authenticated directly with an agent token, not a session
	APITokenID *string // agents only
	// IsInstallationAdmin is install-wide authority. Owning a store, or every store, never implies it.
	IsInstallationAdmin bool
	// StepUpAt is when this session last re-verified the password; StepUpEpoch is the security epoch it did so under.
	StepUpAt      *time.Time
	StepUpEpoch   *int
	SecurityEpoch int
	Stores        []StoreAccess
	SessionID     string // empty for an agent token
	// SessionCreatedAt is nil for a session minted by a hub handoff: creating that one proved no credential.
	SessionCreatedAt *time.Time
	HandoffClientID  *string

	// Second-factor state; always false for agents.
	TOTPEnabled           bool
	PasskeyEnabled        bool
	PasskeyReviewRequired bool
	TOTPRequired          bool
}

type ctxKey int

const principalKey ctxKey = 1

// WithPrincipal stores the admin the agent guard resolved, so a request resolves its session once.
func WithPrincipal(ctx context.Context, p *AdminPrincipal) context.Context {
	return context.WithValue(ctx, principalKey, p)
}

// PrincipalFrom returns the stored admin, or nil.
func PrincipalFrom(ctx context.Context) *AdminPrincipal {
	p, _ := ctx.Value(principalKey).(*AdminPrincipal)
	return p
}

// ResolveAdminToken resolves a session or agent token. Nil means the credential is not valid.
func (s *Service) ResolveAdminToken(ctx context.Context, token string) (*AdminPrincipal, error) {
	if IsAgentToken(token) {
		return s.ResolveAgentByToken(ctx, token)
	}
	return s.ResolveAdmin(ctx, token)
}

// resolveRequest returns the admin of a request, nil without a valid credential.
func (s *Service) resolveRequest(r *http.Request) (*AdminPrincipal, error) {
	token := AdminToken(r)
	if token == "" {
		return nil, nil
	}
	return s.resolve(r.Context(), token)
}
