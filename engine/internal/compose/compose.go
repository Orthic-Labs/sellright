// Package compose builds the engine from its parts: one database, one lock order, one settlement, and the routes that are
// ported. Nothing here decides anything about commerce; it only says who gets what.
package compose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account"
	"github.com/Orthic-Labs/sellright/engine/internal/adminsystem"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	"github.com/Orthic-Labs/sellright/engine/internal/cart"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog"
	"github.com/Orthic-Labs/sellright/engine/internal/checkout"
	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/content"
	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/delivery"
	letters "github.com/Orthic-Labs/sellright/engine/internal/delivery/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/disputes"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/nmi"
	sezzlegate "github.com/Orthic-Labs/sellright/engine/internal/gateway/sezzle"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jobs"
	"github.com/Orthic-Labs/sellright/engine/internal/licensing"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/manifest"
	"github.com/Orthic-Labs/sellright/engine/internal/migrations"
	"github.com/Orthic-Labs/sellright/engine/internal/orderedit"
	"github.com/Orthic-Labs/sellright/engine/internal/orders"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/payments"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/releases"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/server"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/sezzle"
	"github.com/Orthic-Labs/sellright/engine/internal/shopper"
	"github.com/Orthic-Labs/sellright/engine/internal/storekeys"
	"github.com/Orthic-Labs/sellright/engine/internal/storekit"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/subscriptions"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/webhooks"
)

// Extensions is where a private build adds its own rules. This repository registers none: the zero value is the public
// engine, whose policy allows every payment. A private module has its own main package that fills this in and calls New.
type Extensions struct {
	// Payment policies are asked after the default one, in this order.
	Payment []policy.Policy
	// Licensing are a deployment's app and device rules.
	Licensing licensing.Rules
	// Formats are signed token versions besides the frozen v:2.
	Formats []licensing.Format
	// StoreKit makes the per-app purchase policies. They may use the licence service.
	StoreKit func(*licensing.Service) ([]storekit.Policy, error)
	// Invoices knows the subscription invoices of an earlier platform; nil: there are none.
	Invoices settlement.InvoiceHistory
	// Agents reviews the private routes for agent tokens.
	Agents []auth.PluginAgentPolicy
	// Releases are a deployment's rules for publishing app releases.
	Releases []releases.Policy
	// Mount makes a deployment's own routes, middleware and jobs from the built parts.
	Mount func(context.Context, Parts) (Mounted, error)
	// Tracks are a deployment's own migration journals. Serving starts only when each is current.
	Tracks []migrations.Track
	// Reports describes the deployment in build-info and effective-config.
	Reports adminsystem.Composition
	// Verifier checks App Store signatures; nil verifies against Apple's roots. Only a test build sets another.
	Verifier *storekit.Verifier
}

// App is a built engine.
type App struct {
	Server  *server.Server
	trigger *manifest.Trigger
	stop    context.CancelFunc
	base    context.Context
	build   *build
	wake    *jobs.Waker
	worker  *Worker
	heard   sync.WaitGroup
	inner   sync.Once
	handled http.Handler
}

func (a *App) passes() (active, overdue int64) {
	if a.worker == nil {
		return 0, 0
	}
	return a.worker.Scheduler.Gauges()
}

// StoreChanged forgets a store's cached settings here and in every other process.
func (a *App) StoreChanged(slug string) { a.build.storeChanged(slug) }

func (a *App) changed() {
	if a.worker != nil {
		a.worker.waker.Wake()
		return
	}
	a.wake.Wake()
}

// Start does what comes before the first request, and begins to listen for what other processes say.
func (a *App) Start(ctx context.Context) error {
	if err := a.build.startup(ctx); err != nil {
		return err
	}
	var w *jobs.Waker
	if a.worker != nil {
		w = a.worker.waker
	}
	a.heard.Go(func() { a.build.listen(a.base, w) })
	return nil
}

// Close ends background work: publications of the catalogue that requests started. Call it after the last request has
// finished and before the database closes. What it cuts off is marked in the database, and the next drain publishes it.
func (a *App) Close(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		for _, end := range a.build.closers {
			end(ctx)
		}
		a.wake.Wait()
		a.trigger.Wait()
		a.build.edge.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	a.stop()
	<-done
	a.heard.Wait()
}

// testProvider is the variable the sandbox names its fake payment provider with. It is read under NODE_ENV=test only, and
// the clients accept nothing but a loopback address from it.
const testProvider = "HARNESS_FAKE_PROVIDER"

// build carries the parts while they are put together.
type build struct {
	cfg config.Config
	log *slog.Logger
	db  *tenancy.DB
	ext Extensions

	mail     effects.Config
	key      secrets.Key
	locker   *locks.Locker
	policies *policy.Registry
	host     *policy.Host
	stores   *stores.Resolver
	storeFor func(*http.Request) (*stores.Store, error)
	sessions *auth.Service
	limiter  *ratelimit.Limiter
	gate     *auth.PasswordGate // the one bound on password checks, for every route of the process
	clientIP func(*http.Request) string
	credits  *credit.Service
	points   *loyalty.Service
	holds    *reservation.Service
	settle   *settlement.Service
	accounts *gateway.Accounts
	stripes  *stripe.Service
	licences *licensing.Service
	pay      *payments.Service
	hosted   *sezzle.Service
	stocked  func(slug string)
	trigger  *manifest.Trigger
	edge     *cache.Service
	mailer   *delivery.Mailer
	carts    *cart.Service
	contact  *shopper.Service
	edits    *orderedit.Service
	http     *http.Client

	backOffice

	routes map[string]server.Handler

	// closers end work that routes left running after their answer; each returns within its context.
	closers []func(context.Context)
	// scheduled lists the worker's jobs for the configuration report; nil where none runs.
	scheduled func() []string
	verifier  *storekit.Verifier
	// plugged is what the private build mounted.
	plugged Mounted
}

func (b *build) add(routes map[string]server.Handler) error {
	for pattern, h := range routes {
		if _, taken := b.routes[pattern]; taken {
			return fmt.Errorf("compose: %s is mounted twice", pattern)
		}
		b.routes[pattern] = h
	}
	return nil
}

// New builds the engine on an open database. ctx ends with the process, not with a request.
func New(ctx context.Context, cfg config.Config, db *tenancy.DB, log *slog.Logger, ext Extensions) (*App, error) {
	if cfg.JobsEnabled {
		return nil, errors.New("JOBS_ENABLED: serve runs no jobs; set it to 0 here and start a worker beside it")
	}
	return assemble(ctx, cfg, db, log, ext, nil)
}

// assemble builds the parts in the order they need each other. jobs, when there is a worker, comes after all of them.
func assemble(ctx context.Context, cfg config.Config, db *tenancy.DB, log *slog.Logger, ext Extensions, worker func(*build) error) (*App, error) {
	b := &build{cfg: cfg, log: log, db: db, ext: ext, gate: auth.NewPasswordGate(), routes: map[string]server.Handler{}, http: &http.Client{Timeout: 10 * time.Second}}
	base, stop := context.WithCancel(tenancy.JobScope(ctx))
	app := &App{stop: stop, build: b, base: base}
	steps := []func() error{
		func() error { return b.verifyTracks(ctx) },
		b.settings,
		func() (err error) { b.trigger, err = b.publishing(base); return err },
		b.ledger, b.shop, b.money, b.people, b.apps, b.staff, b.identity,
		func() error { return b.mount(base, app) },
	}
	if worker != nil {
		steps = append(steps, func() error { return worker(b) })
	}
	for _, step := range steps {
		if err := step(); err != nil {
			stop()
			return nil, err
		}
	}
	app.trigger = b.trigger
	var err error
	if app.Server, err = server.New(server.Deps{Config: cfg, Log: log, DB: db, Stores: b.stores, Auth: b.sessions, Agents: ext.Agents, Published: content.PublishGate(b.storeFor), Handlers: b.routes,
		Extra: b.plugged.Routes, Surface: b.plugged.Surface,
		Uploads: b.uploads, Jobs: app.passes, Changed: app.changed}); err != nil {
		stop()
		return nil, err
	}
	// Mail that a request queued goes out now, not at the next minute. A process without a worker tells the one that has it.
	app.wake = jobs.NewWaker(func() error { return b.notify(base, jobs.WakeChannel, "") }, func(err error) { log.Error("email wake notify failed; 60 s poll will deliver", "err", err) })
	return app, nil
}

// text reads an optional setting.
func (b *build) text(name string) string { v, _ := b.cfg.Lookup(name); return v }

// settings reads what several parts share. An error names the setting and never its value.
func (b *build) settings() error {
	devices := map[string]effects.DevicePolicy{}
	for app, p := range b.ext.Licensing.Devices {
		devices[app] = effects.DevicePolicy{Marker: p.Marker, PooledSeats: p.PooledSeats}
	}
	b.mail = effects.Config{StorefrontURL: b.cfg.StorefrontURL, SMTPFrom: b.cfg.MailFrom, FromByApp: b.text("EMAIL_FROM_BY_APP"), NameByApp: b.text("EMAIL_NAME_BY_APP"),
		StorefrontBy: b.text("STOREFRONT_URL_BY_APP"), AdminSessionIdleHours: b.cfg.AdminIdleHours, DevicePolicies: devices}
	var err error
	if b.key, err = secrets.ParseKey(b.cfg.MasterKey); err != nil && !errors.Is(err, secrets.ErrNoMasterKey) {
		return fmt.Errorf("SELLRIGHT_MASTER_KEY: %w", err)
	}
	// As the TypeScript engine: a broken value does not stop the start, and only what needs a configured account fails
	// (gateway.Accounts validates on use). The value holds secrets and is never logged.
	if _, err := gateway.ParseAccounts(b.cfg.GatewayAccounts); err != nil {
		b.log.Warn("GATEWAY_ACCOUNTS_JSON is not valid: the NMI and Sezzle accounts of the server configuration cannot be used")
	}
	b.stores = stores.NewResolver(b.db, b.cfg.Production(), b.cfg.DevDefaultStoreSlug, b.cfg.HostStripPrefixes)
	b.storeFor = server.StoreFor(b.stores)
	sessions, err := auth.ConfigFromLookup(b.cfg.Lookup)
	if err != nil {
		return err
	}
	b.sessions = auth.New(sessions, b.db, b.log)
	limits, err := ratelimit.ConfigFromLookup(b.cfg.Lookup)
	if err != nil {
		return err
	}
	b.limiter, b.clientIP = ratelimit.New(limits, b.db), limits.ClientIP
	hooks, _ := b.hooks()
	if b.text("SMTP_HOST") != "" { // the sandbox names its relay itself
		hooks = delivery.Hooks{}
	}
	b.mailer, err = delivery.NewMailer(delivery.MailConfigFromLookup(b.cfg.Lookup, b.cfg.MailFrom), b.db, b.key, b.log, hooks)
	return err
}

// publishing announces stock changes in the published catalogue, at once and only after their commit.
func (b *build) publishing(base context.Context) (*manifest.Trigger, error) {
	var err error
	if b.edge, err = cache.New(base, b.db, cache.ConfigFromLookup(b.cfg.Lookup), b.log, cache.Options{Key: b.key, Contain: b.contained}); err != nil {
		return nil, err
	}
	pub := &manifest.Publisher{DB: b.db, Stores: b.stores, Now: time.Now, Purge: b.edge}
	t, err := manifest.NewTrigger(base, pub, b.lease(), manifest.Config{Enabled: b.cfg.ManifestEnabled, Dir: b.cfg.CatalogDir, StoreSlug: b.cfg.StoreSlug}, b.log)
	if err != nil {
		return nil, err
	}
	b.stocked = func(slug string) { t.StockChanged(slug) }
	return t, nil
}

// ledger builds what every movement of money, points and holds goes through. There is one of each: a second locker or a
// second settlement would not know the first one's plan.
func (b *build) ledger() (err error) {
	if b.policies, err = policy.NewRegistry(append([]policy.Policy{policy.Default()}, b.ext.Payment...)...); err != nil {
		return err
	}
	signer, err := b.signer()
	if err != nil {
		return err
	}
	settings, err := licensing.ConfigFromLookup(b.cfg.Lookup)
	if err != nil {
		return err
	}
	if b.licences, err = licensing.New(settings, licensing.Deps{DB: b.db, Stores: b.stores, StoreFor: b.storeFor, Auth: b.sessions, Limiter: b.limiter, ClientIP: b.clientIP, Signer: signer,
		Rules: b.ext.Licensing, Turnstile: licensing.Turnstile{Secret: b.text("TURNSTILE_SECRET_KEY"), Disabled: b.text("TURNSTILE_DISABLED") == "true", Production: b.cfg.Production(), Client: b.http, Keys: storekeys.Reader{DB: b.db, Key: b.key}},
		Mail: b.mail, Log: b.log, SendTrial: func(ctx context.Context, storeID string, m effects.Email) error {
			return b.mailer.Send(ctx, storeID, delivery.Mail{To: m.Recipient, From: m.From, Subject: m.Message.Subject, Text: m.Message.Text, HTML: m.Message.HTML})
		}}); err != nil {
		return err
	}
	purchases, err := b.purchasePolicies()
	if err != nil {
		return err
	}
	b.locker = locks.New(b.db, append(b.policies.LockPlans(), purchases.LockPlans()...)...)
	b.credits = credit.New(b.locker, b.log)
	if b.holds, err = reservation.New(b.db, b.locker, b.credits.ReleaseCancelledOrder, b.log, b.policies.Projections()...); err != nil {
		return err
	}
	if b.host, err = policy.NewHost(b.policies, b.locker, b.holds); err != nil {
		return err
	}
	fx, err := effects.New(b.mail)
	if err != nil {
		return err
	}
	b.points = loyalty.New(b.locker, b.letters().Points)
	// Edits come first: settlement, refunds and payments ask about a staged edit, and it asks them back once they exist.
	if b.edits, err = orderedit.New(orderedit.Deps{DB: b.db, Locker: b.locker, Policies: b.host, Credit: b.credits, Loyalty: b.points, Mail: b.letters(), Auth: b.sessions, StockChanged: b.stocked, Log: b.log}); err != nil {
		return err
	}
	b.settle, err = settlement.New(settlement.Deps{DB: b.db, Locker: b.locker, Reservations: b.holds, Policies: b.host, Effects: fx, Credit: checkout.SettledCredit{Service: b.credits},
		Rewards: checkout.SettledRewards{Service: b.points}, Edits: b.edits, History: b.ext.Invoices, Log: b.log, StrictLockOrder: b.cfg.Env == "test"})
	if err != nil {
		return err
	}
	return b.purchases(purchases)
}

// letters renders the mails of no other package.
func (b *build) letters() *letters.Mailer { return letters.New(b.mail) }

// money mounts payments and everything that follows from one.
func (b *build) money() error {
	b.accounts = gateway.NewAccounts(b.db, b.key, b.cfg.GatewayAccounts)
	endpoint := gateway.TestEndpoint{Env: b.cfg.Env}
	if b.cfg.Env == "test" {
		endpoint.BaseURL = b.text(testProvider)
	}
	creds := stripe.CredsFromEnv(b.cfg.Lookup)
	var err error
	if b.stripes, err = stripe.New(b.db, b.key, creds, endpoint); err != nil {
		return err
	}
	nmis, err := nmi.New(b.log, endpoint)
	if err != nil {
		return err
	}
	sezzles, err := sezzlegate.New(endpoint)
	if err != nil {
		return err
	}
	providers, err := gateway.NewRegistry(b.stripes, nmis, sezzles)
	if err != nil {
		return err
	}
	mails := mail.New(b.mail)
	back, err := refunds.New(refunds.Deps{DB: b.db, Locker: b.locker, Accounts: b.accounts, Providers: providers, Reservations: b.holds, Settlement: b.settle, Loyalty: b.points, Mail: mails,
		Edits: b.edits, Auth: b.sessions, Log: b.log, StockChanged: b.stocked})
	if err != nil {
		return err
	}
	if b.pay, err = payments.New(payments.Deps{DB: b.db, Locker: b.locker, Policies: b.host, Reservations: b.holds, Settlement: b.settle, Refunds: back, Accounts: b.accounts, Stripe: b.stripes,
		Endpoint: endpoint, NMI: nmis, Mail: mails, Edits: b.edits, Auth: b.sessions, Limiter: b.limiter, ClientIP: b.clientIP, StoreFor: b.storeFor, Log: b.log, StockChanged: b.stocked,
		IntentDeadline: b.cfg.IntentDeadline}); err != nil {
		return err
	}
	disputed, err := disputes.New(disputes.Deps{DB: b.db, Locker: b.locker, Accounts: b.accounts, Settlement: b.settle, Reservations: b.holds, Loyalty: b.points, Mail: mails, Auth: b.sessions, Log: b.log,
		StockChanged: b.stocked})
	if err != nil {
		return err
	}
	if b.hosted, err = sezzle.New(sezzle.Deps{DB: b.db, Locker: b.locker, Policies: b.host, Accounts: b.accounts, Client: sezzles, Payments: b.pay, Refunds: back, Reservations: b.holds, Settlement: b.settle,
		Disputes: disputed, Mail: mails, Log: b.log, StockChanged: b.stocked}); err != nil {
		return err
	}
	cycles, err := subscriptions.NewEvents(b.settle, b.locker)
	if err != nil {
		return err
	}
	events, err := webhooks.New(webhooks.Deps{DB: b.db, Locker: b.locker, Stripe: b.stripes, Env: creds, Payments: b.pay, Refunds: back, Disputes: disputed, Settlement: b.settle, Reservations: b.holds,
		Mail: mails, Limiter: b.limiter, ClientIP: b.clientIP, Subscriptions: cycles, Log: b.log, StockChanged: b.stocked})
	if err != nil {
		return err
	}
	billing, err := subscriptions.New(subscriptions.Deps{DB: b.db, StoreFor: b.storeFor, Auth: b.sessions, Stripe: b.stripes, Limiter: b.limiter, ClientIP: b.clientIP, StorefrontURL: b.cfg.StorefrontURL, Log: b.log})
	if err != nil {
		return err
	}
	if err := b.edits.Link(orderedit.Links{Settlement: b.settle, Refunds: back, RetireIntents: b.pay.CancelIntents}); err != nil {
		return err
	}
	edits := b.edits
	if err := b.add(map[string]server.Handler{
		"POST /v1/shop/orders/{code}/pay":                                          b.pay.Pay,
		"POST /v1/shop/orders/{code}/payment-intent":                               b.pay.CreateIntent,
		"POST /v1/shop/orders/{code}/payment/refresh":                              b.pay.Refresh,
		"POST /v1/shop/orders/{code}/gateway-payment":                              b.pay.StartGatewayPayment,
		"POST /v1/shop/orders/{code}/gateway-payment/{attempt}/verify":             b.pay.VerifyGatewayPayment,
		"GET /v1/admin/payment-archives":                                           b.pay.Archives,
		"GET /v1/admin/payment-reconciliation":                                     b.pay.Reconciliation,
		"POST /v1/admin/payment-reconciliation/reservations/{id}/override-release": b.pay.OverrideRelease,
		"POST /v1/admin/payment-reconciliation/effects/{id}/approve-issuance":      b.pay.ApproveIssuance,
		"POST /v1/admin/payment-reconciliation/effects/{id}/retry":                 b.pay.RetryEffect,
		"POST /v1/admin/payment-reconciliation/{id}/verify":                        b.pay.VerifyAttempt,
		"POST /v1/admin/payment-reconciliation/events/{id}/retry":                  b.pay.RetryEvent,
		"POST /v1/admin/payment-reconciliation/orders/{code}/stripe-reconcile":     b.pay.ReconcileStripe,
		"POST /v1/admin/orders/{code}/refund":                                      back.RefundOrder,
		"POST /v1/admin/orders/{code}/returns":                                     back.OpenReturn,
		"GET /v1/admin/returns":                                                    back.ListReturns,
		"POST /v1/admin/returns/{id}/approve":                                      back.ApproveReturn,
		"POST /v1/admin/returns/{id}/reject":                                       back.RejectReturn,
		"GET /v1/admin/disputes":                                                   disputed.List,
		"POST /v1/webhooks/nmi/{storeId}/{accountId}":                              disputed.NMIWebhook,
		"POST /v1/webhooks/sezzle/{storeId}/{accountId}":                           b.hosted.Webhook,
		"POST /v1/webhooks/stripe":                                                 events.StripeWebhook,
		"POST /v1/shop/subscribe":                                                  b.whileSelling(billing.Subscribe),
		"POST /v1/shop/account/billing-portal":                                     billing.BillingPortal,
		"GET /v1/admin/subscriptions":                                              billing.List,
		"GET /v1/admin/orders/{code}/edit/context":                                 edits.Context,
		"GET /v1/admin/orders/{code}/edit/variants":                                edits.Variants,
		"POST /v1/admin/orders/{code}/edit/preview":                                edits.PreviewEdit,
		"PUT /v1/admin/orders/{code}/address":                                      edits.PutAddress,
		"POST /v1/admin/orders/{code}/edit/commit":                                 edits.CommitEdit,
		"POST /v1/admin/orders/{code}/edit/{editId}/refund":                        edits.RetryEditRefund,
	}); err != nil {
		return err
	}
	return b.purchase()
}

// lifecycle is how long carts live unless their store says otherwise.
func (b *build) lifecycle() cart.Lifecycle {
	retention := float64(b.cfg.CartRetentionDays)
	return cart.Lifecycle{AbandonAfterHours: float64(b.cfg.CartAbandonHours), TTLDays: float64(b.cfg.CartTTLDays), RetentionDays: &retention}
}

// purchase mounts the way from a cart to a placed order. It comes after payments: reopening a cart and reading an unpaid
// order both ask Stripe first.
func (b *build) purchase() error {
	carts, err := cart.New(cart.Deps{DB: b.db, StoreFor: b.storeFor, Auth: b.sessions, Limiter: b.limiter, ClientIP: b.clientIP, Locker: b.locker, Loyalty: b.points, Reservations: b.holds, Stripe: b.pay,
		Lifecycle: b.lifecycle(), StockChanged: b.stocked})
	if err != nil {
		return err
	}
	b.carts = carts
	placing, err := checkout.New(checkout.Deps{DB: b.db, StoreFor: b.storeFor, Auth: b.sessions, Limiter: b.limiter, ClientIP: b.clientIP, Cart: carts, Locker: b.locker, Policies: b.host, Credit: b.credits,
		Loyalty: b.points, Settlement: b.settle, StockChanged: b.stocked})
	if err != nil {
		return err
	}
	placed, err := orders.New(orders.Deps{DB: b.db, StoreFor: b.storeFor, Auth: b.sessions, Claim: b.pay.ClaimReconcileSlot, Log: b.log,
		Reconcile: func(ctx context.Context, storeID, orderID string) error {
			_, err := b.pay.ReconcileOrder(ctx, storeID, payments.OrderRef{ID: orderID}, "shopper:order-read", false)
			return err
		}})
	if err != nil {
		return err
	}
	return b.add(map[string]server.Handler{
		"POST /v1/shop/cart":                       b.whileSelling(carts.Create),
		"POST /v1/shop/cart/estimate":              b.whileSelling(carts.Estimate),
		"POST /v1/shop/cart/legacy-migration":      b.whileSelling(carts.MigrateLegacy),
		"GET /v1/shop/cart/{token}":                carts.Get,
		"PATCH /v1/shop/cart/{token}":              carts.Identify,
		"PATCH /v1/shop/cart/{token}/lines":        b.whileSelling(carts.UpdateLines),
		"POST /v1/shop/cart/{token}/express-quote": b.whileSelling(carts.ExpressQuote),
		"POST /v1/shop/cart/{token}/reopen":        b.whileSelling(carts.Reopen),
		"POST /v1/shop/cart/{token}/merge":         b.whileSelling(carts.Merge),
		"POST /v1/shop/checkout":                   b.whileSelling(placing.Checkout),
		"GET /v1/shop/cart/{token}/checkout":       placing.Recover,
		"GET /v1/shop/orders/{code}":               placed.Get,
		"GET /v1/shop/orders/{code}/state":         placed.GetState,
	})
}

// whileSelling refuses new carts and orders of a store that does not sell. Orders that exist are still shown, paid and refunded.
func (b *build) whileSelling(next server.Handler) server.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		if st, err := b.storeFor(r); err == nil && !content.Selling(st.Config) {
			return httpx.NewError(http.StatusForbidden, "NOT_SELLING", "This site does not sell anything")
		}
		return next(w, r)
	}
}

// shop mounts the public reads.
func (b *build) shop() error {
	goods, err := catalog.New(catalog.Deps{DB: b.db, StoreFor: b.storeFor, Limiter: b.limiter, ClientIP: b.clientIP, StorefrontURL: b.cfg.StorefrontURL})
	if err != nil {
		return err
	}
	return b.add(map[string]server.Handler{
		"GET /v1/shop/catalog/products":                goods.Products,
		"GET /v1/shop/catalog/products/{slug}":         goods.Product,
		"GET /v1/shop/catalog/products/{slug}/stock":   goods.Stock,
		"GET /v1/shop/catalog/products/{slug}/reviews": goods.Reviews,
		"GET /v1/shop/catalog/search":                  goods.Search,
		"GET /v1/shop/catalog/collections":             goods.Collections,
		"GET /v1/shop/collections/{slug}":              goods.Collection,
		"GET /v1/shop/galleries":                       goods.Galleries,
		"GET /v1/shop/galleries/{slug}":                goods.Gallery,
		"GET /v1/shop/shared-galleries/{key}":          goods.SharedGallery,
		"GET /v1/shop/currencies":                      goods.Currencies,
		"GET /v1/shop/feeds/{channel}":                 goods.Feed,
	})
}

// people mounts accounts, contact with the shop, and the store's own pages.
func (b *build) people() error {
	settings, err := account.ConfigFromLookup(b.cfg.Lookup, b.mail)
	if err != nil {
		return err
	}
	members, err := account.New(settings, account.Deps{DB: b.db, Keys: storekeys.Reader{DB: b.db, Key: b.key}, StoreFor: b.storeFor, Auth: b.sessions, Gate: b.gate, Limiter: b.limiter, ClientIP: b.clientIP, Locker: b.locker,
		Loyalty: b.points, HTTP: b.http, Log: b.log})
	if err != nil {
		return err
	}
	outside, err := outbound.New(outbound.Options{Env: b.cfg.Env, SelfIPs: b.cfg.OutboundSelfIPs})
	if err != nil {
		return err
	}
	contact, err := shopper.New(shopper.ConfigFromLookup(b.cfg.Lookup, b.mail), shopper.Deps{DB: b.db, Key: b.key, StoreFor: b.storeFor, StoreBySlug: b.stores.BySlug, Auth: b.sessions, Limiter: b.limiter,
		ClientIP: b.clientIP, HTTP: b.http, SheerID: outside, Log: b.log})
	if err != nil {
		return err
	}
	b.contact = contact
	pages, err := content.New(content.Deps{DB: b.db, StoreFor: b.storeFor, Stripe: b.stripes, Accounts: b.accounts,
		SignIn: content.SignIn{MagicLink: b.text("MAGIC_LINK_ENABLED") == "true", GoogleClientID: b.text("GOOGLE_CLIENT_ID"), Passkeys: b.cfg.Passkeys}})
	if err != nil {
		return err
	}
	for _, set := range []map[string]server.Handler{members.Routes(), contact.Routes(), {
		"GET /v1/shop/config":                         pages.Config,
		"GET /v1/shop/stripe-key":                     pages.StripeKey,
		"GET /v1/shop/identity":                       pages.Identity,
		"GET /v1/shop/blog":                           pages.Posts,
		"GET /v1/shop/blog/{slug}":                    pages.Post,
		"GET /v1/shop/shipping-methods":               pages.ShippingMethods,
		"GET /v1/shop/cache-version":                  pages.CacheVersion,
		"GET /v1/shop/seo/sitemap.xml":                pages.Sitemap,
		"GET /v1/shop/seo/sitemap-main.xml":           pages.SitemapMain,
		"GET /v1/shop/seo/sitemap-products.xml":       pages.SitemapProducts,
		"GET /v1/shop/seo/sitemap-collections.xml":    pages.SitemapCollections,
		"GET /v1/shop/seo/sitemap-galleries.xml":      pages.SitemapGalleries,
		"GET /v1/shop/seo/sitemap-blog.xml":           pages.SitemapBlog,
		"GET /v1/shop/seo/robots.txt":                 pages.Robots,
		"GET /v1/shop/seo/indexnow-key.txt":           pages.IndexNowKey,
		"GET /v1/shop/seo/jsonld/organization":        pages.OrganizationLD,
		"GET /v1/shop/seo/jsonld/products/{slug}":     pages.ProductLD,
		"GET /v1/shop/subscriber/confirm/{token}":     pages.ConfirmPage,
		"GET /v1/shop/subscriber/unsubscribe/{token}": pages.UnsubscribePage,
		"GET /v1/shop/restock-request/cancel/{token}": pages.RestockCancelPage,
	}} {
		if err := b.add(set); err != nil {
			return err
		}
	}
	return nil
}

// apps mounts the licence routes.
func (b *build) apps() error {
	l := b.licences
	return b.add(map[string]server.Handler{
		"POST /v1/apps/{appKey}/licenses/activate":      l.ActivateForApp,
		"POST /api/licenses/trial":                      l.StartTrial,
		"POST /v1/licenses/trial":                       l.StartTrial,
		"POST /api/licenses/activate":                   l.ActivateLicense,
		"POST /v1/licenses/activate":                    l.ActivateLicense,
		"POST /api/licenses/refresh":                    l.RefreshLicense,
		"POST /v1/licenses/refresh":                     l.RefreshLicense,
		"POST /api/licenses/deactivate":                 l.DeactivateLicense,
		"POST /v1/licenses/deactivate":                  l.DeactivateLicense,
		"GET /releases/latest.json":                     l.LatestRelease,
		"GET /v1/apps/{appKey}/updates/latest":          l.LatestUpdate,
		"GET /v1/apps/{appKey}/downloads/{artifactKey}": l.Download,
		"GET /v1/dl/{artifactKey}":                      l.File,
		"GET /v1/admin/apps/releases":                   l.ListReleases,
		"GET /v1/admin/licenses":                        l.ListLicenses,
		"POST /v1/admin/licenses":                       l.MintLicense,
		"POST /v1/admin/licenses/{id}/key":              l.RevealLicenseKey,
		"GET /v1/admin/licenses/entitlement-inventory":  l.TokenInventory,
	})
}

func (b *build) purchasePolicies() (*storekit.Registry, error) {
	var own []storekit.Policy
	if b.ext.StoreKit != nil {
		var err error
		if own, err = b.ext.StoreKit(b.licences); err != nil {
			return nil, err
		}
	}
	return storekit.NewRegistry(b.licences, own...)
}

func (b *build) purchases(rules *storekit.Registry) error {
	if b.verifier = b.ext.Verifier; b.verifier == nil {
		roots, err := storekit.AppleRoots()
		if err != nil {
			return err
		}
		b.verifier = &storekit.Verifier{Roots: roots, Online: b.cfg.StoreKitOnline, Client: b.http}
	}
	s, err := storekit.New(storekit.Deps{DB: b.db, Locker: b.locker, Policies: rules, Verifier: b.verifier, StoreFor: b.storeFor,
		Auth: b.sessions, Limiter: b.limiter, ClientIP: b.clientIP, Log: b.log, AllowSandbox: b.cfg.StoreKitSandbox})
	if err != nil {
		return err
	}
	return b.add(map[string]server.Handler{"POST /v1/webhooks/apple/storekit": s.Webhook, "POST /v1/shop/pro/link-storekit": s.LinkPurchase})
}

// signer reads the licence signing key. Without one, licences are activated but no signed token is issued.
func (b *build) signer() (*licensing.Signer, error) {
	s, err := licensing.NewSigner(licensing.KeyFromEnv(b.cfg.Lookup), b.cfg.EntitlementSeconds, b.ext.Formats...)
	if err != nil {
		return nil, fmt.Errorf("the licence signing key: %w", err)
	}
	return s, nil
}
