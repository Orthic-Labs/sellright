package compose

import (
	"net/http"
	"runtime"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/adminauth"
	"github.com/Orthic-Labs/sellright/engine/internal/adminauth/passkey"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/adminsystem"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/releases"
	"github.com/Orthic-Labs/sellright/engine/internal/server"
	"github.com/Orthic-Labs/sellright/engine/internal/version"
)

const hubTimeout = 30 * time.Second // longer than the hub's own deadline of each call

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
	canaryMail, err := adminsystem.CanaryMail(b.mail)
	if err != nil {
		return err
	}
	var kit *string
	if v, set := b.cfg.Lookup("RECOVERY_KIT_ID"); set {
		kit = &v
	}
	started := time.Now()
	apns := b.text("APNS_DEFAULT_ENVIRONMENT")
	if apns == "" {
		apns = "production"
	}
	system, err := adminsystem.New(adminsystem.Deps{DB: b.db, Auth: b.sessions, Limiter: b.limiter, ClientIP: b.clientIP, Stripe: stripe.CredsFromEnv(b.cfg.Lookup), Accounts: b.accounts,
		SMTPHost: b.text("SMTP_HOST"), MasterKey: b.cfg.MasterKey, RecoveryKitID: kit, Hub: hub, PushEnabled: b.text("JOBS_PUSH_ENABLED") == "1", APNSDefault: apns,
		Reports: adminsystem.Running{Build: adminsystem.Build{Root: ".", EngineVersion: version.Engine, Node: runtime.Version()},
			DB: b.db, Config: b.cfg, StartedAt: &started, Port: &b.cfg.Port, Verified: true, JobNames: b.jobNames},
		Canary: adminsystem.Canary{Outbound: outside, Email: canaryMail}, Gate: gate, Log: b.log},
		adminreq.Configs{DB: b.db, Cache: b.edge, Changed: forget, Log: b.log})
	if err != nil {
		return err
	}
	publish, err := releases.New(releases.Deps{DB: b.db, Auth: b.sessions, Stores: b.stores.BySlug, Policies: b.ext.Releases})
	if err != nil {
		return err
	}
	b.closers = append(b.closers, accounts.Close)
	for _, set := range []map[string]server.Handler{accounts.Routes(), keys.Routes(), system.Routes(), publish.Routes()} {
		if err := b.add(set); err != nil {
			return err
		}
	}
	return nil
}

// jobNames are the scheduler's jobs, once the worker step has set them.
func (b *build) jobNames() []string {
	if b.scheduled == nil {
		return nil
	}
	return b.scheduled()
}

// hubClient reaches the hub's targets. A redirect is returned as it came: following one could carry a saved account's bearer
// or a client secret to a destination no setting names.
func hubClient() *http.Client {
	return &http.Client{Timeout: hubTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
