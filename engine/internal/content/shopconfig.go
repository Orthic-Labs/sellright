package content

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/sezzle"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/weburl"
)

type loyaltyTerms struct {
	Enabled                    bool                      `json:"enabled"`
	EarnRatePerDollar          int64                     `json:"earnRatePerDollar"`
	PointsPerDollarOff         int64                     `json:"pointsPerDollarOff"`
	MinRedeemPoints            int64                     `json:"minRedeemPoints"`
	MaxRedeemPercentOfSubtotal *int64                    `json:"maxRedeemPercentOfSubtotal"`
	ExpiryDays                 *int64                    `json:"expiryDays"`
	ReviewBonusPoints          int64                     `json:"reviewBonusPoints"`
	ReviewBonusVerifiedOnly    bool                      `json:"reviewBonusVerifiedOnly"`
	SignupBonusPoints          int64                     `json:"signupBonusPoints"`
	FirstOrderBonusPoints      int64                     `json:"firstOrderBonusPoints"`
	BirthdayBonusPoints        int64                     `json:"birthdayBonusPoints"`
	ProductMultipliers         []money.ProductMultiplier `json:"productMultipliers"`
}

// loyaltyFor is the public part of a store's points program, nil while it is off.
func loyaltyFor(config json.RawMessage) *loyaltyTerms {
	p := money.LoyaltySettingsFromConfig(config)
	if !p.Enabled {
		return nil
	}
	signup := p.SignupBonusPoints
	if signup < 0 || p.SignupBonusSince == nil || *p.SignupBonusSince == "" {
		signup = 0
	}
	return &loyaltyTerms{true, p.EarnRatePerDollar, p.PointsPerDollarOff, p.MinRedeemPoints, p.MaxRedeemPercentOfSubtotal, p.ExpiryDays, p.ReviewBonusPoints,
		p.ReviewBonusVerifiedOnly, signup, p.FirstOrderBonusPoints, p.BirthdayBonusPoints, p.ProductMultipliers}
}

var countryShape = regexp.MustCompile(`^[A-Za-z]{2}$`)

// phoneOptionalIn lists the countries where an order needs no phone number. nil: optional everywhere.
func phoneOptionalIn(config any) []string {
	list, _ := jsval.Get(config, "checkout", "phoneRequiredOutside").([]any)
	var out []string
	for _, v := range list {
		s, ok := jsval.Text(v)
		if s = jsnum.Trim(s); ok && countryShape.MatchString(s) {
			if s = jsval.Upper(s); !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

type nmiConfig struct {
	TokenizationKey string              `json:"tokenizationKey"`
	Mode            gateway.Mode        `json:"mode"`
	Environment     gateway.Environment `json:"environment"`
}

type checkoutConfig struct {
	PhoneRequiredOutside []string `json:"phoneRequiredOutside"`
}

type runtimeConfig struct {
	Checkout *checkoutConfig `json:"checkout,omitempty"`
	Gateways struct {
		NMI    *nmiConfig `json:"nmi"`
		Sezzle bool       `json:"sezzle"`
	} `json:"gateways"`
	Loyalty *loyaltyTerms `json:"loyalty"`
	Auth    struct {
		MagicLink       bool    `json:"magicLink"`
		Passkeys        bool    `json:"passkeys"`
		GoogleClientID  *string `json:"googleClientId"`
		AppleServicesID *string `json:"appleServicesId"`
		AfterSignInURL  *string `json:"afterSignInUrl"`
	} `json:"auth"`
	StripeMode           gateway.Mode `json:"stripeMode"`
	StripePublishableKey *string      `json:"stripePublishableKey"`
	StripeConfigured     bool         `json:"stripeConfigured"`
}

var errConfigType = errors.New("store config: googleClientId is not text")

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Config is GET /v1/shop/config: which payment and sign-in methods the storefront may offer, with their public keys.
func (s *Service) Config(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	ctx, config := r.Context(), jsval.Parse(st.Config)
	var out runtimeConfig
	// An account that cannot be used, for whatever reason, is not advertised.
	if gateway.Enabled(st.Config, string(gateway.NMI)) {
		if a, err := s.Accounts.ForStore(ctx, st.ID, gateway.NMI, st.Config); err == nil && a.TokenizationKey != "" {
			out.Gateways.NMI = &nmiConfig{a.TokenizationKey.Reveal(), a.Mode, a.Environment()} // public: the browser sends it to NMI
		}
	}
	if gateway.Enabled(st.Config, string(gateway.Sezzle)) {
		a, err := s.Accounts.ForStore(ctx, st.ID, gateway.Sezzle, st.Config)
		address, _ := jsval.Text(jsval.Get(config, "storefrontUrl"))
		out.Gateways.Sezzle = err == nil && sezzle.Serves(address, st.Currency, a.Mode) == nil
	}
	out.Loyalty = loyaltyFor(st.Config)
	out.Auth.MagicLink, out.Auth.Passkeys = s.SignIn.MagicLink, s.SignIn.Passkeys
	if b, ok := jsval.Get(config, "auth", "magicLink").(bool); ok {
		out.Auth.MagicLink = b
	}
	google := jsval.Get(config, "googleClientId")
	if _, ok := jsval.Text(google); google != nil && !ok {
		return errConfigType
	}
	if id, ok := jsval.Trimmed(google); ok {
		out.Auth.GoogleClientID = &id
	} else {
		out.Auth.GoogleClientID = nonEmpty(jsnum.Trim(s.SignIn.GoogleClientID))
	}
	if id, ok := jsval.Trimmed(jsval.Get(config, "auth", "appleServicesId")); ok {
		out.Auth.AppleServicesID = &id
	}
	// Checked again on the way out: the browser is sent there.
	if s, ok := jsval.Text(jsval.Get(config, "auth", "afterSignInUrl")); ok {
		if address, ok := weburl.Landing(s); ok {
			out.Auth.AfterSignInURL = &address
		}
	}
	out.StripeMode = stripe.ModeFromConfig(st.Config)
	creds, err := s.Stripe.Resolve(ctx, st.ID, out.StripeMode)
	if err != nil {
		return err
	}
	out.StripePublishableKey = nonEmpty(creds.Publishable(out.StripeMode))
	out.StripeConfigured = gateway.Enabled(st.Config, string(gateway.Stripe)) && creds.Usable(out.StripeMode)
	if countries := phoneOptionalIn(config); countries != nil {
		out.Checkout = &checkoutConfig{countries}
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

// StripeKey is GET /v1/shop/stripe-key.
func (s *Service) StripeKey(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	mode := stripe.ModeFromConfig(st.Config)
	creds, err := s.Stripe.Resolve(r.Context(), st.ID, mode)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		Key *string `json:"publishableKey"`
	}{nonEmpty(creds.Publishable(mode))})
}

type address struct {
	Street     string `json:"streetAddress"`
	Locality   string `json:"addressLocality"`
	Region     string `json:"addressRegion"`
	PostalCode string `json:"postalCode"`
	Country    string `json:"addressCountry"`
}

var webAddress = regexp.MustCompile(`(?i)^https?://`)

type social struct {
	Instagram *string `json:"instagram,omitempty"`
	Facebook  *string `json:"facebook,omitempty"`
	Twitter   *string `json:"twitter,omitempty"`
	TikTok    *string `json:"tiktok,omitempty"`
	YouTube   *string `json:"youtube,omitempty"`
}

type colors struct {
	Primary    string `json:"primary"`
	Secondary  string `json:"secondary"`
	Accent     string `json:"accent"`
	Background string `json:"background"`
	Surface    string `json:"surface"`
	Text       string `json:"text"`
	TextMuted  string `json:"textMuted"`
	Border     string `json:"border"`
}

type fonts struct {
	Display string `json:"display"`
	Body    string `json:"body"`
	Mono    string `json:"mono"`
}

type policyLine struct {
	Label string `json:"label"`
	Sub   string `json:"sub"`
}

type policies struct {
	Shipping policyLine `json:"shipping"`
	Returns  policyLine `json:"returns"`
	Payment  policyLine `json:"payment"`
}

type identity struct {
	StoreName    string   `json:"storeName"`
	LegalName    string   `json:"legalName"`
	Tagline      string   `json:"tagline"`
	SupportEmail string   `json:"supportEmail"`
	LogoText     string   `json:"logoText"`
	LogoImageURL *string  `json:"logoImageUrl"`
	OGImageURL   string   `json:"ogImageUrl"`
	Address      *address `json:"address"`
	Social       social   `json:"social"`
	Colors       colors   `json:"colors"`
	Fonts        fonts    `json:"fonts"`
	Currency     string   `json:"currency"`
	Locale       string   `json:"locale"`
	SiteOrigin   string   `json:"siteOrigin"`
	Published    bool     `json:"published"`
	Policies     policies `json:"policies"`
	Galleries    bool     `json:"galleries,omitempty"` // there are pictures to show under /galleries/
	Selling      *bool    `json:"selling,omitempty"`   // false for a site without cart, checkout and products; else absent
	Portfolio    bool     `json:"portfolio,omitempty"` // its home page is its galleries, whether it sells or not
}

// identityFor builds the public brand block. A store that never set one gets neutral values.
func identityFor(st *Store) identity {
	id := jsval.Get(jsval.Parse(st.Config), "identity")
	trimmed := func(key, def string) string {
		if s, ok := jsval.Trimmed(jsval.Get(id, key)); ok {
			return s
		}
		return def
	}
	exact := func(def string, keys ...string) string {
		if s, ok := jsval.Text(jsval.Get(id, keys...)); ok {
			return s
		}
		return def
	}
	account := func(key string) *string {
		// Shops link to it: an address stored before only web addresses were accepted is left out.
		if s, ok := jsval.Text(jsval.Get(id, "social", key)); ok && (s == "" || webAddress.MatchString(s)) {
			return &s
		}
		return nil
	}
	line := func(key, label, sub string) policyLine {
		return policyLine{exact(label, "policies", key, "label"), exact(sub, "policies", key, "sub")}
	}
	name := st.Name
	if name == "" {
		name = "Storefront Demo"
	}
	name = trimmed("storeName", name)
	tagline := "Quality products, delivered."
	if Portfolio(st.Config) {
		tagline = "Galleries and pictures."
	}
	// Unset, the address is the store's own one, which its mails link to.
	siteOrigin := "https://" + trimmed("domain", "localhost")
	if own, ok := jsval.Trimmed(jsval.Get(jsval.Parse(st.Config), "storefrontUrl")); ok && jsval.Get(id, "domain") == nil && webAddress.MatchString(own) {
		if u, err := url.Parse(own); err == nil && u.Host != "" {
			siteOrigin = strings.ToLower(u.Scheme) + "://" + u.Host
		}
	}
	out := identity{StoreName: name, LegalName: trimmed("legalName", name), Tagline: trimmed("tagline", tagline),
		SupportEmail: trimmed("supportEmail", "support@example.com"), LogoText: trimmed("logoText", name), LogoImageURL: nonEmpty(trimmed("logoImageUrl", "")),
		OGImageURL: trimmed("ogImageUrl", "/og-image.jpg"), Social: social{account("instagram"), account("facebook"), account("twitter"), account("tiktok"), account("youtube")},
		Colors: colors{exact("#18181b", "colors", "primary"), exact("#3f3f46", "colors", "secondary"), exact("#2563eb", "colors", "accent"), exact("#ffffff", "colors", "background"),
			exact("#f4f4f5", "colors", "surface"), exact("#18181b", "colors", "text"), exact("#71717a", "colors", "textMuted"), exact("#e4e4e7", "colors", "border")},
		Fonts: fonts{exact("Inter, system-ui, sans-serif", "fonts", "display"), exact("Inter, system-ui, sans-serif", "fonts", "body"),
			exact("ui-monospace, SFMono-Regular, monospace", "fonts", "mono")},
		Currency: st.Currency, Locale: trimmed("locale", "en"), SiteOrigin: trimmed("siteOrigin", siteOrigin), Published: Published(st.Config),
		Policies: policies{line("shipping", "Flat-Rate", "Shipping"), line("returns", "1 Week", "Defect Returns"), line("payment", "Secure", "Checkout")}}
	if out.Currency == "" {
		out.Currency = "USD"
	}
	if a := jsval.Get(id, "address"); jsval.Truthy(a) {
		part := func(key, def string) string {
			if v := jsval.Get(a, key); v != nil {
				return jsval.String(v)
			}
			return def
		}
		out.Address = &address{part("streetAddress", ""), part("addressLocality", ""), part("addressRegion", ""), part("postalCode", ""), part("addressCountry", "US")}
	}
	return out
}

// Identity is GET /v1/shop/identity. Unlike PublishGate it does not accept the preview cookie, as in the source.
func (s *Service) Identity(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	if !CanView(st.Config, linkToken(r)) {
		return errNotPublished
	}
	out := identityFor(st)
	out.Portfolio = Portfolio(st.Config)
	if sells := Selling(st.Config); !sells {
		out.Selling = &sells
	}
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "with recursive "+shownCollections+` select exists (select 1 from shown join collection_asset ca on ca.collection_id = shown.id where ca.store_id = $1)`, tx.StoreID()).Scan(&out.Galleries)
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}
