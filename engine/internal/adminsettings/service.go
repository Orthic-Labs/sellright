// Package adminsettings is the settings side of the admin: the store, order numbers, shipping and tax, webhooks, staff and
// their invitations, currencies, provider credentials, e-mail and each admin's own preferences.
//
// A credential goes in and never comes out: the database holds it sealed, an answer says only whether there is one and its last
// four characters, and the audit log says no more. A value the server's configuration sets wins and cannot be edited here.
//
// Nothing talks to a provider inside a database transaction.
package adminsettings

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/bucket"
	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	"github.com/Orthic-Labs/sellright/engine/internal/delivery"
	letters "github.com/Orthic-Labs/sellright/engine/internal/delivery/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Post sends mail and forgets a store's relay after its settings changed. *delivery.Mailer implements it.
type Post interface {
	Send(ctx context.Context, storeID string, mail delivery.Mail) error
	Test(ctx context.Context, host string, port int, implicit bool, user string, pass secrets.Secret, to string) error
	Forget(storeID string)
}

// Deps is everything the routes need.
type Deps struct {
	DB       *tenancy.DB
	Auth     *auth.Service
	Cache    *cache.Service
	Key      secrets.Key
	Accounts *gateway.Accounts
	Stripe   stripe.EnvCreds
	Endpoint gateway.TestEndpoint // the providers' stand-in under NODE_ENV=test
	Outbound *outbound.Client     // checks the addresses that owners name
	Mail     Post
	Letters  *letters.Mailer
	Limiter  *ratelimit.Limiter
	ClientIP func(*http.Request) string
	// StoreChanged drops the store from this process's cache.
	StoreChanged  func(slug string)
	StorefrontURL string // STOREFRONT_URL
	AdminURL      string // ADMIN_PUBLIC_URL; "" is StorefrontURL + "/admin"
	SMTPHost      string // SMTP_HOST: with it, mail is the server's to configure
	// StorefrontDomains is SELLRIGHT_STOREFRONT_DOMAINS: the shops this installation serves itself, comma-separated.
	StorefrontDomains string
	Log               *slog.Logger
	// Gate bounds password checks; a process has one. nil: this service makes its own.
	Gate *auth.PasswordGate
}

// Service answers the routes.
type Service struct {
	Deps
	desk      adminreq.Desk
	configs   adminreq.Configs
	provider  provider
	passwords *auth.PasswordGate
	now       func() time.Time
	storage   bucket.Doer // Outbound; tests put a bucket in its place
}

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Auth == nil || d.Cache == nil || d.Accounts == nil || d.Outbound == nil || d.Mail == nil || d.Letters == nil || d.Limiter == nil || d.ClientIP == nil ||
		d.StoreChanged == nil || d.StorefrontURL == "" || d.Log == nil {
		return nil, errors.New("adminsettings: a dependency is missing")
	}
	p, err := newProvider(d.Endpoint)
	if err != nil {
		return nil, err
	}
	if d.Gate == nil {
		d.Gate = auth.NewPasswordGate()
	}
	return &Service{Deps: d, desk: adminreq.Desk{DB: d.DB, Auth: d.Auth}, configs: adminreq.Configs{DB: d.DB, Cache: d.Cache, Changed: d.StoreChanged, Log: d.Log}, provider: p,
		passwords: d.Gate, now: time.Now, storage: d.Outbound}, nil
}

func (s *Service) nowMS() time.Time { return s.now().UTC().Truncate(time.Millisecond) }

type (
	call = adminreq.Call
	obj  = adminreq.Obj
)

var (
	kv     = adminreq.KV
	field  = adminreq.Field
	refuse = adminreq.Refuse
	coded  = adminreq.Coded
)

func done() obj { return obj{kv("ok", true)} }

// managing is the input of a route for owners and managers. param and body may be empty.
func managing(param string, body reqin.Type) adminreq.Input {
	return adminreq.Input{Param: param, Body: body, May: []adminreq.May{adminreq.Manage}}
}

// config reads store.config.
func config(ctx context.Context, tx *tenancy.Tx) (json.RawMessage, error) {
	var raw json.RawMessage
	err := tx.QueryRow(ctx, "select coalesce(config, '{}') from store where id = $1", tx.StoreID()).Scan(&raw)
	return raw, err
}

func (s *Service) configOf(c *call) (raw json.RawMessage, stored obj, err error) {
	if err = c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) { raw, err = config(ctx, tx); return err }); err != nil {
		return nil, nil, err
	}
	v, err := reqin.Decode(raw)
	return raw, adminreq.Object(v), err
}

// edited changes store.config and writes one audit row about the store.
func (s *Service) edited(c *call, action string, change func(obj) obj, detail func(before, after obj) obj) error {
	_, err := s.configs.Edit(c.Context(), c.Store.StoreID, adminreq.Edit{Change: change, Record: record(c, action, detail)})
	return err
}

// record writes the audit row of a settings change. detail names the values it may show: a config also holds credentials.
func record(c *call, action string, detail func(before, after obj) obj) func(context.Context, *tenancy.Tx, obj, obj) error {
	return func(ctx context.Context, tx *tenancy.Tx, before, after obj) error {
		var data any
		if detail != nil {
			data = detail(before, after)
		}
		return c.Audit(ctx, tx, "store", tx.StoreID(), action, data)
	}
}

// Routes are the patterns this package serves.
func (s *Service) Routes() map[string]adminreq.Handler {
	return map[string]adminreq.Handler{
		"GET /v1/admin/settings/store":                                          s.Store(),
		"PATCH /v1/admin/settings/store":                                        s.EditStore(),
		"PATCH /v1/admin/settings/payments":                                     s.EditPaymentMethods(),
		"PATCH /v1/admin/settings/payments/stripe-mode":                         s.SetStripeMode(),
		"PATCH /v1/admin/settings/google":                                       s.SetGoogle(),
		"PATCH /v1/admin/settings/apple":                                        s.SetApple(),
		"PATCH /v1/admin/settings/notifications":                                s.EditNotifications(),
		"GET /v1/admin/settings/order-numbering":                                s.OrderNumbering(),
		"PATCH /v1/admin/settings/order-numbering":                              s.EditOrderNumbering(),
		"GET /v1/admin/settings/identity":                                       s.Identity(),
		"PATCH /v1/admin/settings/identity":                                     s.EditIdentity(),
		"PATCH /v1/admin/settings/publish":                                      s.Publish(),
		"PATCH /v1/admin/settings/selling":                                      s.SetSelling(),
		"POST /v1/admin/settings/preview-token":                                 s.IssuePreviewToken(),
		"GET /v1/admin/shipping-methods":                                        s.ShippingMethods(),
		"POST /v1/admin/shipping-methods":                                       s.CreateShippingMethod(),
		"PATCH /v1/admin/shipping-methods/{id}":                                 s.EditShippingMethod(),
		"DELETE /v1/admin/shipping-methods/{id}":                                s.DeleteShippingMethod(),
		"GET /v1/admin/tax-zones":                                               s.TaxZones(),
		"POST /v1/admin/tax-zones":                                              s.CreateTaxZone(),
		"PATCH /v1/admin/tax-zones/{id}":                                        s.EditTaxZone(),
		"DELETE /v1/admin/tax-zones/{id}":                                       s.DeleteTaxZone(),
		"GET /v1/admin/webhooks":                                                s.Webhooks(),
		"POST /v1/admin/webhooks":                                               s.CreateWebhook(),
		"PATCH /v1/admin/webhooks/{id}":                                         s.EditWebhook(),
		"DELETE /v1/admin/webhooks/{id}":                                        s.DeleteWebhook(),
		"GET /v1/admin/staff":                                                   s.Staff(),
		"POST /v1/admin/staff":                                                  s.AddStaff(),
		"PATCH /v1/admin/staff/{adminUserId}":                                   s.ChangeRole(),
		"DELETE /v1/admin/staff/{adminUserId}":                                  s.RemoveStaff(),
		"PUT /v1/admin/staff/{adminUserId}/permissions":                         s.Permit(),
		"POST /v1/admin/staff/{adminUserId}/revoke-sessions":                    s.SignOut(),
		"GET /v1/admin/staff/invites":                                           s.Invites(),
		"POST /v1/admin/staff/invites":                                          s.Invite(),
		"POST /v1/admin/staff/accept":                                           s.Accept(),
		"GET /v1/admin/currency-rates":                                          s.CurrencyRates(),
		"PUT /v1/admin/currency-rates/{currency}":                               s.SetCurrencyRate(),
		"GET /v1/admin/payments/settings":                                       s.PaymentSettings(),
		"PUT /v1/admin/payments/settings/{provider}/{mode}":                     s.SetPaymentKeys(),
		"POST /v1/admin/payments/settings/{provider}/{mode}/verify":             s.VerifyPaymentKeys(),
		"POST /v1/admin/payments/settings/stripe/{mode}/webhook":                s.ProvisionStripeWebhook(),
		"POST /v1/admin/payments/settings/stripe/{mode}/payment-method-domains": s.RegisterPaymentDomains(),
		"GET /v1/admin/email/settings":                                          s.EmailSettings(),
		"PUT /v1/admin/email/settings":                                          s.SetEmailSettings(),
		"POST /v1/admin/email/settings/test-send":                               s.TestEmail(),
		"GET /v1/admin/storage/settings":                                        s.StorageSettings(),
		"GET /v1/admin/cloudflare/settings":                                     s.CloudflareSettings(),
		"PUT /v1/admin/cloudflare/settings":                                     s.ConnectCloudflare(),
		"DELETE /v1/admin/cloudflare/settings":                                  s.DisconnectCloudflare(),
		"PUT /v1/admin/storage/settings":                                        s.SetStorageSettings(),
		"POST /v1/admin/storage/r2":                                             s.ConnectR2(),
		"PUT /v1/admin/storage/watermark":                                       s.SetWatermark(),
		"POST /v1/admin/storage/settings/test":                                  s.TestStorage(),
		"GET /v1/admin/preferences/{key}":                                       s.Preference(),
		"PUT /v1/admin/preferences/{key}":                                       s.SetPreference(),
	}
}
