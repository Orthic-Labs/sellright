package auth

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
)

// A refusal without an explicit code gets the one derived from its message, as in the TypeScript engine; clients match
// on both.
func forbidden(format string, args ...any) error {
	return httpx.NewError(http.StatusForbidden, "", fmt.Sprintf(format, args...))
}

// RequireAdmin returns the admin of the request and the raw token. It reuses what the agent guard resolved.
func (s *Service) RequireAdmin(r *http.Request) (*AdminPrincipal, string, error) {
	token := AdminToken(r)
	if token == "" {
		return nil, "", httpx.NewError(http.StatusUnauthorized, "", "not authenticated")
	}
	admin := PrincipalFrom(r.Context())
	if admin == nil {
		var err error
		if admin, err = s.resolve(r.Context(), token); err != nil {
			return nil, "", err
		}
	}
	if admin == nil {
		return nil, "", httpx.NewError(http.StatusUnauthorized, "", "invalid or expired session")
	}
	return admin, token, nil
}

// RequireHuman guards the branches of an allowed route that the agent deny set cannot express.
func RequireHuman(a *AdminPrincipal) error {
	if a.Kind != KindHuman {
		return forbidden("agents cannot perform this action")
	}
	return nil
}

// RequireStore returns the store named by x-store-slug, or the first one without the header. An empty header names no
// store.
func RequireStore(a *AdminPrincipal, r *http.Request) (*StoreAccess, error) {
	slug, named := Header(r, "X-Store-Slug")
	if !named {
		if len(a.Stores) == 0 {
			return nil, forbidden("no access to store: (none)")
		}
		slug = a.Stores[0].Slug
	}
	for i := range a.Stores {
		if a.Stores[i].Slug == slug {
			return &a.Stores[i], nil
		}
	}
	return nil, forbidden("no access to store: %s", slug)
}

// RequireWrite refuses read_only and any role it does not know.
func RequireWrite(st *StoreAccess) error {
	switch st.Role {
	case RoleOwner, RoleManager, RoleStaff:
		return nil
	default:
		return forbidden("role '%s' is read-only", st.Role)
	}
}

// RequireManage admits owners and managers.
func RequireManage(st *StoreAccess) error {
	if !privileged(st.Role) {
		return forbidden("role '%s' cannot manage settings/staff", st.Role)
	}
	return nil
}

// RequireOwner is needed on top of RequireManage for anything that grants, holds or removes the owner role; otherwise a
// manager could promote themselves.
func RequireOwner(st *StoreAccess) error {
	if st.Role != RoleOwner {
		return forbidden("role '%s' cannot manage owner-level access", st.Role)
	}
	return nil
}

// RequireInstallationAdmin guards system operations. Owning a store never satisfies it.
func RequireInstallationAdmin(a *AdminPrincipal) error {
	if a.Kind != KindHuman || !a.IsInstallationAdmin {
		return forbidden("requires installation administrator")
	}
	return nil
}

// StepUpRequiredMessage is matched by the admin app to show its password prompt.
const StepUpRequiredMessage = "step_up_required"

// RequireStepUp needs a password re-check by this session within the last five minutes.
func (s *Service) RequireStepUp(a *AdminPrincipal) error { return requireStepUp(a, s.now()) }

func requireStepUp(a *AdminPrincipal, now time.Time) error {
	if a.Kind != KindHuman || a.StepUpAt == nil || millis(now)-millis(*a.StepUpAt) > stepUpWindowMS {
		return forbidden(StepUpRequiredMessage)
	}
	return nil
}

// RequireStepUpEpoch also needs the step-up to have been earned under the current security epoch, so one made before a
// credential change does not count. Every consumer of a step-up uses this one.
func (s *Service) RequireStepUpEpoch(a *AdminPrincipal) error {
	if err := s.RequireStepUp(a); err != nil {
		return err
	}
	if a.StepUpEpoch == nil || *a.StepUpEpoch != a.SecurityEpoch {
		return forbidden(StepUpRequiredMessage)
	}
	return nil
}

// HasPermission: owners and managers hold every permission; others need it granted as exactly true.
func HasPermission(st *StoreAccess, action string) bool {
	if privileged(st.Role) {
		return true
	}
	var granted map[string]json.RawMessage
	return json.Unmarshal(st.Permissions, &granted) == nil && string(granted[action]) == "true"
}

func RequirePermission(st *StoreAccess, action string) error {
	if !HasPermission(st, action) {
		return forbidden("role '%s' lacks the '%s' permission", st.Role, action)
	}
	return nil
}
