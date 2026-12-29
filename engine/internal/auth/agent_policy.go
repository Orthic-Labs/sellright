package auth

import (
	"fmt"
	"strings"
)

// DenyGroup names why an agent may not call a route.
type DenyGroup string

const (
	DenyDelete            DenyGroup = "delete"
	DenyIrreversibleOrder DenyGroup = "irreversible_order"
	DenyMoneyOut          DenyGroup = "money_out"
	DenySettlement        DenyGroup = "settlement"
	DenyCredit            DenyGroup = "credit"
	DenyEntitlement       DenyGroup = "entitlement"
	DenyRelease           DenyGroup = "release"
	DenyIdentity          DenyGroup = "identity"
	DenyCredentials       DenyGroup = "credentials"
	DenySystem            DenyGroup = "system"
	DenyPlugin            DenyGroup = "plugin"
)

// denyMessage is what the agent is told.
func denyMessage(g DenyGroup) string {
	switch g {
	case DenyDelete:
		return "agents cannot delete — disable or trash instead; deletion needs a human"
	case DenyIrreversibleOrder:
		return "agents cannot cancel or purge orders — trash is reversible, this is not"
	case DenyMoneyOut:
		return "agents cannot move money out of the store"
	case DenySettlement:
		return "agents cannot re-drive settlement or reconciliation"
	case DenyCredit:
		return "agents cannot issue or adjust customer credit — a human does that"
	case DenyEntitlement:
		return "agents cannot issue, revoke or release entitlements"
	case DenyRelease:
		return "agents cannot publish releases"
	case DenyPlugin:
		return "agents cannot call this plugin action — the plugin has not allowlisted it for agents"
	case DenyIdentity:
		return "agents cannot manage staff or agents"
	case DenyCredentials:
		return "agents cannot change credentials or payment/e-mail secrets"
	case DenySystem:
		return "agents cannot run system operations"
	}
	return "agents cannot perform this action"
}

// agentDeniedRoutes blocks agents whatever role or permission they hold. The owner's rule: an agent may do what can be
// undone; what cannot needs a human. Keys are "METHOD template" with :param segments. Every new DELETE route, and every
// route that moves money, credentials or identities, must be added here.
var agentDeniedRoutes = denyMap(map[DenyGroup][]string{
	// every hard delete
	DenyDelete: {
		"DELETE /v1/admin/assets/:id",
		"DELETE /v1/admin/blog/:id",
		"DELETE /v1/admin/collections/:id",
		"DELETE /v1/admin/collections/:id/products/:productId",
		"DELETE /v1/admin/collections/:id/assets/:assetId",
		"DELETE /v1/admin/collections/:id/link",
		"DELETE /v1/admin/devices/:token",
		"DELETE /v1/admin/discounts/:id",
		"DELETE /v1/admin/products/:id",
		"DELETE /v1/admin/products/:id/assets/:assetId",
		"DELETE /v1/admin/promotions/:id",
		"DELETE /v1/admin/reviews/:id",
		"DELETE /v1/admin/shipping-methods/:id",
		"DELETE /v1/admin/staff/:adminUserId",
		"DELETE /v1/admin/tax-zones/:id",
		"DELETE /v1/admin/variants/:id",
		"DELETE /v1/admin/webhooks/:id",
		"DELETE /v1/admin/agents/:adminUserId",
	},
	// cancel and purge are terminal; trash and restore are reversible and allowed
	DenyIrreversibleOrder: {
		"POST /v1/admin/orders/:code/cancel",
		"POST /v1/admin/orders/bulk-cancel",
		"POST /v1/admin/orders/bulk-purge",
	},
	// money leaving the store. POST /v1/admin/orders/:code/refund is not here: it refuses an agent unless the order was
	// paid in test mode alone. Approving a return requests its refund, rejecting one stays allowed
	DenyMoneyOut: {
		"POST /v1/admin/orders/:code/edit/:editId/refund",
		"POST /v1/admin/affiliates/:id/settle",
		"POST /v1/admin/returns/:id/approve",
	},
	// re-drives money and entitlement effects
	DenySettlement: {
		"POST /v1/admin/payment-reconciliation/:id/verify",
		"POST /v1/admin/payment-reconciliation/effects/:id/retry",
		"POST /v1/admin/payment-reconciliation/events/:id/retry",
		"POST /v1/admin/payment-reconciliation/orders/:code/stripe-reconcile",
	},
	// spendable credit out of thin air
	DenyCredit: {
		"POST /v1/admin/customers/:id/loyalty/adjust",
		"POST /v1/admin/loyalty/ledger/:id/reverse",
		"POST /v1/admin/account-credit/issue",
		"POST /v1/admin/account-credit/issue-batch",
		"POST /v1/admin/account-credit/:id/adjust",
		"POST /v1/admin/account-credit/:id/status",
		"POST /v1/admin/account-credit/:id/restore",
	},
	// licences, reservations, verifications
	DenyEntitlement: {
		"POST /v1/admin/licenses",
		"POST /v1/admin/licenses/:id/key",
		"POST /v1/admin/payment-reconciliation/reservations/:id/override-release",
		"POST /v1/admin/payment-reconciliation/effects/:id/approve-issuance",
		"POST /v1/admin/sheerid/revoke",
		"POST /v1/admin/customers/:id/verification/clear",
	},
	// publishing software to customers
	DenyRelease: {
		"POST /v1/admin/apps/releases",
	},
	// staff and agents are managed by humans
	DenyIdentity: {
		"POST /v1/admin/staff",
		"POST /v1/admin/staff/invites",
		"POST /v1/admin/staff/accept",
		"PATCH /v1/admin/staff/:adminUserId",
		"PUT /v1/admin/staff/:adminUserId/permissions",
		"POST /v1/admin/staff/:adminUserId/revoke-sessions",
		"POST /v1/admin/agents",
		"POST /v1/admin/agents/:adminUserId/rotate",
	},
	// second factors, passwords, provider and webhook secrets, the live/test payment switch
	DenyCredentials: {
		"POST /v1/admin/2fa/setup",
		"POST /v1/admin/2fa/enable",
		"POST /v1/admin/2fa/disable",
		"POST /v1/admin/step-up",
		"POST /v1/admin/passkeys/register/options",
		"POST /v1/admin/passkeys/register/verify",
		"DELETE /v1/admin/passkeys/:id",
		"PATCH /v1/admin/passkeys/:id",
		"POST /v1/admin/passkeys/review",
		"POST /v1/admin/step-up/passkey/options",
		"POST /v1/admin/step-up/passkey/verify",
		"POST /v1/admin/2fa/recovery-codes",
		"POST /v1/admin/password",
		"PATCH /v1/admin/settings/security",
		"POST /v1/admin/handoff/authorize",
		"PUT /v1/admin/payments/settings/:provider/:mode",
		"POST /v1/admin/payments/settings/:provider/:mode/verify",
		"POST /v1/admin/payments/settings/stripe/:mode/webhook",
		"POST /v1/admin/payments/settings/stripe/:mode/payment-method-domains",
		"PUT /v1/admin/email/settings",
		"PUT /v1/admin/storage/settings",
		"POST /v1/admin/storage/r2",
		"PUT /v1/admin/cloudflare/settings",
		"DELETE /v1/admin/cloudflare/settings",
		"POST /v1/admin/assets/:id/original-link",
		"PATCH /v1/admin/sheerid/config",
		"PATCH /v1/admin/marketing/config",
		"POST /v1/admin/settings/preview-token",
		"PATCH /v1/admin/settings/google",
		"PATCH /v1/admin/settings/apple",
		"PATCH /v1/admin/settings/payments/stripe-mode",
		"POST /v1/admin/webhooks",
		"PATCH /v1/admin/webhooks/:id",
	},
	// installation operations
	DenySystem: {
		"PATCH /v1/admin/system/checklist/offsite-backup-confirmed",
		"POST /v1/admin/system/canary",
	},
})

func denyMap(groups map[DenyGroup][]string) map[string]DenyGroup {
	m := map[string]DenyGroup{}
	for g, keys := range groups {
		for _, k := range keys {
			m[k] = g
		}
	}
	return m
}

// PluginAgentPolicy is what a plugin declares about its own admin routes.
type PluginAgentPolicy struct {
	Name  string
	Deny  map[string]DenyGroup
	Allow []string // mutations reviewed as reversible
}

// AgentRoutes tells engine routes from plugin routes. A plugin mutation nobody reviewed is denied to agents.
type AgentRoutes struct {
	builtin map[string]bool
	deny    map[string]DenyGroup
	allow   map[string]bool
}

// NewAgentRoutes takes the "METHOD template" of every engine route and the plugin policies. A plugin may not allow what
// the engine or another plugin denies.
func NewAgentRoutes(builtin []string, policies []PluginAgentPolicy) (*AgentRoutes, error) {
	a := &AgentRoutes{builtin: set(builtin...), deny: map[string]DenyGroup{}, allow: map[string]bool{}}
	for _, p := range policies {
		for k, g := range p.Deny {
			a.deny[k] = g
		}
	}
	for _, p := range policies {
		for _, k := range p.Allow {
			if agentDeniedRoutes[k] != "" || a.deny[k] != "" {
				return nil, fmt.Errorf("plugin %q allowlists %s for agents, but it is on the agent deny list", p.Name, k)
			}
			a.allow[k] = true
		}
	}
	return a, nil
}

// AgentDenied returns why an agent may not call the route, or "". Admin scope is decided by the request path, because a
// parameterized plugin template can also serve /v1/admin.
func (a *AgentRoutes) AgentDenied(method, template, requestPath string) DenyGroup {
	m := strings.ToUpper(method)
	if m == "GET" || m == "HEAD" || m == "OPTIONS" {
		return ""
	}
	key := m + " " + template
	if g := agentDeniedRoutes[key]; g != "" {
		return g
	}
	if g := a.deny[key]; g != "" {
		return g
	}
	if !a.builtin[key] && !a.allow[key] && adminPath(requestPath) {
		return DenyPlugin
	}
	return ""
}

func adminPath(p string) bool { return p == "/v1/admin" || strings.HasPrefix(p, "/v1/admin/") }
func shopPath(p string) bool  { return p == "/v1/shop" || strings.HasPrefix(p, "/v1/shop/") }
