package adminsettings

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/sezzle"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Requirement says what a check means for opening the store.
type Requirement string

const (
	Required      Requirement = "required"       // publishing is refused without it
	Recommended   Requirement = "recommended"    // a store works badly without it, and may still open
	Manual        Requirement = "manual"         // only the owner can know; SellRight cannot see it
	NotApplicable Requirement = "not_applicable" // this store does not need it
)

// State says how much SellRight knows about a check.
type State string

const (
	Verified    State = "verified"    // a test passed with what is set now
	Configured  State = "configured"  // it is set; nothing proves that it works
	Missing     State = "missing"     // there is something to do
	Unavailable State = "unavailable" // it cannot be told, or not by this person
)

// Check is one line of the setup checklist.
type Check struct {
	Key         string
	Requirement Requirement
	State       State
	// Done is what a required check publishes on. A credential that was set but not tested can be enough for it.
	Done      bool
	Detail    string
	CheckedAt string // when the test passed; "" for none
}

// Readiness reads what a store has and lacks before it opens. The checklist shows its answer and publishing obeys it: there is
// no second opinion.
type Readiness struct {
	DB       *tenancy.DB
	Key      secrets.Key // opens the stored payment keys, as checkout does
	Stripe   stripe.EnvCreds
	Accounts *gateway.Accounts
	SMTPHost string // SMTP_HOST: with it, mail is the server's to configure
}

// facts are what the checks are decided from.
type facts struct {
	raw                                 json.RawMessage
	currency                            string
	taxRate                             int64
	active, drafts, sellable            int64
	physical, digital                   bool // among what is on sale, or among the drafts when nothing is
	shippingMethods, zones, taxingZones int64
	secrets                             map[string]time.Time // provider:mode, when its credentials last changed
	mailChanged                         *time.Time
	kit                                 *time.Time
}

// A pre-order or a digital product sells without stock, as at checkout (cart.StockLimited).
const readCatalog = `with item as (
		select p.id, p.status::text as status, v.fulfillment_type::text <> 'physical' as digital,
			v.enabled and (v.is_pre_order or v.fulfillment_type::text <> 'physical' or coalesce(k.on_hand, 0) + coalesce(k.incoming, 0) - coalesce(k.allocated, 0) > 0) as sellable
		from product p join product_variant v on v.product_id = p.id and v.deleted_at is null left join stock k on k.variant_id = v.id
		where p.store_id = $1 and p.deleted_at is null and p.status in ('active', 'draft'))
	select (select count(*) from product where store_id = $1 and deleted_at is null and status = 'active'), (select count(*) from product where store_id = $1 and deleted_at is null and status = 'draft'),
		count(distinct id) filter (where status = 'active' and sellable),
		coalesce(bool_or(not digital) filter (where status = 'active'), bool_or(not digital), false), coalesce(bool_or(digital) filter (where status = 'active'), bool_or(digital), false),
		(select count(*) from shipping_method where store_id = $1 and enabled), (select count(*) from tax_zone where store_id = $1 and enabled), (select count(*) from tax_zone where store_id = $1 and enabled and rate > 0)
	from item`

func (r Readiness) facts(c *adminreq.Call) (f facts, err error) {
	f.secrets = map[string]time.Time{}
	err = c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
		if err := tx.QueryRow(ctx, "select coalesce(config, '{}'), coalesce(tax_rate, 0), currency from store where id = $1", tx.StoreID()).Scan(&f.raw, &f.taxRate, &f.currency); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, readCatalog, tx.StoreID()).Scan(&f.active, &f.drafts, &f.sellable, &f.physical, &f.digital, &f.shippingMethods, &f.zones, &f.taxingZones); err != nil {
			return err
		}
		type change struct {
			scope string
			at    time.Time
		}
		// A connection test uses neither the webhooks' signing secrets nor the browser's public keys, so a new one leaves its
		// result standing.
		changes, err := adminreq.Scan(ctx, tx, func(x *change) []any { return []any{&x.scope, &x.at} },
			`select provider || ':' || mode, max(updated_at) from store_secret
			where store_id = $1 and (provider, field) not in (('stripe', 'webhookSecret'), ('stripe', 'publishableKey'), ('nmi', 'privateKey'), ('nmi', 'tokenizationKey')) group by provider, mode`, tx.StoreID())
		if err != nil {
			return err
		}
		for _, x := range changes {
			f.secrets[x.scope] = x.at
		}
		// The relay's address is in store.config, which keeps no time of its own: the audit row of the change has it.
		return tx.QueryRow(ctx, `select max(at) from audit_log where entity = 'store' and entity_id = $1::text and store_id = $1::uuid and action = 'settings_update' and data->>'section' = 'email_smtp'`,
			tx.StoreID()).Scan(&f.mailChanged)
	})
	if err != nil || !c.Admin.IsInstallationAdmin {
		return f, err
	}
	err = r.DB.WithoutStore(c.Context(), func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "select recovery_kit_downloaded_at from admin_user where id = $1", c.Admin.ID).Scan(&f.kit)
	})
	if tenancy.NoRows(err) {
		err = nil
	}
	return f, err
}

// Checks answers for the store of the call.
func (r Readiness) Checks(c *adminreq.Call) ([]Check, error) { return r.checks(c, false) }

// sells reports whether a store sells. One that does not is a site without cart, checkout and products.
func sells(cfg obj) bool { return adminreq.Value(cfg, "selling") != false }

// portfolio reports whether a site is one of galleries, which may sell prints beside them.
func portfolio(cfg obj) bool { return !sells(cfg) || adminreq.Value(cfg, "portfolio") == true }

// checks answers as if the store sold when selling is true.
func (r Readiness) checks(c *adminreq.Call, selling bool) ([]Check, error) {
	f, err := r.facts(c)
	if err != nil {
		return nil, err
	}
	v, err := reqin.Decode(f.raw)
	if err != nil {
		return nil, err
	}
	cfg := adminreq.Object(v)
	if !selling && !sells(cfg) {
		idle := func(key string) Check {
			return Check{Key: key, Requirement: NotApplicable, State: Configured, Done: true, Detail: "This site does not sell anything"}
		}
		return []Check{idle("products"), f.domain(cfg), idle("payments"), r.email(f, cfg), idle("shipping"), idle("tax"), recoveryKit(c.Admin.IsInstallationAdmin, f.kit), offSiteBackup(cfg)}, nil
	}
	payments, err := r.payments(c.Context(), c.Store.StoreID, f, cfg)
	if err != nil {
		return nil, err
	}
	return []Check{f.products(), f.domain(cfg), payments, r.email(f, cfg), f.shipping(), f.tax(), recoveryKit(c.Admin.IsInstallationAdmin, f.kit), offSiteBackup(cfg)}, nil
}

// Failing names the required checks that stop a store from opening.
func Failing(checks []Check) (keys []string) {
	for _, x := range checks {
		if x.Requirement == Required && !x.Done {
			keys = append(keys, x.Key)
		}
	}
	return keys
}

func (f facts) products() Check {
	x := Check{Key: "products", Requirement: Recommended, State: Missing}
	switch {
	case f.sellable > 0:
		x.State, x.Done, x.Detail = Configured, true, "At least one active product can be bought"
	case f.active > 0:
		x.Detail = "The active products are sold out or have no enabled variant"
	case f.drafts > 0:
		x.Detail = "Only drafts so far. Set a product to active to sell it"
	default:
		x.Detail = "No products yet"
	}
	return x
}

func (f facts) domain(cfg obj) Check {
	hostnames, _ := adminreq.Value(cfg, "hostnames").([]any)
	if len(hostnames) == 0 && adminreq.TextAt(cfg, "storefrontUrl") == "" {
		return Check{Key: "domain", Requirement: Manual, State: Missing, Detail: "No storefront address set"}
	}
	return Check{Key: "domain", Requirement: Manual, State: Configured, Done: true, Detail: "Address set. SellRight does not check DNS or HTTPS: open it once yourself"}
}

// liveMethods are the providers that can take real money, with their names for the live mode.
var liveMethods = []struct{ provider, mode, test, name string }{{"stripe", "live", "test", "Stripe"}, {"nmi", "live", "test", "NMI"}, {"sezzle", "production", "sandbox", "Sezzle"}}

// atCheckout says why shoppers could not pay real money with a method now, and "" when they can. It asks what the storefront's
// list of payment methods asks (content.Config): the method is on, it runs on live keys, and those are complete.
func (r Readiness) atCheckout(ctx context.Context, storeID, currency string, method gateway.Method, config json.RawMessage) (missing string, err error) {
	if !gateway.Enabled(config, string(method)) {
		return "It is not active at checkout: turn it on", nil
	}
	if method == gateway.Stripe {
		if stripe.ModeFromConfig(config) != gateway.Live {
			return "Checkout still uses test keys: switch it to live", nil
		}
		service, err := stripe.New(r.DB, r.Key, r.Stripe, gateway.TestEndpoint{})
		if err != nil {
			return "", err
		}
		creds, err := service.Resolve(ctx, storeID, gateway.Live)
		if err != nil {
			return "", err
		}
		switch {
		case !creds.Configured(gateway.Live):
			return "Checkout has no live secret key", nil
		case !creds.Usable(gateway.Live):
			return "Checkout also needs the live publishable key", nil
		}
		return "", nil
	}
	account, err := r.Accounts.ForStore(ctx, storeID, method, config)
	switch {
	case err != nil: // for whatever reason; the storefront does not offer it either
		return "Checkout cannot use it: its live keys are not complete", nil
	case account.Mode != gateway.Live:
		return "Checkout still uses test keys: switch it to live", nil
	case method == gateway.NMI && account.TokenizationKey == "":
		return "Checkout also needs the live tokenization key", nil
	case method == gateway.Sezzle:
		address, _ := jsval.Text(jsval.Get(jsval.Parse(config), "storefrontUrl"))
		if why := sezzle.Serves(address, currency, account.Mode); why != nil {
			return why.Error(), nil
		}
	}
	return "", nil
}

// payments takes the method it knows most about. Publishing needs one that shoppers can pay real money with at checkout, and
// whose live keys passed their connection test or are the server's own. Test mode is for the preview.
func (r Readiness) payments(ctx context.Context, storeID string, f facts, cfg obj) (Check, error) {
	x := Check{Key: "payments", Requirement: Required, State: Missing, Detail: "No live payment method has passed its connection test yet"}
	rank := map[State]int{Missing: 0, Unavailable: 1, Configured: 2, Verified: 3}
	offer := func(state State, done bool, detail, at string) {
		if done && !x.Done || done == x.Done && rank[state] > rank[x.State] {
			x.State, x.Done, x.Detail, x.CheckedAt = state, done, detail, at
		}
	}
	tested := false
	for _, m := range liveMethods {
		at := adminreq.At(cfg, "payments", m.provider, m.mode, "verifiedAt")
		tested = tested || jsval.Truthy(adminreq.At(cfg, "payments", m.provider, m.test, "verifiedAt"))
		missing, err := r.atCheckout(ctx, storeID, f.currency, gateway.Method(m.provider), f.raw)
		if err != nil {
			return x, err
		}
		// Good keys that no shopper can pay with do not open a store.
		known := func(state State, detail, at string) {
			if missing != "" {
				state, detail, at = Configured, detail+". "+missing, ""
			}
			offer(state, missing == "", detail, at)
		}
		_, selected := r.Accounts.Selected(storeID, gateway.Method(m.provider), f.raw)
		server := selected == nil // the server's configuration holds the keys that checkout uses
		if m.provider == "stripe" {
			server = r.Stripe.Live.Configured(gateway.Live)
		}
		if jsval.Truthy(at) {
			changed, stored := f.secrets[m.provider+":"+m.mode]
			if m.provider == "sezzle" && !stored {
				changed = f.secrets["sezzle:live"]
			}
			if passed, current := stillProves(at, changed); current {
				known(Verified, m.name+" passed its live connection test", passed)
				continue
			} else if !server { // nothing is known of the keys that are there now
				offer(Configured, false, "The live "+m.name+" keys changed after their last connection test. Test them again", "")
				continue
			}
		}
		switch {
		case server && m.provider == "stripe":
			known(Configured, "The server's configuration holds the live Stripe keys. They have not been tested from here", "")
		case server:
			known(Configured, "The server's configuration holds the "+m.name+" account. It has not been tested from here", "")
		case m.provider != "stripe" && !errors.Is(selected, gateway.ErrNoSelection):
			offer(Unavailable, false, "The "+m.name+" account this store uses cannot be read from the server's configuration", "")
		}
	}
	if x.State == Missing && tested {
		x.Detail = "Only test mode is connected. Add a live payment method and test it to take real payments"
	}
	return x, nil
}

// stillProves reports whether a test that passed at at was made with the credentials that are stored now.
func stillProves(at any, changed time.Time) (passed string, current bool) {
	text, _ := at.(string)
	t, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return "", false
	}
	return text, !t.Before(changed.Truncate(time.Millisecond))
}

func (r Readiness) email(f facts, cfg obj) Check {
	x := Check{Key: "email", Requirement: Required, State: Missing, Detail: "Send a test email to verify delivery"}
	at := adminreq.At(cfg, "email", "verifiedAt")
	managed := r.SMTPHost != ""
	if !managed && savedRelay(cfg) == nil {
		return x // a test that passed through the server's relay says nothing once that is gone
	}
	if !managed && !jsval.Truthy(at) {
		x.State, x.Detail = Configured, "Mail settings are saved. Send a test email to verify delivery"
		return x
	}
	x.State, x.Done = Configured, managed
	var changed time.Time
	if !managed {
		if changed = f.secrets["smtp:"+relayMode]; f.mailChanged != nil && f.mailChanged.After(changed) {
			changed = *f.mailChanged
		}
	}
	switch passed, current := stillProves(at, changed); {
	case current:
		x.State, x.Done, x.Detail, x.CheckedAt = Verified, true, "A test email was delivered", passed
	case managed:
		x.Detail = "The server's configuration holds the mail settings. Send a test email to verify delivery"
	default:
		x.Detail = "The mail settings changed after the last test email. Send another one"
	}
	return x
}

func (f facts) shipping() Check {
	x := Check{Key: "shipping", Requirement: Recommended, State: Missing}
	switch {
	case f.shippingMethods > 0:
		x.State, x.Done, x.Detail = Configured, true, "At least one shipping method is enabled"
	case f.digital && !f.physical:
		x.Requirement, x.State, x.Done, x.Detail = NotApplicable, Configured, true, "Everything on sale is digital"
	case f.physical:
		x.Detail = "Physical products need a shipping method"
	default:
		x.Detail = "Add a shipping method if you will sell physical products"
	}
	return x
}

// tax is the owner's decision. A zone with a rate of zero is one, and so is no tax at all.
func (f facts) tax() Check {
	x := Check{Key: "tax", Requirement: Manual, State: Configured, Done: true}
	switch {
	case f.taxingZones > 0 || f.zones == 0 && f.taxRate > 0:
		x.Detail = "Tax is set"
	case f.zones > 0:
		x.Detail = "Tax is set to zero"
	default:
		x.State, x.Done, x.Detail = Missing, false, "No tax is charged. That is fine if you do not collect any"
	}
	return x
}

func recoveryKit(installationAdmin bool, at *time.Time) Check {
	x := Check{Key: "recoveryKit", Requirement: Required, State: Missing, Detail: "Not downloaded yet"}
	switch {
	case !installationAdmin:
		x.State, x.Detail = Unavailable, "An installation administrator downloads the recovery kit and publishes the store"
	case at != nil:
		x.State, x.Done, x.Detail, x.CheckedAt = Verified, true, "Downloaded", jsval.ISO(*at)
	}
	return x
}

// offSiteBackup is the owner's word: backups are the host's, and the API cannot see them.
func offSiteBackup(cfg obj) Check {
	if jsval.Truthy(adminreq.At(cfg, "checklist", "offsiteBackupConfirmed")) {
		return Check{Key: "offSiteBackup", Requirement: Manual, State: Configured, Done: true, Detail: "Confirmed by the owner. SellRight does not check it"}
	}
	return Check{Key: "offSiteBackup", Requirement: Manual, State: Missing, Detail: "Not yet confirmed. See: sellright backup --offsite"}
}

// Checklist is the answer of the setup checklist: every check under its key. shippingAndTax is the pair as one, as admin pages
// before shipping and tax were told apart read it.
func Checklist(checks []Check) obj {
	out := obj{}
	line := func(x Check) obj {
		var at any
		if x.CheckedAt != "" {
			at = x.CheckedAt
		}
		return obj{kv("ok", x.Done), kv("detail", x.Detail), kv("requirement", string(x.Requirement)), kv("state", string(x.State)),
			kv("blocksPublish", x.Requirement == Required && !x.Done), kv("checkedAt", at)}
	}
	for _, x := range checks {
		out.Add(x.Key, line(x))
	}
	set := func(key string) bool {
		return slices.ContainsFunc(checks, func(x Check) bool { return x.Key == key && x.Done && x.Requirement != NotApplicable })
	}
	pair := obj{kv("ok", set("shipping") || set("tax")), kv("detail", strings.Join([]string{detailOf(checks, "shipping"), detailOf(checks, "tax")}, ". "))}
	out.Add("shippingAndTax", pair)
	return out
}

func detailOf(checks []Check, key string) string {
	for _, x := range checks {
		if x.Key == key {
			return x.Detail
		}
	}
	return ""
}
