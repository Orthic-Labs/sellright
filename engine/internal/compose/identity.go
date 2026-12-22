package compose

import (
	"context"
	"net/http"
	"runtime"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/adminauth"
	"github.com/Orthic-Labs/sellright/engine/internal/adminauth/passkey"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/adminsystem"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/server"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/version"
)

const (
	effectiveConfigRoute = "GET /v1/admin/system/effective-config"
	hubTimeout           = 30 * time.Second // longer than the hub's own deadline of each call
)

// reports is the build identity. The effective-configuration projection is not ported: its route is left unserved.
type reports struct{ adminsystem.Build }

func (reports) EffectiveConfig(context.Context, *auth.StoreAccess) (any, error) {
	return nil, notYet("the effective configuration report")
}

func notYet(what string) error {
	return httpx.NewError(http.StatusNotImplemented, "NOT_IMPLEMENTED", what+" is not served by this engine yet")
}

// canaryMail: the four fixture mails are not ported, so a canary that asks for the e-mail channel is refused whole.
func canaryMail(context.Context, *tenancy.Tx, adminsystem.CanaryStore, string, string) (string, error) {
	return "", notYet("the e-mail canary")
}

// identity mounts who staff are and how they sign in, and the installation's own routes. It needs what every step before it
// built and nothing needs it.
func (b *build) identity() error {
	forget := func(slug string) { b.stores.Invalidate(slug, "") }
	gate := auth.NewPasswordGate() // one for these routes; accounts and settings each have their own
	accounts, err := adminauth.New(adminauth.Deps{DB: b.db, Auth: b.sessions, Cache: b.edge, StoreChanged: forget, Limiter: b.limiter, ClientIP: b.clientIP, StoreFor: b.storeFor,
		Mail: b.mailer, Letters: b.letters(), StorefrontURL: b.cfg.StorefrontURL, AdminURL: b.cfg.AdminPublicURL, PasskeysEnabled: b.cfg.Passkeys,
		HandoffIssuer: b.text("ADMIN_HANDOFF_ISSUER"), HandoffClients: b.text("ADMIN_HANDOFF_CLIENTS"), Gate: gate, Log: b.log})

	if err != nil {
		return err
	}
	keys, err := passkey.New(passkey.Deps{DB: b.db, Auth: b.sessions, Limiter: b.limiter, ClientIP: b.clientIP, PasskeysEnabled: b.cfg.Passkeys,
		AdminURL: b.cfg.AdminPublicURL, StorefrontURL: b.cfg.StorefrontURL, Gate: gate, Log: b.log})
	if err != nil {
		return err
	}
	hub, err := adminsystem.ParseHub(b.text("HUB_ORIGIN"), b.text("HUB_TARGETS"), b.text("HUB_VAULT_KEYS"), b.cfg.Production(),
		hubClient())
	if err != nil {
		return err
	}
	_, o := b.hooks()
	outside, err := outbound.New(o)
	if err != nil {
		return err
	}
	var kit *string
	if v, set := b.cfg.Lookup("RECOVERY_KIT_ID"); set {
		kit = &v
	}
	apns := b.text("APNS_DEFAULT_ENVIRONMENT")
	if apns == "" {
		apns = "production"
	}
	system, err := adminsystem.New(adminsystem.Deps{DB: b.db, Auth: b.sessions, Limiter: b.limiter, ClientIP: b.clientIP, Stripe: stripe.CredsFromEnv(b.cfg.Lookup), Accounts: b.accounts,
		SMTPHost: b.text("SMTP_HOST"), MasterKey: b.cfg.MasterKey, RecoveryKitID: kit, Hub: hub, PushEnabled: b.text("JOBS_PUSH_ENABLED") == "1", APNSDefault: apns,
		Reports: reports{adminsystem.Build{Root: ".", EngineVersion: version.Engine, Node: runtime.Version()}},
		Canary:  adminsystem.Canary{Outbound: outside, Email: canaryMail}, Gate: gate, Log: b.log},
		adminreq.Configs{DB: b.db, Cache: b.edge, Changed: forget, Log: b.log})
	if err != nil {
		return err
	}
	b.closers = append(b.closers, accounts.Close)
	installation := system.Routes()
	delete(installation, effectiveConfigRoute)
	for _, set := range []map[string]server.Handler{accounts.Routes(), keys.Routes(), installation} {
		if err := b.add(set); err != nil {
			return err
		}
	}
	return nil
}

// hubClient reaches the hub's targets. A redirect is returned as it came: following one could carry a saved account's bearer
// or a client secret to a destination no setting names.
func hubClient() *http.Client {
	return &http.Client{Timeout: hubTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
