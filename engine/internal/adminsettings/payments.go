package adminsettings

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type keySet struct {
	provider      secrets.Provider
	modes, fields []string
}

// keySets are the credentials an owner can enter. NMI's privateKey signs its chargeback messages and may stay empty.
func keySets() []keySet {
	return []keySet{
		{secrets.Stripe, []string{"test", "live"}, []string{"publishableKey", "secretKey", "webhookSecret"}},
		{secrets.NMI, []string{"test", "live"}, []string{"securityKey", "tokenizationKey", "privateKey"}},
		{secrets.Sezzle, []string{"sandbox", "production"}, []string{"publicKey", "privateKey"}},
	}
}

func findKeySet(provider, mode string) (keySet, error) {
	for _, k := range keySets() {
		if string(k.provider) != provider {
			continue
		}
		if !slices.Contains(k.modes, mode) {
			return k, refuse(http.StatusBadRequest, "invalid mode '"+mode+"' for "+provider)
		}
		return k, nil
	}
	return keySet{}, refuse(http.StatusBadRequest, "unknown payment provider: "+provider)
}

// stripeEnv is what the server's configuration holds for one of Stripe's fields.
func (s *Service) stripeEnv(mode, name string) secrets.Secret {
	c := s.Stripe.For(gateway.Mode(mode))
	switch name {
	case "publishableKey":
		return c.PublishableKey
	case "secretKey":
		return c.SecretKey
	case "webhookSecret":
		return c.WebhookSecret
	}
	return ""
}

// managed reports that the server's configuration sets this credential of the store.
func (s *Service) managed(storeID string, p secrets.Provider, mode, name string, config []byte) bool {
	if p == secrets.Stripe {
		return secrets.EnvManaged(s.stripeEnv(mode, name).Reveal())
	}
	_, err := s.Accounts.Selected(storeID, gateway.Method(p), config)
	return err == nil
}

// PaymentSettings is GET /v1/admin/payments/settings: which credentials there are, never what they are.
func (s *Service) PaymentSettings() adminreq.Handler {
	type stored struct {
		provider, mode, field string
		last4                 *string
		updated               time.Time
	}
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		var raw []byte
		var rows []stored
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			if raw, err = config(ctx, tx); err != nil {
				return err
			}
			rows, err = adminreq.Scan(ctx, tx, func(r *stored) []any { return []any{&r.provider, &r.mode, &r.field, &r.last4, &r.updated} },
				"select provider, mode, field, last4, updated_at from store_secret where store_id = $1 and provider in ('stripe', 'nmi', 'sezzle')", tx.StoreID())
			return err
		}); err != nil {
			return err
		}
		find := func(k keySet, mode, name string) *stored {
			spellings := []string{mode}
			if k.provider == secrets.Sezzle {
				spellings = gateway.SezzleSecretModes(mode)
			}
			for _, m := range spellings {
				if i := slices.IndexFunc(rows, func(r stored) bool { return r.provider == string(k.provider) && r.mode == m && r.field == name }); i >= 0 {
					return &rows[i]
				}
			}
			return nil
		}
		out := obj{}
		for _, k := range keySets() {
			fields := obj{}
			for _, mode := range k.modes {
				for _, name := range k.fields {
					managed := s.managed(c.Store.StoreID, k.provider, mode, name, raw)
					configured, last4, updated := managed, (*string)(nil), (*time.Time)(nil)
					if row := find(k, mode, name); !managed && row != nil {
						configured, last4, updated = true, row.last4, &row.updated
					}
					fields.Add(mode+":"+name, obj{kv("envManaged", managed), kv("configured", configured), kv("last4", last4), kv("updatedAt", jsval.ISOOrNil(updated))})
				}
			}
			out.Add(string(k.provider), fields)
		}
		return c.OK(out)
	})
}

// seal stores one credential, encrypted for exactly this store, provider, mode and field. metadata belongs to this value: a
// webhook secret typed by hand is not the secret of the endpoint an earlier setup made, so without metadata the old one goes.
func (s *Service) seal(ctx context.Context, tx *tenancy.Tx, c *call, p secrets.Provider, mode, name, value string, metadata any) error {
	e, err := s.Key.Seal(value, strings.Join([]string{"store", tx.StoreID(), string(p), mode, name}, ":"))
	if err != nil {
		return err
	}
	about, err := adminreq.JSONOrNil(metadata)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `insert into store_secret (store_id, provider, mode, field, key_version, iv, ciphertext, auth_tag, last4, updated_by, metadata, updated_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::text::jsonb, $12) on conflict (store_id, provider, mode, field) do update set key_version = excluded.key_version, iv = excluded.iv,
		ciphertext = excluded.ciphertext, auth_tag = excluded.auth_tag, last4 = excluded.last4, updated_by = excluded.updated_by, updated_at = $12, metadata = excluded.metadata`,
		tx.StoreID(), string(p), mode, name, e.V, e.IV, e.CT, e.Tag, secrets.Last4(value), c.Admin.Email, about, s.nowMS())
	return err
}

func (s *Service) auditSecret(ctx context.Context, tx *tenancy.Tx, c *call, p secrets.Provider, mode, name, value string) error {
	return c.Audit(ctx, tx, "store_secret", string(p)+":"+mode+":"+name, "secret_update", obj{kv("provider", string(p)), kv("mode", mode), kv("field", name), kv("last4", secrets.Last4(value))})
}

func editing(param string, id, body reqin.Type) adminreq.Input {
	return adminreq.Input{Param: param, ID: id, Body: body, May: []adminreq.May{adminreq.Write, adminreq.Manage}}
}

// SetPaymentKeys is PUT /v1/admin/payments/settings/{provider}/{mode}.
func (s *Service) SetPaymentKeys() adminreq.Handler {
	body := reqin.Shape(field("fields", reqin.Record(reqin.String(), reqin.String(reqin.Min(1)))))
	return s.desk.Route(editing("provider", nil, body), func(c *call) error {
		mode, err := reqin.Param(c.Request, "mode", reqin.String())
		if err != nil {
			return err
		}
		k, err := findKeySet(c.ID, mode)
		if err != nil {
			return err
		}
		sent := c.Body.Object("fields")
		for _, name := range sent.Keys() {
			if !slices.Contains(k.fields, name) {
				return refuse(http.StatusBadRequest, "unknown field '"+name+"' for "+c.ID)
			}
		}
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			raw, err := config(ctx, tx)
			if err != nil {
				return err
			}
			for _, name := range sent.Keys() {
				if s.managed(tx.StoreID(), k.provider, mode, name, raw) {
					return refuse(http.StatusConflict, c.ID+"."+mode+"."+name+" is managed by server configuration")
				}
				if err := s.seal(ctx, tx, c, k.provider, mode, name, sent.Text(name), nil); err != nil {
					return err
				}
				if err := s.auditSecret(ctx, tx, c, k.provider, mode, name, sent.Text(name)); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		return c.OK(done())
	})
}

// VerifyPaymentKeys is POST /v1/admin/payments/settings/{provider}/{mode}/verify. A store may go live only with a method that
// passed here, so a failed check takes the earlier pass away. Keys sent in the body are only tried: nothing about them is stored,
// and what the saved keys passed stays.
func (s *Service) VerifyPaymentKeys() adminreq.Handler {
	return s.desk.Route(editing("provider", nil, nil), func(c *call) error {
		mode, err := reqin.Param(c.Request, "mode", reqin.String())
		if err != nil {
			return err
		}
		k, err := findKeySet(c.ID, mode)
		if err != nil {
			return err
		}
		tried, err := s.candidate(c, k, mode)
		if err != nil {
			return err
		}
		started := s.now() // keys that are replaced while the provider answers must count as newer than this test
		wrong, err := s.check(c, k.provider, mode, tried)
		if err != nil {
			return err
		}
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			about := obj{kv("provider", c.ID), kv("mode", mode), kv("ok", wrong == nil)}
			if tried != nil {
				about.Add("tested", "candidate")
			}
			return c.Audit(ctx, tx, "store_secret", c.ID+":"+mode, "secret_verify", about)
		}); err != nil {
			return err
		}
		if tried != nil {
			if wrong != nil {
				return c.OK(obj{kv("ok", false), kv("error", wrong.Error()), kv("tested", "candidate")})
			}
			return c.OK(obj{kv("ok", true), kv("tested", "candidate")})
		}
		if _, err := s.configs.Edit(c.Context(), c.Store.StoreID, adminreq.Edit{Change: func(cfg obj) obj {
			methods := adminreq.Object(adminreq.Value(cfg, "payments"))
			setting := providerSetting(adminreq.Value(methods, c.ID))
			if wrong == nil {
				setting = adminreq.Set(setting, mode, adminreq.Set(adminreq.Object(adminreq.Value(setting, mode)), "verifiedAt", jsval.ISO(started)))
			} else {
				setting = adminreq.Drop(setting, mode)
			}
			return adminreq.Set(cfg, "payments", adminreq.Set(methods, c.ID, setting))
		}}); err != nil {
			return err
		}
		if wrong != nil {
			return c.OK(obj{kv("ok", false), kv("error", wrong.Error())})
		}
		return c.OK(done())
	})
}

// candidate reads the keys that a request wants tried before they are saved, or nil when it sends none.
func (s *Service) candidate(c *call, k keySet, mode string) (*reqin.Object, error) {
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(raw))
	body, err := reqin.Body(c.Request, reqin.Shape(field("fields", reqin.Optional(reqin.Record(reqin.String(), reqin.String(reqin.Min(1)))))))
	if err != nil {
		return nil, reqin.AdminError(err)
	}
	if !body.Has("fields") || len(body.Object("fields").Keys()) == 0 {
		return nil, nil
	}
	config, _, err := s.configOf(c)
	if err != nil {
		return nil, err
	}
	tried := body.Object("fields")
	for _, name := range tried.Keys() {
		if !slices.Contains(k.fields, name) {
			return nil, refuse(http.StatusBadRequest, "unknown field '"+name+"' for "+c.ID)
		}
		if s.managed(c.Store.StoreID, k.provider, mode, name, config) {
			return nil, refuse(http.StatusConflict, c.ID+"."+mode+"."+name+" is managed by server configuration")
		}
	}
	return tried, nil
}

func missing(what string) error { return refuse(http.StatusBadRequest, what) }

// check reads the credentials, taking those in tried instead of the saved ones, and asks the provider. wrong is what the owner should hear; err is our own failure.
func (s *Service) check(c *call, p secrets.Provider, mode string, tried *reqin.Object) (wrong, err error) {
	read := func(ctx context.Context, tx *tenancy.Tx, mode, name string) (secrets.Secret, error) {
		env := ""
		if p == secrets.Stripe {
			env = s.stripeEnv(mode, name).Reveal()
		}
		r, err := secrets.Resolve(ctx, tx, s.Key, secrets.Scope{Provider: p, Mode: mode, Field: name}, env)
		return r.Value, err
	}
	names := map[secrets.Provider][]string{secrets.Stripe: {"secretKey"}, secrets.NMI: {"securityKey"}, secrets.Sezzle: {"publicKey", "privateKey"}}[p]
	modes := []string{mode}
	if p == secrets.Sezzle {
		modes = gateway.SezzleSecretModes(mode)
	}
	keys := make([]secrets.Secret, len(names))
	if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
		for i, name := range names {
			if tried != nil && tried.Has(name) {
				keys[i] = secrets.Secret(tried.Text(name))
			}
			for _, m := range modes {
				if keys[i] == "" {
					if keys[i], err = read(ctx, tx, m, name); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	switch p {
	case secrets.Stripe:
		if keys[0] == "" {
			return missing("No secret key configured"), nil
		}
		return s.provider.checkStripe(c.Context(), keys[0], mode), nil
	case secrets.NMI:
		if keys[0] == "" {
			return missing("No security key configured"), nil
		}
		return s.provider.checkNMI(c.Context(), keys[0], mode), nil
	}
	if keys[0] == "" || keys[1] == "" {
		return missing("Public/private key not fully configured"), nil
	}
	return s.provider.checkSezzle(c.Context(), keys[0], keys[1], mode), nil
}

const noStripeKey = "No Stripe secret key configured for this mode yet"

// ProvisionStripeWebhook is POST /v1/admin/payments/settings/stripe/{mode}/webhook.
func (s *Service) ProvisionStripeWebhook() adminreq.Handler {
	return s.desk.Route(editing("mode", reqin.Enum("test", "live"), nil), func(c *call) error {
		mode, address := c.ID, s.StorefrontURL+"/v1/webhooks/stripe"
		var key secrets.Secret
		var stored *string
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			if key, err = s.stripeKey(ctx, tx, mode); err != nil {
				return err
			}
			err = tx.QueryRow(ctx, "select metadata->>'webhookEndpointId' from store_secret where store_id = $1 and provider = 'stripe' and mode = $2 and field = 'webhookSecret'", tx.StoreID(), mode).Scan(&stored)
			if tenancy.NoRows(err) {
				return nil
			}
			return err
		}); err != nil {
			return err
		}
		if key == "" {
			return refuse(http.StatusBadRequest, noStripeKey)
		}
		known := ""
		if stored != nil {
			known = *stored
		}
		out, err := s.provider.ensureWebhook(c.Context(), key, c.Store.StoreID+":"+mode, address, known)
		if err != nil {
			s.Log.Error("stripe webhook provisioning failed", "mode", mode, "err", err)
			return coded(http.StatusBadGateway, "STRIPE_ERROR", "", "Stripe did not set up the webhook: "+err.Error())
		}
		// Stripe shows the secret once: it is stored even when the browser has gone.
		if err := s.DB.WithStore(context.WithoutCancel(c.Context()), c.Store.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
			if out.secret != "" {
				if err := s.seal(ctx, tx, c, secrets.Stripe, mode, "webhookSecret", out.secret.Reveal(), obj{kv("webhookEndpointId", out.id), kv("url", address)}); err != nil {
					return err
				}
			}
			return c.Audit(ctx, tx, "store_secret", "stripe:"+mode+":webhookSecret", "webhook_provision",
				obj{kv("mode", mode), kv("endpointId", out.id), kv("created", out.created), kv("recreated", out.recreated)})
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("endpointId", out.id), kv("created", out.created), kv("recreated", out.recreated)})
	})
}

var walletHost = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

// walletDomain returns the public domain name in raw, an address or a host, or "".
func walletDomain(raw string) string {
	host := jsnum.Lower(jsnum.Trim(raw))
	if strings.Contains(host, "://") {
		u, err := url.Parse(host)
		if err != nil {
			return ""
		}
		host = u.Hostname()
	}
	host = strings.TrimSuffix(host, ".")
	_, err := netip.ParseAddr(host)
	if err == nil || len(host) > 253 || !walletHost.MatchString(host) || strings.HasSuffix(host, ".localhost") {
		return ""
	}
	return host
}

// walletDomains are the domains a shop is served on. Registrations are exact while hostnames also match below themselves, so a
// bare name brings its www form.
func walletDomains(cfg obj) []string {
	out := []string{}
	add := func(host string) {
		if host != "" && !slices.Contains(out, host) {
			out = append(out, host)
		}
	}
	add(walletDomain(adminreq.TextAt(cfg, "storefrontUrl")))
	list, _ := adminreq.Value(cfg, "hostnames").([]any)
	for _, h := range adminreq.Texts(list) {
		host := walletDomain(h)
		add(host)
		if host != "" && !strings.HasPrefix(host, "www.") {
			add("www." + host)
		}
	}
	return out[:min(len(out), 20)]
}

// RegisterPaymentDomains is POST /v1/admin/payments/settings/stripe/{mode}/payment-method-domains: without it no wallet button
// shows in the shop. Doing it again is safe.
func (s *Service) RegisterPaymentDomains() adminreq.Handler {
	return s.desk.Route(editing("mode", reqin.Enum("test", "live"), nil), func(c *call) error {
		var key secrets.Secret
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			key, err = s.stripeKey(ctx, tx, c.ID)
			return err
		}); err != nil {
			return err
		}
		_, cfg, err := s.configOf(c)
		if err != nil {
			return err
		}
		domains := walletDomains(cfg)
		if key == "" {
			return refuse(http.StatusBadRequest, noStripeKey)
		}
		if len(domains) == 0 {
			return refuse(http.StatusBadRequest, "No storefront domain configured for this store (set the storefront URL or hostnames first)")
		}
		results, noted := make([]domain, len(domains)), make([]obj, len(domains))
		for i, name := range domains {
			r := s.provider.ensureDomain(c.Context(), key, name)
			results[i], noted[i] = r, obj{kv("domain", r.Domain), kv("outcome", r.Outcome), kv("applePay", r.ApplePay), kv("googlePay", r.GooglePay)}
		}
		if err := s.DB.WithStore(context.WithoutCancel(c.Context()), c.Store.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
			return c.Audit(ctx, tx, "payment_method_domain", "stripe:"+c.ID, "payment_method_domain_register", obj{kv("mode", c.ID), kv("domains", noted)})
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("mode", c.ID), kv("domains", results)})
	})
}
