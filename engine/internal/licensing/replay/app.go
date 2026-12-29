// Package replay plays scenarios the TypeScript engine answered first (scripts/oracle/licensing-lib.vec.ts) against the
// licensing, StoreKit and subscription services, and compares answers, mails, Stripe calls and every stored row. Only
// tests use it.
package replay

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/checkout"
	"github.com/Orthic-Labs/sellright/engine/internal/contract"
	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/disputes"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/nmi"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/licensing"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/payments"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/storekit"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/subscriptions"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/webhooks"
)

// Options are the parts a test chooses.
type Options struct {
	DB            *tenancy.DB
	SigningKey    string // PEM
	Verifier      *storekit.Verifier
	WebhookSecret string
	Log           io.Writer // nil: discard
}

// App is one engine process.
type App struct {
	o       Options
	limiter *ratelimit.Limiter
	stripe  *httptest.Server
	handler http.Handler
	service *licensing.Service
	partner *partner // nil: this engine answers every step

	mu       sync.Mutex
	failMail bool
	store    string // the scenario's
	sent     int    // Stripe answers of this scenario
	effects  effectsSeen
}

type effectsSeen struct {
	Mails     []map[string]string `json:"mails"`
	Stripe    []map[string]any    `json:"stripe"`
	Turnstile []map[string]string `json:"turnstile"`
}

func (a *App) take() effectsSeen {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.effects
	a.effects = effectsSeen{}
	return e
}

func flat(v url.Values) map[string]string {
	out := map[string]string{}
	for k := range v {
		out[k] = v.Get(k)
	}
	return out
}

// RoundTrip stands for Cloudflare's check.
func (a *App) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "challenges.cloudflare.com" {
		return nil, errors.New("blocked " + r.URL.Host)
	}
	b, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(b))
	a.mu.Lock()
	a.effects.Turnstile = append(a.effects.Turnstile, flat(form))
	a.mu.Unlock()
	status, body := 200, `{"success":false}`
	switch form.Get("response") {
	case "down":
		return nil, errors.New("unreachable")
	case "good":
		body = `{"success":true}`
	case "odd":
		body = `{"success":"true"}`
	case "broken":
		status = 500
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}, nil
}

func (a *App) fakeStripe(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(b))
	var key any
	if k := r.Header.Get("Idempotency-Key"); k != "" && !strings.HasPrefix(k, "stripe-") {
		key = k
	}
	a.mu.Lock()
	a.sent++
	n := a.sent
	a.effects.Stripe = append(a.effects.Stripe, map[string]any{"method": r.Method, "path": strings.TrimPrefix(r.URL.Path, "/api.stripe.com"), "body": flat(form), "key": key, "auth": r.Header.Get("Authorization")})
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if form.Get("customer") == "cus_gone" {
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","message":"No such customer"}}`)
		return
	}
	id := json.Number(jsonText(n))
	_, _ = io.WriteString(w, `{"id":"cs_`+id.String()+`","object":"checkout.session","url":"https://stripe.example.com/`+id.String()+`?a=<b>&c"}`)
}

func jsonText(v any) string { b, _ := json.Marshal(v); return string(b) }

// New builds the services with no deployment rules.
func New(o Options) (*App, error) {
	a := &App{o: o, partner: partnerFromEnv()}
	a.limiter = ratelimit.New(ratelimit.Config{Memory: a.partner == nil}, o.DB) // two processes count in the database
	a.stripe = httptest.NewServer(http.HandlerFunc(a.fakeStripe))
	return a, a.Rules("none")
}

func (a *App) Close() { a.stripe.Close() }

// ServeHTTP answers a request outside of any scenario.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) { a.handler.ServeHTTP(w, r) }

// reset starts a scenario. The rate limits stay, as they do in the process that wrote it.
func (a *App) reset(store, slug string) error {
	a.sent, a.store = 0, store
	if err := a.partner.tell(map[string]any{"op": "reset", "store": store, "slug": slug}); err != nil {
		return err
	}
	if files := os.Getenv("LICENSING_FILES"); files != "" { // the recorded rows name files beside the stores' folders
		if err := os.Symlink(files, filepath.Join(files, store)); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	return a.Rules("none")
}

type lookup map[string]string

func (l lookup) get(k string) (string, bool) { v, ok := l[k]; return v, ok }

// Rules builds the services again with a named set of deployment rules.
func (a *App) Rules(name string) error {
	if err := a.partner.tell(map[string]any{"op": "rules", "name": name}); err != nil {
		return err
	}
	out := io.Discard
	if a.o.Log != nil {
		out = a.o.Log
	}
	log := slog.New(slog.NewTextHandler(out, nil))
	db := a.o.DB
	rules, err := rulesNamed(name, func() *licensing.Service { return a.service })
	if err != nil {
		return err
	}
	signer, err := licensing.NewSigner(a.o.SigningKey, 0)
	if err != nil {
		return err
	}
	authConfig, err := auth.ConfigFromLookup(func(string) (string, bool) { return "", false })
	if err != nil {
		return err
	}
	sessions := auth.New(authConfig, db, log)
	ip := ratelimit.Config{TrustedHeader: "x-real-ip"}
	resolver := stores.NewResolver(db, false, "", nil)
	storeFor := func(r *http.Request) (*stores.Store, error) {
		return resolver.ForRequest(r.Context(), r.Header.Get("X-Store-Slug"), r.Header.Get("X-Forwarded-Host"), r.Host)
	}
	mails := effects.Config{StorefrontURL: "https://default.example.com/", SMTPFrom: "orders@default.example.com", AdminSessionIdleHours: 12,
		FromByApp: "acme=acme@mail.example.com", NameByApp: "acme=Acme & Co", StorefrontBy: "acme=https://acme.example.com/shop/"}
	cfg, err := licensing.ConfigFromLookup(lookup{"DOWNLOAD_URL_SECRET": "synthetic-download-secret", "DOWNLOAD_DIR": os.Getenv("LICENSING_FILES"), "ARTIFACT_EXTERNAL_HOST_ALLOWLIST": "cdn.example.com, Files.Example.net"}.get)
	if err != nil {
		return err
	}
	licences, err := licensing.New(cfg, licensing.Deps{DB: db, Stores: resolver, StoreFor: storeFor, Auth: sessions, Limiter: a.limiter, ClientIP: ip.ClientIP, Signer: signer, Rules: rules,
		Turnstile: licensing.Turnstile{Client: &http.Client{Transport: a}}, Mail: mails, Log: log, SendTrial: func(_ context.Context, _ string, m effects.Email) error {
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.failMail {
				return errors.New("smtp is down")
			}
			a.effects.Mails = append(a.effects.Mails, map[string]string{"to": m.Recipient, "from": m.From, "subject": m.Message.Subject, "html": m.Message.HTML, "text": m.Message.Text})
			return nil
		}})
	if err != nil {
		return err
	}
	a.service = licences
	verifier := a.o.Verifier
	var purchases []storekit.Policy
	if name == "paired" {
		purchases = append(purchases, paired(licences))
	}
	policiesOf, err := storekit.NewRegistry(licences, purchases...)
	if err != nil {
		return err
	}
	registry, err := policy.NewRegistry(policy.Default())
	if err != nil {
		return err
	}
	locker := locks.New(db, append(registry.LockPlans(), policiesOf.LockPlans()...)...)
	routes := map[string]func(http.ResponseWriter, *http.Request) error{
		"POST /v1/apps/{appKey}/licenses/activate":      licences.ActivateForApp,
		"POST /api/licenses/activate":                   licences.ActivateLicense,
		"POST /v1/licenses/activate":                    licences.ActivateLicense,
		"POST /api/licenses/refresh":                    licences.RefreshLicense,
		"POST /v1/licenses/refresh":                     licences.RefreshLicense,
		"POST /api/licenses/deactivate":                 licences.DeactivateLicense,
		"POST /v1/licenses/deactivate":                  licences.DeactivateLicense,
		"POST /api/licenses/trial":                      licences.StartTrial,
		"POST /v1/licenses/trial":                       licences.StartTrial,
		"GET /releases/latest.json":                     licences.LatestRelease,
		"GET /v1/apps/{appKey}/updates/latest":          licences.LatestUpdate,
		"GET /v1/apps/{appKey}/downloads/{artifactKey}": licences.Download,
		"GET /v1/dl/{artifactKey}":                      licences.File,
		"GET /v1/admin/apps/releases":                   licences.ListReleases,
		"GET /v1/admin/licenses":                        licences.ListLicenses,
		"POST /v1/admin/licenses":                       licences.MintLicense,
		"POST /v1/admin/licenses/{id}/key":              licences.RevealLicenseKey,
		"GET /v1/admin/licenses/entitlement-inventory":  licences.TokenInventory,
	}
	routes["POST /v1/admin/licenses/{id}/revoke"], routes["POST /v1/admin/licenses/{id}/restore"] = licences.RevokeLicense, licences.RestoreLicense
	routes["GET /v1/pro/revocations"] = licences.RevocationFeed(func(context.Context) (string, error) { return a.store, nil })
	if verifier != nil {
		apple, err := storekit.New(storekit.Deps{DB: db, Locker: locker, Policies: policiesOf, Verifier: verifier, StoreFor: storeFor, Auth: sessions, Limiter: a.limiter, ClientIP: ip.ClientIP, Log: log, AllowSandbox: name != "no sandbox"})
		if err != nil {
			return err
		}
		routes["POST /v1/webhooks/apple/storekit"], routes["POST /v1/shop/pro/link-storekit"] = apple.Webhook, apple.LinkPurchase
	}
	if a.o.WebhookSecret != "" {
		if err := a.billing(routes, locker, registry, sessions, storeFor, ip, mails, log); err != nil {
			return err
		}
	}
	mux := chi.NewRouter()
	missing := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "404 Not Found")
	}
	mux.NotFound(missing)
	mux.MethodNotAllowed(missing)
	for pattern, h := range routes {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := h(w, r); err != nil {
				httpx.Fail(w, r, log, false, err)
			}
		})
	}
	a.handler = contract.Checked(httpx.CachePolicy(httpx.RequestIDs(auth.RequireAdminCredential(auth.AdminCSRF(auth.ShopCSRF(mux))))))
	return nil
}

// history reads what a deployment knows about old invoices from the invoice's own id.
type history struct{ settlement.LocalInvoiceHistory }

var told = regexp.MustCompile(`^in_h-(\w+)-(\w+)-(\w+)-(\w*)-`)

func (h history) Disposition(ctx context.Context, tx *tenancy.Tx, k settlement.InvoiceKey, c settlement.Classification) (settlement.InvoiceDecision, error) {
	m := told.FindStringSubmatch(k.InvoiceID)
	if m == nil {
		return h.LocalInvoiceHistory.Disposition(ctx, tx, k, c)
	}
	return settlement.InvoiceDecision{Disposition: settlement.InvoiceDisposition(m[1]), Money: settlement.MoneyAction(m[2]), Entitlement: settlement.EntitlementAction(m[3]), Reason: m[4]}, nil
}

func (h history) InitialInvoice(ctx context.Context, tx *tenancy.Tx, k settlement.InvoiceKey) (settlement.InitialInvoice, error) {
	if strings.Contains(k.InvoiceID, "unknown") {
		return settlement.InitialUnresolved, nil
	}
	return h.LocalInvoiceHistory.InitialInvoice(ctx, tx, k)
}

func (a *App) billing(routes map[string]func(http.ResponseWriter, *http.Request) error, locker *locks.Locker, registry *policy.Registry, sessions *auth.Service,
	storeFor func(*http.Request) (*stores.Store, error), ip ratelimit.Config, mails effects.Config, log *slog.Logger) error {
	db := a.o.DB
	endpoint := gateway.TestEndpoint{Env: "test", BaseURL: a.stripe.URL}
	creds := stripe.CredsFromEnv(lookup{"STRIPE_SECRET_KEY_TEST": "sk_test_synthetic", "STRIPE_PUBLISHABLE_KEY_TEST": "pk_test_synthetic", "STRIPE_WEBHOOK_SECRET_TEST": a.o.WebhookSecret}.get)
	stripes, err := stripe.New(db, secrets.Key{}, creds, endpoint)
	if err != nil {
		return err
	}
	nmis, err := nmi.New(log, endpoint)
	if err != nil {
		return err
	}
	providers, err := gateway.NewRegistry(stripes, nmis)
	if err != nil {
		return err
	}
	credits := credit.New(locker, log)
	holds, err := reservation.New(db, locker, credits.ReleaseCancelledOrder, log, registry.Projections()...)
	if err != nil {
		return err
	}
	host, err := policy.NewHost(registry, locker, holds)
	if err != nil {
		return err
	}
	fx, err := effects.New(mails)
	if err != nil {
		return err
	}
	points := loyalty.New(locker, func(ctx context.Context, tx *tenancy.Tx, m loyalty.PointsMail) error {
		_, err := effects.EnqueueEmail(ctx, tx, effects.Email{Kind: "points_earned", Recipient: m.To, DedupeKey: m.DedupeKey})
		return err
	})
	settle, err := settlement.New(settlement.Deps{DB: db, Locker: locker, Reservations: holds, Policies: host, Effects: fx, Credit: checkout.SettledCredit{Service: credits},
		Rewards: checkout.SettledRewards{Service: points}, Edits: payments.NoEdits{}, History: history{}, Log: log, StrictLockOrder: true})
	if err != nil {
		return err
	}
	accounts := gateway.NewAccounts(db, secrets.Key{}, "[]")
	alerts := mail.New(mails)
	rf, err := refunds.New(refunds.Deps{DB: db, Locker: locker, Accounts: accounts, Providers: providers, Reservations: holds, Settlement: settle, Loyalty: points, Mail: alerts, Edits: refunds.NoEdits{}, Auth: sessions, Log: log})
	if err != nil {
		return err
	}
	pay, err := payments.New(payments.Deps{DB: db, Locker: locker, Policies: host, Reservations: holds, Settlement: settle, Refunds: rf, Accounts: accounts, Stripe: stripes, Endpoint: endpoint, NMI: nmis,
		Mail: alerts, Edits: payments.NoEdits{}, Auth: sessions, Limiter: a.limiter, ClientIP: ip.ClientIP, StoreFor: storeFor, Log: log})
	if err != nil {
		return err
	}
	disputed, err := disputes.New(disputes.Deps{DB: db, Locker: locker, Accounts: accounts, Settlement: settle, Reservations: holds, Loyalty: points, Mail: alerts, Auth: sessions, Log: log})
	if err != nil {
		return err
	}
	events, err := subscriptions.NewEvents(settle, locker)
	if err != nil {
		return err
	}
	hooks, err := webhooks.New(webhooks.Deps{DB: db, Locker: locker, Stripe: stripes, Env: creds, Payments: pay, Refunds: rf, Disputes: disputed, Settlement: settle, Reservations: holds, Mail: alerts,
		Limiter: a.limiter, ClientIP: ip.ClientIP, Subscriptions: events, Log: log})
	if err != nil {
		return err
	}
	plans, err := subscriptions.New(subscriptions.Deps{DB: db, StoreFor: storeFor, Auth: sessions, Stripe: stripes, Limiter: a.limiter, ClientIP: ip.ClientIP, StorefrontURL: mails.StorefrontURL, Log: log})
	if err != nil {
		return err
	}
	routes["POST /v1/webhooks/stripe"], routes["POST /v1/shop/subscribe"] = hooks.StripeWebhook, plans.Subscribe
	routes["POST /v1/shop/account/billing-portal"], routes["GET /v1/admin/subscriptions"] = plans.BillingPortal, plans.List
	return nil
}

// Call runs a plugin function in a transaction of its own.
func (a *App) Call(storeID, fn string, in json.RawMessage) (out any, err error) {
	if p := a.partner; p.takes() {
		var answer struct{ Result any }
		err := p.ask(map[string]any{"op": "call", "fn": fn, "in": in}, &answer)
		p.steps.Add(1)
		return answer.Result, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err = a.o.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		out, err = call(ctx, tx, a.service, fn, in)
		return err
	})
	if err != nil {
		code := tenancy.SQLState(err)
		if code == "" {
			code = "error"
		}
		return map[string]any{"error": code}, nil
	}
	return out, nil
}
