package adminsettings

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/ordernumber"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/weburl"
)

type details struct {
	name, slug, currency          string
	taxRate                       int64
	taxInclusive, shippingTaxable bool
}

func (d details) pick(keys []string) obj {
	all := obj{kv("name", d.name), kv("currency", d.currency), kv("taxRate", d.taxRate), kv("taxInclusive", d.taxInclusive), kv("shippingTaxable", d.shippingTaxable)}
	return slices.DeleteFunc(all, func(f jsval.Field) bool { return !slices.Contains(keys, f.Key) })
}

const readDetails = "select name, slug, currency, tax_rate, tax_inclusive, shipping_taxable from store where id = $1"

func (d *details) fields() []any {
	return []any{&d.name, &d.slug, &d.currency, &d.taxRate, &d.taxInclusive, &d.shippingTaxable}
}

func or(v, other any) any {
	if v == nil {
		return other
	}
	return v
}

func appleServicesID(config any) any {
	if s, ok := jsval.Trimmed(adminreq.At(config, "auth", "appleServicesId")); ok {
		return s
	}
	return nil
}

// afterSignInURL is auth.afterSignInUrl: where a customer goes after signing in.
func afterSignInURL(config any) any {
	if s, ok := jsval.Text(adminreq.At(config, "auth", "afterSignInUrl")); ok && s != "" {
		return s
	}
	return nil
}

// Store is GET /v1/admin/settings/store.
func (s *Service) Store() adminreq.Handler {
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		var d details
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			return tx.QueryRow(ctx, readDetails, tx.StoreID()).Scan(d.fields()...)
		}); err != nil {
			return err
		}
		raw, cfg, err := s.configOf(c)
		if err != nil {
			return err
		}
		return c.OK(obj{kv("name", d.name), kv("slug", d.slug), kv("currency", d.currency), kv("taxRate", d.taxRate), kv("taxInclusive", d.taxInclusive),
			kv("shippingTaxable", d.shippingTaxable), kv("payments", or(adminreq.Value(cfg, "payments"), offlineMethods())), kv("stripeMode", string(stripe.ModeFromConfig(raw))),
			kv("notifications", or(adminreq.Value(cfg, "notifications"), obj{})), kv("googleClientId", adminreq.Value(cfg, "googleClientId")),
			kv("appleServicesId", appleServicesID(cfg)), kv("storefrontUrl", adminreq.TextOrNil(cfg, "storefrontUrl")),
			kv("afterSignInUrl", afterSignInURL(cfg))})
	})
}

// EditStore is PATCH /v1/admin/settings/store: the store's columns, its hostnames, its public address and where a customer
// goes after signing in.
func (s *Service) EditStore() adminreq.Handler {
	body := reqin.Shape(field("name", adminreq.Trimmed(1, 255)), field("currency", reqin.String(reqin.Max(16))), field("taxRate", reqin.Int(reqin.AtLeast(0), reqin.AtMost(10000))),
		field("taxInclusive", reqin.Bool()), field("shippingTaxable", reqin.Bool()), field("hostnames", reqin.Array(adminreq.Trimmed(1, 253), reqin.Max(50))),
		field("storefrontUrl", reqin.Nullable(reqin.String(reqin.Trim(), reqin.Max(2048)))),
		field("afterSignInUrl", reqin.Nullable(reqin.String(reqin.Trim(), reqin.Max(2048))))).Partial()
	columns := []adminreq.Column{{Field: "name", Name: "name"}, {Field: "currency", Name: "currency"}, {Field: "taxRate", Name: "tax_rate"}, {Field: "taxInclusive", Name: "tax_inclusive"},
		{Field: "shippingTaxable", Name: "shipping_taxable"}}
	in := managing("", body)
	in.Raw = true
	return s.desk.Route(in, func(c *call) error {
		currency := ""
		if c.Body.Has("currency") {
			if currency = normalCurrency(c.Body.Text("currency")); currency == "" {
				return refuse(http.StatusBadRequest, "currency must be a two-decimal ISO 4217 code such as USD, EUR or GBP")
			}
		}
		var hosts []string
		if c.Body.Has("hostnames") {
			var bad []string
			if hosts, bad = normalHostnames(adminreq.Texts(c.Body.List("hostnames"))); len(bad) > 0 {
				return refuse(http.StatusBadRequest, "hostnames must be fully-qualified domain names (no bare TLD, wildcard, IP, port or path): "+strings.Join(bad[:min(len(bad), 5)], ", "))
			}
		}
		// The address of the shop is where password-reset links point, and its hostnames decide whose shop a visitor sees. A
		// leaked or misled agent token must not move them.
		// The same for where signed-in customers are sent, which is for an owner alone.
		if c.Admin.Kind == auth.KindAgent && (c.Body.Has("storefrontUrl") || c.Body.Has("hostnames") || c.Body.Has("afterSignInUrl")) {
			if err := s.denyIdentity(c); err != nil {
				return err
			}
			what := "the storefront URL or store hostnames"
			if c.Body.Has("afterSignInUrl") {
				what = "the storefront URL, store hostnames or the address after sign-in"
			}
			return coded(http.StatusForbidden, "AGENT_NOT_ALLOWED", "", "Agents cannot change "+what+"; a human admin must.")
		}
		landing := ""
		if c.Body.Has("afterSignInUrl") {
			if err := auth.RequireOwner(c.Store); err != nil {
				return err
			}
			if sent := c.Body.Text("afterSignInUrl"); sent != "" {
				var ok bool
				if landing, ok = weburl.Landing(sent); !ok {
					return refuse(http.StatusBadRequest, "afterSignInUrl must be an https URL without credentials or fragment")
				}
			}
		}
		address := ""
		if sent := c.Body.Text("storefrontUrl"); sent != "" {
			var ok bool
			if address, ok = weburl.Storefront(sent); !ok {
				return refuse(http.StatusBadRequest, "storefrontUrl must be an https URL without credentials, query or fragment")
			}
		}
		// One transaction: a refused hostname must not leave the other fields saved.
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			if c.Body.Has("hostnames") { // before this store's row: the lock is for all stores
				if err := hostsFree(ctx, tx, hosts); err != nil {
					return err
				}
			}
			var d details
			err := tx.QueryRow(ctx, readDetails+" for no key update", tx.StoreID()).Scan(d.fields()...)
			if tenancy.NoRows(err) {
				return refuse(http.StatusNotFound, "store not found")
			}
			if err != nil {
				return err
			}
			cfg, err := config(ctx, tx)
			if err != nil {
				return err
			}
			stored, err := reqin.Decode(cfg)
			if err != nil {
				return err
			}
			if err := c.Unchanged(append(d.pick([]string{"name", "currency", "taxRate", "taxInclusive", "shippingTaxable"}),
				kv("storefrontUrl", adminreq.TextOrNil(adminreq.Object(stored), "storefrontUrl")), kv("afterSignInUrl", afterSignInURL(adminreq.Object(stored))))); err != nil {
				return err
			}
			sets, args, err := adminreq.Changes(c.Body, columns, []any{tx.StoreID(), s.nowMS()})
			if err != nil {
				return err
			}
			shown := len(sets) > 0 // the name, the currency and tax are on every page
			if shown {
				keys := []string{}
				for _, col := range columns {
					if c.Body.Has(col.Field) {
						keys = append(keys, col.Field)
					}
				}
				if i := slices.Index(keys, "currency"); i >= 0 {
					args[2+i] = currency
				}
				var after details
				if err := tx.QueryRow(ctx, "update store set "+strings.Join(sets, ", ")+", updated_at = $2 where id = $1 returning name, slug, currency, tax_rate, tax_inclusive, shipping_taxable",
					args...).Scan(after.fields()...); err != nil {
					return err
				}
				if err := c.Audit(ctx, tx, "store", tx.StoreID(), "settings_update", obj{kv("section", "store"), kv("before", d.pick(keys)), kv("after", after.pick(keys))}); err != nil {
					return err
				}
			}
			var edits []adminreq.Edit
			if c.Body.Has("hostnames") {
				edits = append(edits, adminreq.Edit{Change: func(cfg obj) obj { return adminreq.Set(cfg, "hostnames", hosts) },
					Record: record(c, "settings_update_hostnames", func(_, _ obj) obj { return obj{kv("hostnames", hosts)} })})
			}
			if c.Body.Has("storefrontUrl") {
				edits = append(edits, adminreq.Edit{Change: func(cfg obj) obj {
					if address == "" {
						return adminreq.Drop(cfg, "storefrontUrl")
					}
					return adminreq.Set(adminreq.Drop(cfg, "storefrontUrl"), "storefrontUrl", address)
				}, Record: record(c, "settings_update_storefront_url", func(before, after obj) obj {
					return obj{kv("before", adminreq.Value(before, "storefrontUrl")), kv("after", adminreq.Value(after, "storefrontUrl"))}
				})})
			}
			if c.Body.Has("afterSignInUrl") {
				edits = append(edits, adminreq.Edit{Change: func(cfg obj) obj {
					sign := adminreq.Drop(adminreq.Object(adminreq.Value(cfg, "auth")), "afterSignInUrl")
					if landing != "" {
						sign = adminreq.Set(sign, "afterSignInUrl", landing)
					}
					return adminreq.Set(cfg, "auth", sign)
				}, Record: record(c, "settings_update_after_sign_in_url", func(before, after obj) obj {
					return obj{kv("before", afterSignInURL(before)), kv("after", afterSignInURL(after))}
				})})
			}
			for _, e := range edits {
				_, _, more, err := adminreq.EditIn(ctx, tx, e)
				if err != nil {
					return err
				}
				shown = shown || more
			}
			if shown {
				s.Cache.QueueStoreConfig(ctx, tx, c.Store.Slug)
			}
			return nil
		}); err != nil {
			return err
		}
		s.configs.Announce(c.Context(), c.Store.Slug)
		return c.OK(done())
	})
}

func (s *Service) denyIdentity(c *call) error {
	fields := []string{}
	for _, name := range []string{"storefrontUrl", "hostnames", "afterSignInUrl"} {
		if c.Body.Has(name) {
			fields = append(fields, name)
		}
	}
	return c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
		return c.Audit(ctx, tx, "agent", c.Admin.ID, "denied", obj{kv("method", "PATCH"), kv("path", "/v1/admin/settings/store"), kv("group", "identity"), kv("fields", fields)})
	})
}

// hostsFree refuses a hostname that overlaps another store's. It holds one lock for all stores until the transaction ends: two of
// them must not claim one name at the same time.
func hostsFree(ctx context.Context, tx *tenancy.Tx, hosts []string) error {
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtext('store-hostnames'))"); err != nil {
		return err
	}
	taken, err := hostsOfOthers(ctx, tx)
	if err != nil {
		return err
	}
	for _, mine := range hosts {
		for _, other := range taken {
			if overlap(mine, jsnum.Lower(jsnum.Trim(other))) {
				return coded(http.StatusConflict, "HOSTNAME_IN_USE", "", "hostname "+mine+" is already used by another store")
			}
		}
	}
	return nil
}

func hostsOfOthers(ctx context.Context, tx *tenancy.Tx) ([]string, error) {
	return adminreq.Scan(ctx, tx, func(v *string) []any { return []any{v} }, `select n #>> '{}' from store, jsonb_array_elements(case when jsonb_typeof(config->'hostnames') = 'array'
		then config->'hostnames' else '[]' end) n where id <> $1 and jsonb_typeof(n) = 'string'`, tx.StoreID())
}

// offlineMethods are the ones a store has until it first edits its payment methods.
func offlineMethods() obj { return obj{kv("cod", true), kv("manual", true)} }

func paymentMethods(config obj) obj {
	return adminreq.Merge(offlineMethods(), adminreq.Object(adminreq.Value(config, "payments")))
}

// EditPaymentMethods is PATCH /v1/admin/settings/payments.
func (s *Service) EditPaymentMethods() adminreq.Handler {
	setting := reqin.Union(reqin.Bool(), reqin.Shape(field("enabled", reqin.Optional(reqin.Bool())), field("mode", reqin.Optional(reqin.Enum("test", "live")))).Strict())
	return s.desk.Route(managing("", reqin.Record(reqin.String(), setting)), func(c *call) error {
		for _, method := range c.Body.Keys() {
			if !gateway.Supported(method) {
				return refuse(http.StatusBadRequest, "unsupported payment provider: "+method)
			}
			if m := gateway.Method(method); m != gateway.NMI && m != gateway.Sezzle && c.Body.Object(method).Has("mode") {
				return refuse(http.StatusBadRequest, "mode is not configurable here for "+method) // Stripe's is set by its own route
			}
		}
		var methods obj
		if err := s.edited(c, "settings_update", func(cfg obj) obj {
			methods = paymentMethods(cfg)
			for _, method := range c.Body.Keys() {
				methods = adminreq.Set(methods, method, mergeSetting(adminreq.Value(methods, method), c.Body.Value(method)))
			}
			return adminreq.Set(cfg, "payments", methods)
		}, func(before, _ obj) obj {
			return obj{kv("section", "payments"), kv("before", paymentMethods(before)), kv("after", methods)}
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("payments", methods)})
	})
}

// providerSetting is payments.<provider> as an object. An old plain toggle becomes its "enabled": spreading true into an object
// would switch the method off.
func providerSetting(v any) obj {
	if on, ok := v.(bool); ok {
		return obj{kv("enabled", on)}
	}
	return adminreq.Object(v)
}

// mergeSetting applies a sent toggle or object and keeps the rest of what is stored, such as when a key was last verified.
func mergeSetting(stored, sent any) any {
	base := adminreq.Object(stored)
	if stored == true {
		base = obj{kv("enabled", true)}
	}
	if on, ok := sent.(bool); ok {
		if _, plain := stored.(bool); stored == nil || plain || !jsval.Truthy(stored) {
			return on
		}
		return adminreq.Set(base, "enabled", on)
	}
	return adminreq.Merge(base, adminreq.Object(sent))
}

// SetStripeMode is PATCH /v1/admin/settings/payments/stripe-mode. A mode without its keys is refused: every payment would fail.
func (s *Service) SetStripeMode() adminreq.Handler {
	return s.desk.Route(managing("", reqin.Shape(field("mode", reqin.Enum("test", "live")))), func(c *call) error {
		mode := c.Body.Text("mode")
		creds := stripe.Creds{}
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			creds.SecretKey, err = s.stripeKey(ctx, tx, mode)
			return err
		}); err != nil {
			return err
		}
		if !creds.Configured(gateway.Mode(mode)) {
			return refuse(http.StatusConflict, "cannot switch to "+mode+" mode — Stripe "+mode+" credentials are not configured")
		}
		if err := s.edited(c, "settings_update", func(cfg obj) obj {
			return adminreq.Set(cfg, "stripe", adminreq.Set(adminreq.Object(adminreq.Value(cfg, "stripe")), "mode", mode))
		}, func(before, _ obj) obj {
			return obj{kv("section", "stripe"), kv("before", obj{kv("mode", adminreq.At(before, "stripe", "mode"))}), kv("after", obj{kv("mode", mode)})}
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("stripeMode", mode)})
	})
}

func (s *Service) stripeKey(ctx context.Context, tx *tenancy.Tx, mode string) (secrets.Secret, error) {
	r, err := secrets.Resolve(ctx, tx, s.Key, secrets.Scope{Provider: secrets.Stripe, Mode: mode, Field: "secretKey"}, s.Stripe.For(gateway.Mode(mode)).SecretKey.Reveal())
	return r.Value, err
}

// SetGoogle is PATCH /v1/admin/settings/google.
func (s *Service) SetGoogle() adminreq.Handler {
	return s.desk.Route(managing("", reqin.Shape(field("clientId", reqin.Nullable(reqin.String())))), func(c *call) error {
		if err := s.edited(c, "settings_update", func(cfg obj) obj {
			if id := c.Body.Text("clientId"); id != "" {
				return adminreq.Set(cfg, "googleClientId", id)
			}
			return adminreq.Drop(cfg, "googleClientId")
		}, func(before, after obj) obj {
			return obj{kv("section", "google"), kv("before", obj{kv("clientId", adminreq.Value(before, "googleClientId"))}), kv("after", obj{kv("clientId", adminreq.Value(after, "googleClientId"))})}
		}); err != nil {
			return err
		}
		return c.OK(done())
	})
}

// SetApple is PATCH /v1/admin/settings/apple.
func (s *Service) SetApple() adminreq.Handler {
	id := reqin.Nullable(reqin.String(reqin.Trim(), reqin.Max(255), reqin.Pattern(`^[A-Za-z0-9.-]*$`)))
	return s.desk.Route(managing("", reqin.Shape(field("servicesId", id))), func(c *call) error {
		if err := s.edited(c, "settings_update", func(cfg obj) obj {
			sign := adminreq.Object(adminreq.Value(cfg, "auth"))
			if id := c.Body.Text("servicesId"); id != "" {
				sign = adminreq.Set(sign, "appleServicesId", id)
			} else {
				sign = adminreq.Drop(sign, "appleServicesId")
			}
			return adminreq.Set(cfg, "auth", sign)
		}, func(before, after obj) obj {
			return obj{kv("section", "apple"), kv("before", obj{kv("servicesId", appleServicesID(before))}), kv("after", obj{kv("servicesId", appleServicesID(after))})}
		}); err != nil {
			return err
		}
		return c.OK(done())
	})
}

// EditNotifications is PATCH /v1/admin/settings/notifications.
func (s *Service) EditNotifications() adminreq.Handler {
	return s.desk.Route(managing("", reqin.Record(reqin.String(), reqin.Any())), func(c *call) error {
		pick := func(cfg obj) obj {
			return slices.DeleteFunc(adminreq.Object(adminreq.Value(cfg, "notifications")), func(f jsval.Field) bool { return !c.Body.Has(f.Key) })
		}
		if err := s.edited(c, "settings_update", func(cfg obj) obj {
			return adminreq.Set(cfg, "notifications", adminreq.Merge(adminreq.Object(adminreq.Value(cfg, "notifications")), adminreq.Fields(c.Body)))
		}, func(before, after obj) obj {
			return obj{kv("section", "notifications"), kv("before", pick(before)), kv("after", pick(after))}
		}); err != nil {
			return err
		}
		return c.OK(done())
	})
}

func numberingView(ctx context.Context, tx *tenancy.Tx, n ordernumber.Numbering) (obj, error) {
	highest, err := ordernumber.HighestMatching(ctx, tx, n.Format)
	if err != nil {
		return nil, err
	}
	var code any
	if highest != nil {
		code = highest.Code
	}
	return append(numbering(n), kv("preview", n.Code(n.NextNumber)), kv("highestExisting", code)), nil
}

func numbering(n ordernumber.Numbering) obj {
	return obj{kv("prefix", n.Prefix), kv("suffix", n.Suffix), kv("minDigits", n.MinDigits), kv("nextNumber", n.NextNumber)}
}

// OrderNumbering is GET /v1/admin/settings/order-numbering.
func (s *Service) OrderNumbering() adminreq.Handler {
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		var out obj
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			n, err := ordernumber.Read(ctx, tx)
			if err == nil {
				out, err = numberingView(ctx, tx, n)
			}
			return err
		}); err != nil {
			return err
		}
		return c.OK(out)
	})
}

// EditOrderNumbering is PATCH /v1/admin/settings/order-numbering. It refuses a next number at or below one in use.
func (s *Service) EditOrderNumbering() adminreq.Handler {
	affix := reqin.String(reqin.Max(ordernumber.MaxAffixLength))
	body := reqin.Shape(field("prefix", affix), field("suffix", affix), field("minDigits", reqin.Int(reqin.AtLeast(0), reqin.AtMost(ordernumber.MaxMinDigits))),
		field("nextNumber", reqin.Int(reqin.AtLeast(1), reqin.AtMost(ordernumber.MaxNumber))), field("expected", reqin.Any())).Partial().Strict()
	return s.desk.Route(managing("", body), func(c *call) error {
		var out obj
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			// The counter row exists before it is locked, so that no order takes a number during the change.
			if _, err := tx.Exec(ctx, "insert into order_number_sequence (store_id) values ($1) on conflict (store_id) do nothing", tx.StoreID()); err != nil {
				return err
			}
			before, err := ordernumber.ReadForUpdate(ctx, tx)
			if err != nil {
				return err
			}
			if err := adminreq.Unchanged(c.Body.Value("expected"), numbering(before)); err != nil {
				return err
			}
			next := before
			if c.Body.Has("prefix") {
				next.Prefix = c.Body.Text("prefix")
			}
			if c.Body.Has("suffix") {
				next.Suffix = c.Body.Text("suffix")
			}
			if c.Body.Has("minDigits") {
				next.MinDigits = int(c.Body.Int("minDigits"))
			}
			if c.Body.Has("nextNumber") {
				next.NextNumber = c.Body.Int("nextNumber")
			}
			if wrong := ordernumber.Validate(next.Prefix, next.Suffix, float64(next.MinDigits), float64(next.NextNumber)); wrong != "" {
				return refuse(http.StatusBadRequest, wrong)
			}
			highest, err := ordernumber.HighestMatching(ctx, tx, next.Format)
			if err != nil {
				return err
			}
			if highest != nil && highest.Number >= float64(next.NextNumber) {
				least := jsval.Number(highest.Number + 1)
				return &adminreq.Detailed{Err: &httpx.Error{Status: http.StatusConflict, Code: "ORDER_NUMBER_COLLISION", Param: "nextNumber",
					Message: "Order " + highest.Code + " already exists in this format; the next number must be at least " + least}, Extra: obj{kv("highestExisting", highest.Code), kv("minimumNextNumber", highest.Number+1)}}
			}
			if _, err := tx.Exec(ctx, "update order_number_sequence set prefix = $2, suffix = $3, min_digits = $4, next_number = $5, updated_at = now() where store_id = $1", tx.StoreID(), next.Prefix,
				next.Suffix, next.MinDigits, next.NextNumber); err != nil {
				return err
			}
			if err := c.Audit(ctx, tx, "store", tx.StoreID(), "settings_update", obj{kv("section", "order_numbering"), kv("before", numbering(before)), kv("after", numbering(next))}); err != nil {
				return err
			}
			out, err = numberingView(ctx, tx, next)
			return err
		}); err != nil {
			return err
		}
		return c.OK(out)
	})
}

// Identity is GET /v1/admin/settings/identity.
func (s *Service) Identity() adminreq.Handler {
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		_, cfg, err := s.configOf(c)
		if err != nil {
			return err
		}
		shop, err := s.storefrontOf(c, cfg)
		if err != nil {
			return err
		}
		out := obj{kv("identity", or(adminreq.Value(cfg, "identity"), obj{})), kv("published", adminreq.Value(cfg, "published") != false),
			kv("hasPreviewToken", adminreq.TextOrNil(cfg, "previewTokenHash") != nil), kv("storefront", shop.view())}
		if !sells(cfg) {
			out = append(out, kv("selling", false))
		}
		if portfolio(cfg) {
			out = append(out, kv("portfolio", true))
		}
		return c.OK(out)
	})
}

func identityBody() reqin.Type {
	words := func(names ...string) reqin.Type {
		fields := make([]reqin.Field, len(names))
		for i, n := range names {
			fields[i] = field(n, reqin.Optional(reqin.String()))
		}
		return reqin.Shape(fields...)
	}
	policy := words("label", "sub")
	accounts := []reqin.Field{}
	for _, n := range []string{"instagram", "facebook", "twitter", "tiktok", "youtube"} { // the shop links to them
		accounts = append(accounts, field(n, reqin.Optional(reqin.String(reqin.Pattern(`^$|^[Hh][Tt][Tt][Pp][Ss]?:\/\/`)))))
	}
	str := reqin.String()
	face := reqin.Shape(field("family", reqin.String(reqin.Max(160))), field("url", reqin.String(reqin.Pattern(`^\/[A-Za-z0-9/._-]{1,200}\.woff2$`))),
		field("weight", reqin.Optional(reqin.String(reqin.Max(7)))), field("style", reqin.Optional(reqin.Enum("normal", "italic"))))
	return reqin.Shape(field("storeName", str), field("legalName", str), field("tagline", str), field("supportEmail", str), field("logoText", str), field("logoImageUrl", reqin.Nullable(str)),
		field("ogImageUrl", str), field("siteOrigin", str), field("locale", str),
		field("address", reqin.Nullable(reqin.Shape(field("streetAddress", str), field("addressLocality", str), field("addressRegion", str), field("postalCode", str), field("addressCountry", str)))),
		field("social", reqin.Shape(accounts...)),
		field("colors", words("primary", "secondary", "accent", "background", "surface", "text", "textMuted", "border")), field("fonts", words("display", "body", "mono", "logo")),
		field("fontFaces", reqin.Array(face, reqin.Max(12))),
		field("policies", reqin.Shape(field("shipping", policy), field("returns", policy), field("payment", policy)).Partial())).Partial()
}

// EditIdentity is PATCH /v1/admin/settings/identity. A sent field replaces the stored one whole.
func (s *Service) EditIdentity() adminreq.Handler {
	return s.desk.Route(managing("", identityBody()), func(c *call) error {
		if err := s.edited(c, "update-identity", func(cfg obj) obj {
			return adminreq.Set(cfg, "identity", adminreq.Merge(adminreq.Object(adminreq.Value(cfg, "identity")), adminreq.Fields(c.Body)))
		}, func(_, _ obj) obj { return obj{kv("keys", append([]string{}, c.Body.Keys()...))} }); err != nil {
			return err
		}
		return c.OK(done())
	})
}

// readiness is the check that the setup checklist also shows.
func (s *Service) readiness() Readiness {
	return Readiness{DB: s.DB, Key: s.Key, Stripe: s.Stripe, Accounts: s.Accounts, SMTPHost: s.SMTPHost}
}

// ready refuses while a required check fails; with selling as if the store sold.
func (s *Service) ready(c *call, selling bool) error {
	checks, err := s.readiness().checks(c, selling)
	if err != nil {
		return err
	}
	if failing := Failing(checks); len(failing) > 0 {
		return &adminreq.Detailed{Err: httpx.NewError(http.StatusConflict, "READINESS_NOT_MET", "readiness checks not met"), Extra: obj{kv("failing", failing)}}
	}
	return nil
}

// SetSelling is PATCH /v1/admin/settings/selling: what kind of site it is, and whether it sells. A published store starts to
// sell only when it could be published selling. Without the field portfolio the kind stays as it is.
func (s *Service) SetSelling() adminreq.Handler {
	return s.desk.Route(managing("", reqin.Shape(field("selling", reqin.Bool()), field("portfolio", reqin.Optional(reqin.Bool())))), func(c *call) error {
		_, cfg, err := s.configOf(c)
		if err != nil {
			return err
		}
		selling := c.Body.Flag("selling")
		if selling && !sells(cfg) && adminreq.Value(cfg, "published") != false {
			if err := s.ready(c, true); err != nil {
				return err
			}
		}
		if err := s.edited(c, "update-selling", func(cfg obj) obj {
			cfg = adminreq.Set(cfg, "selling", selling)
			if c.Body.Has("portfolio") {
				if cfg = adminreq.Drop(cfg, "portfolio"); c.Body.Flag("portfolio") {
					cfg = adminreq.Set(cfg, "portfolio", true)
				}
			}
			return cfg
		}, func(before, after obj) obj {
			return obj{kv("before", sells(before)), kv("after", sells(after)), kv("portfolio", portfolio(after))}
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("selling", selling)})
	})
}

// Publish is PATCH /v1/admin/settings/publish.
func (s *Service) Publish() adminreq.Handler {
	return s.desk.Route(managing("", reqin.Shape(field("published", reqin.Bool()))), func(c *call) error {
		published, action := c.Body.Flag("published"), "unpublish-store"
		if published {
			action = "publish-store"
			if err := s.ready(c, false); err != nil {
				return err
			}
		}
		if err := s.edited(c, action, func(cfg obj) obj { return adminreq.Set(cfg, "published", published) }, nil); err != nil {
			return err
		}
		return c.OK(obj{kv("published", published)})
	})
}

// IssuePreviewToken is POST /v1/admin/settings/preview-token. Only the hash is stored, and the previous token ends. The link is
// null for a store without a shop of its own: the token still works in one that is being built.
func (s *Service) IssuePreviewToken() adminreq.Handler {
	return s.desk.Route(managing("", nil), func(c *call) error {
		_, cfg, err := s.configOf(c)
		if err != nil {
			return err
		}
		shop, err := s.storefrontOf(c, cfg)
		if err != nil {
			return err
		}
		b := make([]byte, 32)
		_, _ = rand.Read(b)
		token := base64.RawURLEncoding.EncodeToString(b)
		hash := sha256.Sum256([]byte(token))
		if err := s.edited(c, "issue-preview-token", func(cfg obj) obj { return adminreq.Set(cfg, "previewTokenHash", hex.EncodeToString(hash[:])) }, nil); err != nil {
			return err
		}
		var link any
		if shop.URL != "" {
			link = shop.URL + "/?preview_token=" + token
		}
		return c.OK(obj{kv("token", token), kv("previewUrl", link)})
	})
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
