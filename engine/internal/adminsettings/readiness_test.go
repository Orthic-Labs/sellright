package adminsettings

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

type line struct {
	OK            bool    `json:"ok"`
	Detail        string  `json:"detail"`
	Requirement   string  `json:"requirement"`
	State         string  `json:"state"`
	BlocksPublish bool    `json:"blocksPublish"`
	CheckedAt     *string `json:"checkedAt"`
}

// checklist asks as the setup checklist does.
func (x *shop) checklist() map[string]line {
	x.t.Helper()
	was := x.h
	defer func() { x.h = was }()
	x.h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := x.s.desk.Route(adminreq.Input{}, func(c *call) error {
			checks, err := x.s.readiness().Checks(c)
			if err != nil {
				return err
			}
			return c.OK(Checklist(checks))
		})(w, r); err != nil {
			x.t.Error(err)
		}
	})
	_, body := x.ask("GET", "/", "")
	var out map[string]line
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		x.t.Fatalf("%v: %s", err, body)
	}
	return out
}

func (x *shop) is(key, requirement, state string, ok bool) {
	x.t.Helper()
	if got := x.checklist()[key]; got.Requirement != requirement || got.State != state || got.OK != ok {
		x.t.Errorf("%s: %+v, want %s %s %v", key, got, requirement, state, ok)
	}
}

// product adds one with a single variant and that much stock; returns the product.
func (x *shop) product(status, kind string, stock int) string {
	return x.texts(`with p as (insert into product (store_id, slug, name, status) values ($store, gen_random_uuid()::text, 'P', '` + status + `') returning id),
		v as (insert into product_variant (store_id, product_id, sku, name, price, fulfillment_type) select $store, id, gen_random_uuid()::text, 'V', 100, '` + kind + `' from p returning id, product_id),
		k as (insert into stock (variant_id, store_id, on_hand) select id, $store, ` + itoa(int64(stock)) + ` from v)
		select product_id::text from v`)[0]
}

// administrator hands the installation to this store's owner: it has one administrator at a time.
func (x *shop) administrator() {
	x.texts("update admin_user set is_installation_admin = false where is_installation_admin returning id::text")
	x.texts("update admin_user set is_installation_admin = true, recovery_kit_downloaded_at = now() where id = (select admin_user_id from admin_user_store where store_id = $store limit 1) returning id::text")
}

func TestReadinessOfAPhysicalStore(t *testing.T) {
	x := newShop(t, "ready-physical", "{}")
	x.is("products", "recommended", "missing", false)
	x.is("shipping", "recommended", "missing", false)
	id := x.product("draft", "physical", 5)
	x.is("products", "recommended", "missing", false) // a draft cannot be bought
	if d := x.checklist()["products"].Detail; !strings.Contains(d, "draft") {
		t.Errorf("a store of drafts hears %q", d)
	}
	x.texts("update product set status = 'active' where id = '" + id + "' returning id::text")
	x.is("products", "recommended", "configured", true)
	x.texts("update stock set allocated = 5 where store_id = $store returning variant_id::text")
	x.is("products", "recommended", "missing", false) // everything is promised to someone
	x.texts("update stock set incoming = 1 where store_id = $store returning variant_id::text")
	x.is("products", "recommended", "configured", true)
	x.texts("update product_variant set enabled = false where store_id = $store returning id::text")
	x.is("products", "recommended", "missing", false)
	x.texts("insert into shipping_method (store_id, code, name, calculator, enabled) values ($store, 'a', 'A', '{}', false) returning id::text")
	x.is("shipping", "recommended", "missing", false)
	x.texts("update shipping_method set enabled = true where store_id = $store returning id::text")
	x.is("shipping", "recommended", "configured", true)
}

func TestADigitalStoreNeedsNoShipping(t *testing.T) {
	x := newShop(t, "ready-digital", "{}")
	x.product("active", "license", 0)
	x.is("products", "recommended", "configured", true) // it needs no stock
	x.is("shipping", "not_applicable", "configured", true)
	x.product("draft", "physical", 0)
	x.is("shipping", "not_applicable", "configured", true) // not on sale yet
	x.product("active", "physical", 1)
	x.is("shipping", "recommended", "missing", false)
}

func TestTaxIsTheOwnersDecision(t *testing.T) {
	x := newShop(t, "ready-tax", "{}")
	x.is("tax", "manual", "missing", false)
	x.texts("insert into tax_zone (store_id, name, countries, rate) values ($store, 'Zero', '{US}', 0) returning id::text")
	x.is("tax", "manual", "configured", true)
	if d := x.checklist()["tax"].Detail; !strings.Contains(d, "zero") {
		t.Errorf("a rate of zero reads %q", d)
	}
	x.is("shipping", "recommended", "missing", false) // tax alone does not stand for shipping
	if !x.checklist()["shippingAndTax"].OK {
		t.Error("the pair of older admin pages lost its meaning")
	}
}

// The checklist names as blocking exactly what publishing refuses with.
func TestPublishingObeysTheChecklist(t *testing.T) {
	x := newShop(t, "ready-publish", "{}")
	agree := func(want ...string) {
		t.Helper()
		var blocking []string
		for key, l := range x.checklist() {
			if l.BlocksPublish {
				blocking = append(blocking, key)
			}
		}
		slices.Sort(blocking)
		code, body := x.ask("PATCH", "/v1/admin/settings/publish", `{"published":true}`)
		var refused struct{ Failing []string }
		_ = json.Unmarshal([]byte(body), &refused)
		slices.Sort(refused.Failing)
		if !slices.Equal(blocking, want) || !slices.Equal(refused.Failing, want) || (code == 200) != (len(want) == 0) {
			t.Errorf("the checklist blocks on %v, publishing (%d) on %v, want %v", blocking, code, refused.Failing, want)
		}
	}
	agree("email", "payments", "recoveryKit")
	x.is("recoveryKit", "required", "unavailable", false) // this owner does not run the installation
	x.administrator()
	x.is("recoveryKit", "required", "verified", true)
	x.want(200, "", "PUT", "/v1/admin/payments/settings/stripe/test", `{"fields":{"secretKey":"sk_test_synthetic1111"}}`)
	x.w.Answer(http.StatusOK, `{"id":"acct_1","livemode":false}`, 1)
	x.ask("POST", "/v1/admin/payments/settings/stripe/test/verify", "")
	agree("email", "payments") // a test account takes no money
	x.texts(`update store set config = config || '{"email":{"smtp":{"preset":"custom","host":"smtp.example.com","port":587,"secure":false},"verifiedAt":"2099-01-01T00:00:00.000Z"},"payments":{"nmi":{"live":{"verifiedAt":"2099-01-01T00:00:00.000Z"}}}}' where id = $store returning id::text`)
	agree("payments") // tested once, and no shopper can pay with it
	x.sellsWithNMI()
	agree() // no product, shipping, tax, domain or backup, and still its owner may open it
}

// A site that does not sell opens without products and payments, and cannot start to sell in public without them.
func TestASiteThatDoesNotSell(t *testing.T) {
	x := newShop(t, "ready-portfolio", `{"published":false,"email":{"smtp":{"preset":"custom","host":"smtp.example.com","port":587,"secure":false},"verifiedAt":"2099-01-01T00:00:00.000Z"}}`)
	x.administrator()
	const publish, selling = "/v1/admin/settings/publish", "/v1/admin/settings/selling"
	x.want(409, `"failing":["payments"]`, "PATCH", publish, `{"published":true}`)
	if _, body := x.ask("GET", "/v1/admin/settings/identity", ""); strings.Contains(body, "selling") {
		t.Errorf("a shop that sells says so: %s", body)
	}
	x.want(200, `{"selling":false}`, "PATCH", selling, `{"selling":false}`)
	x.want(200, `"selling":false`, "GET", "/v1/admin/settings/identity", "")
	for _, key := range []string{"products", "payments", "shipping", "tax"} {
		x.is(key, "not_applicable", "configured", true)
	}
	x.want(200, "", "PATCH", selling, `{"selling":true}`) // in private it may
	x.want(200, "", "PATCH", selling, `{"selling":false}`)
	x.want(200, `"published":true`, "PATCH", publish, `{"published":true}`)
	x.want(409, `"failing":["payments"]`, "PATCH", selling, `{"selling":true}`)
	x.want(400, "", "PATCH", selling, `{"selling":"no"}`)
	x.sellsWithNMI()
	x.texts(`update store set config = jsonb_set(config, '{payments,nmi,live}', coalesce(config#>'{payments,nmi,live}', '{}') || '{"verifiedAt":"2099-01-01T00:00:00.000Z"}') where id = $store returning id::text`)
	x.want(200, `{"selling":true}`, "PATCH", selling, `{"selling":true}`)
}

// A portfolio stays one when it starts to sell, until it is told to be a shop.
func TestAPortfolioThatSells(t *testing.T) {
	x := newShop(t, "portfolio-prints", `{"published":false}`)
	const identity, selling = "/v1/admin/settings/identity", "/v1/admin/settings/selling"
	for _, step := range []struct {
		body             string
		sells, portfolio bool
	}{
		{`{"selling":false}`, false, true},
		{`{"selling":true}`, true, false}, // nobody said what it is
		{`{"selling":false,"portfolio":true}`, false, true},
		{`{"selling":true}`, true, true},
		{`{"selling":true,"portfolio":false}`, true, false},
		{`{"selling":true,"portfolio":true}`, true, true},
	} {
		x.want(200, "", "PATCH", selling, step.body)
		_, body := x.ask("GET", identity, "")
		if strings.Contains(body, `"selling":false`) == step.sells || strings.Contains(body, `"portfolio":true`) != step.portfolio {
			t.Errorf("%s: %s", step.body, body)
		}
	}
	x.want(400, "", "PATCH", selling, `{"selling":true,"portfolio":"yes"}`)
	x.want(400, "", "PATCH", selling, `{"portfolio":true}`)
}

// sellsWithNMI gives checkout everything it needs to take real money through NMI.
func (x *shop) sellsWithNMI() {
	x.t.Helper()
	x.want(200, "", "PUT", "/v1/admin/payments/settings/nmi/live", `{"fields":{"securityKey":"nmi_synthetic1111","tokenizationKey":"tok_synthetic4444"}}`)
	x.want(200, "", "PATCH", "/v1/admin/settings/payments", `{"nmi":{"enabled":true,"mode":"live"}}`)
}

// Live keys that passed their test do not open a store while checkout runs on test keys or does not offer the method.
func TestAStoreOpensOnlyWithALiveMethodAtCheckout(t *testing.T) {
	x := newShop(t, "ready-live-checkout", `{"email":{"smtp":{"preset":"custom","host":"smtp.example.com","port":587,"secure":false},"verifiedAt":"2099-01-01T00:00:00.000Z"},"stripe":{"mode":"test"}}`)
	x.administrator()
	refused := func(why string) {
		t.Helper()
		if got := x.checklist()["payments"]; got.OK || !got.BlocksPublish || !strings.Contains(got.Detail, why) {
			t.Errorf("payments: %+v, want it to block with %q", got, why)
		}
		x.want(409, `"failing":["payments"]`, "PATCH", "/v1/admin/settings/publish", `{"published":true}`)
	}
	opens := func() {
		t.Helper()
		x.want(200, `"published":true`, "PATCH", "/v1/admin/settings/publish", `{"published":true}`)
		x.want(200, `"published":false`, "PATCH", "/v1/admin/settings/publish", `{"published":false}`)
	}
	x.want(200, "", "PATCH", "/v1/admin/settings/payments", `{"stripe":true}`)
	x.want(200, "", "PUT", "/v1/admin/payments/settings/stripe/live", `{"fields":{"secretKey":"sk_live_synthetic1111"}}`)
	x.w.Answer(http.StatusOK, `{"object":"balance","livemode":true}`, 1)
	x.want(200, `{"ok":true}`, "POST", "/v1/admin/payments/settings/stripe/live/verify", "{}")

	refused("Checkout still uses test keys")
	x.want(200, `"token":"`, "POST", "/v1/admin/settings/preview-token", "{}") // the preview works in test mode

	x.want(200, "", "PATCH", "/v1/admin/settings/payments/stripe-mode", `{"mode":"live"}`)
	refused("live publishable key")
	x.want(200, "", "PUT", "/v1/admin/payments/settings/stripe/live", `{"fields":{"publishableKey":"pk_live_synthetic2222"}}`)
	x.is("payments", "required", "verified", true) // the public key is not what was tested
	opens()

	x.want(200, "", "PATCH", "/v1/admin/settings/payments", `{"stripe":false}`)
	refused("not active at checkout")

	// Another provider that does take real money is enough, whatever Stripe does.
	x.want(200, "", "PATCH", "/v1/admin/settings/payments", `{"stripe":true}`)
	x.want(200, "", "PUT", "/v1/admin/payments/settings/stripe/test", `{"fields":{"secretKey":"sk_test_synthetic3333"}}`)
	x.want(200, "", "PATCH", "/v1/admin/settings/payments/stripe-mode", `{"mode":"test"}`)
	refused("Checkout still uses test keys")
	x.sellsWithNMI()
	x.w.Answer(http.StatusOK, "<nm_response></nm_response>", 1)
	x.want(200, `{"ok":true}`, "POST", "/v1/admin/payments/settings/nmi/live/verify", "{}")
	opens()
}

// Sezzle turns every order of such a store away, so it must not open the store either.
func TestSezzleNeedsDollarsAndAnHTTPSAddress(t *testing.T) {
	const live = `{"storefrontUrl":%s,"payments":{"sezzle":{"enabled":true,"mode":"live","production":{"verifiedAt":"2099-01-01T00:00:00.000Z"}}}}`
	for i, c := range []struct {
		address, currency, why string
		ok                     bool
	}{{`"https://shop.example"`, "USD", "passed its live connection test", true}, {`"https://shop.example"`, "EUR", "US dollars only", false},
		{`null`, "USD", "https address", false}, {`"http://localhost:4100"`, "USD", "https address", false}} {
		x := newShop(t, "ready-sezzle-"+itoa(int64(i)), strings.Replace(live, "%s", c.address, 1))
		x.texts("update store set currency = '" + c.currency + "' where id = $store returning id::text")
		x.want(200, "", "PUT", "/v1/admin/payments/settings/sezzle/production", `{"fields":{"publicKey":"pub_synthetic","privateKey":"priv_synthetic"}}`)
		if got := x.checklist()["payments"]; got.OK != c.ok || !strings.Contains(got.Detail, c.why) {
			t.Errorf("%s %s: %+v", c.address, c.currency, got)
		}
	}
}

// STRIPE_SECRET_KEY alone stands for both modes: a test key there is no live key.
func TestATestKeyOfTheServerIsNoLiveKey(t *testing.T) {
	x := newShop(t, "ready-legacy-key", `{"payments":{"stripe":true},"stripe":{"mode":"live"}}`)
	x.s.Stripe.Live.SecretKey = "sk_test_synthetic"
	if got := x.checklist()["payments"]; got.OK || strings.Contains(got.Detail, "holds the live") {
		t.Errorf("%+v", got)
	}
}

// The time a key was saved is this program's, as the time of its test is: the database's clock may run ahead.
func TestSavingAndTestingAKeyUseOneClock(t *testing.T) {
	x := newShop(t, "ready-clock", "{}")
	early := time.Now().Add(-time.Hour)
	x.s.now = func() time.Time { return early }
	x.sellsWithNMI()
	x.w.Answer(http.StatusOK, "<nm_response></nm_response>", 1)
	x.want(200, `{"ok":true}`, "POST", "/v1/admin/payments/settings/nmi/live/verify", "")
	x.is("payments", "required", "verified", true)
}

func TestAPassedTestBelongsToTheKeysItWasMadeWith(t *testing.T) {
	x := newShop(t, "ready-rotation", "{}")
	x.sellsWithNMI()
	now := time.Now()
	x.s.now = func() time.Time { return now }
	x.want(200, "", "PUT", "/v1/admin/payments/settings/nmi/live", `{"fields":{"securityKey":"nmi_synthetic1111"}}`)
	now = time.Now().Add(time.Minute)
	x.w.Answer(http.StatusOK, "<nm_response></nm_response>", 1)
	x.want(200, `{"ok":true}`, "POST", "/v1/admin/payments/settings/nmi/live/verify", "")
	x.is("payments", "required", "verified", true)
	if at := x.checklist()["payments"].CheckedAt; at == nil {
		t.Error("the time of the test is missing")
	}
	now = now.Add(time.Minute)
	x.want(200, "", "PUT", "/v1/admin/payments/settings/nmi/live", `{"fields":{"privateKey":"hook_synthetic3333"}}`)
	x.is("payments", "required", "verified", true) // the webhook's secret is not what was tested
	x.want(200, "", "PUT", "/v1/admin/payments/settings/nmi/live", `{"fields":{"securityKey":"nmi_synthetic2222"}}`)
	x.is("payments", "required", "configured", false) // nothing is known of the new key
	x.administrator()
	x.want(409, `"payments"`, "PATCH", "/v1/admin/settings/publish", `{"published":true}`)
	if got := x.checklist()["payments"]; got.CheckedAt != nil || !strings.Contains(got.Detail, "changed") {
		t.Errorf("after new keys: %+v", got)
	}
}

func TestEmailIsVerifiedByADeliveryWithTheCurrentSettings(t *testing.T) {
	x := newShop(t, "ready-email", "{}")
	x.is("email", "required", "missing", false)
	x.want(200, "", "PUT", "/v1/admin/email/settings", `{"preset":"custom","host":"smtp.example.com","user":"u","credential":"synthetic"}`)
	x.is("email", "required", "configured", false)
	x.want(200, `"delivered":true`, "POST", "/v1/admin/email/settings/test-send", `{"to":"owner@example.com"}`)
	x.is("email", "required", "verified", true)
	x.texts("update audit_log set at = now() + interval '1 hour' where store_id = $store and data->>'section' = 'email_smtp' returning id::text") // a later change of the relay
	x.is("email", "required", "configured", false)
	x.s.SMTPHost = "relay.example.com"
	x.texts("update store set config = config - 'email' where id = $store returning id::text")
	x.is("email", "required", "configured", true) // the server's own relay counts, and nothing says it was tested
	x.want(200, `"delivered":true`, "POST", "/v1/admin/email/settings/test-send", `{"to":"owner@example.com"}`)
	x.is("email", "required", "verified", true)
	x.s.SMTPHost = "" // the server's relay is gone, and the store has none
	x.is("email", "required", "missing", false)
}

// The time of a change and that of a test are both this program's: the database's clock may be ahead or behind.
func TestMailSettingsAndTheirTestUseOneClock(t *testing.T) {
	for name, skew := range map[string]time.Duration{"behind": -time.Hour, "ahead": time.Hour} {
		x := newShop(t, "ready-mail-clock-"+name, "{}")
		now := time.Now().Add(skew)
		x.s.now = func() time.Time { return now }
		save := func(from string) { // without the credential, which has a time of its own
			x.want(200, "", "PUT", "/v1/admin/email/settings", `{"preset":"custom","host":"smtp.example.com","user":"u","from":"`+from+`"}`)
		}
		x.want(200, "", "PUT", "/v1/admin/email/settings", `{"preset":"custom","host":"smtp.example.com","user":"u","credential":"synthetic"}`)
		now = now.Add(time.Second)
		x.want(200, `"delivered":true`, "POST", "/v1/admin/email/settings/test-send", `{"to":"owner@example.com"}`)
		x.is("email", "required", "verified", true)
		now = now.Add(time.Second)
		save("shop@example.com")
		x.is("email", "required", "configured", false)
	}
}

// Keys can be tried before they are saved: nothing is stored, and the pass of the saved ones stays.
func TestCandidateKeysAreOnlyTried(t *testing.T) {
	x := newShop(t, "ready-candidate", "{}")
	const verify = "/v1/admin/payments/settings/nmi/live/verify"
	state := func() string {
		return x.texts("select config::text || (select count(*) from store_secret where store_id = $store) from store where id = $store")[0]
	}
	x.w.Answer(http.StatusOK, "<nm_response></nm_response>", 1)
	before := state()
	x.want(200, `{"ok":true,"tested":"candidate"}`, "POST", verify, `{"fields":{"securityKey":"nmi_new-synthetic"}}`)
	if state() != before {
		t.Error("trying a key changed the store")
	}
	x.want(200, "", "PUT", "/v1/admin/payments/settings/nmi/live", `{"fields":{"securityKey":"nmi_saved-synthetic"}}`)
	x.w.Answer(http.StatusOK, "<nm_response></nm_response>", 1)
	x.want(200, `{"ok":true}`, "POST", verify, "{}")
	before = state()
	x.w.Answer(http.StatusOK, "<nm_response>Authentication Failed</nm_response>", 1)
	x.want(200, `"ok":false,"error":"NMI rejected the security key","tested":"candidate"`, "POST", verify, `{"fields":{"securityKey":"nmi_wrong-synthetic"}}`)
	if state() != before {
		t.Error("a refused candidate took the pass of the saved key away")
	}
	x.want(400, "unknown field", "POST", verify, `{"fields":{"secretKey":"x"}}`)
	x.want(400, "VALIDATION_ERROR", "POST", verify, `{"fields":{"securityKey":""}}`)
	if seen := strings.Join(x.texts("select data::text from audit_log where store_id = $store"), " "); strings.Contains(seen, "synthetic") {
		t.Error("a key is in the audit log")
	}
}

func TestThePreviewLeadsToTheStoresOwnShop(t *testing.T) {
	testdb.Reset(t)
	x := newShop(t, "preview-own", "{}")
	const identity, issue = "/v1/admin/settings/identity", "/v1/admin/settings/preview-token"
	set := func(address, hosts string) {
		x.texts(`update store set config = jsonb_strip_nulls(jsonb_build_object('storefrontUrl', nullif('` + address + `', ''), 'hostnames', '` + hosts + `'::jsonb)) where id = $store returning id::text`)
	}
	x.want(200, `"storefront":{"kind":"external","url":"https://store.example.com","reason":null}`, "GET", identity, "") // the only store has the installation's address
	x.want(200, `"previewUrl":"https://store.example.com/?preview_token=`, "POST", issue, "")

	x.s.AdminURL = "https://store.example.com" // installed without a storefront
	x.want(200, `"storefront":{"kind":"none","url":null,"reason":"admin_address"}`, "GET", identity, "")
	x.want(200, `"previewUrl":null`, "POST", issue, "")
	set("https://store.example.com/shop", `[]`)
	x.want(200, `"reason":"admin_address"`, "GET", identity, "")
	x.s.AdminURL = "https://store.example.com/admin" // the admin below the shop
	set("https://store.example.com", `[]`)
	x.want(200, `"kind":"external"`, "GET", identity, "")

	newShop(t, "preview-other", `{"hostnames":["other.example.org"]}`)
	set("", `[]`)
	x.want(200, `"storefront":{"kind":"none","url":null,"reason":"not_configured"}`, "GET", identity, "") // whose is the installation's address now?
	set("https://www.other.example.org", `[]`)
	x.want(200, `"storefront":{"kind":"none","url":null,"reason":"other_store"}`, "GET", identity, "")
	x.want(200, `"previewUrl":null`, "POST", issue, "")
	set("https://mine.example.org", `["mine.example.org"]`)
	x.want(200, `"previewUrl":"https://mine.example.org/?preview_token=`, "POST", issue, "")
	x.s.StorefrontDomains = "other.example.org, Mine.example.org"
	x.want(200, `"storefront":{"kind":"bundled","url":"https://mine.example.org","reason":null}`, "GET", identity, "")
}
