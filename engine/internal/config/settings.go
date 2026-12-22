package config

import (
	"errors"
	"fmt"
	"math"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// Lookup reads one setting. set is false when the environment does not name it.
type Lookup func(name string) (value string, set bool)

// Setting is one environment variable of the TypeScript engine's schema (packages/api/src/env.ts), with its rule. Every
// one of them is checked at startup, also those of parts this engine does not serve yet: an environment one engine
// refuses must not start the other.
type Setting struct {
	Name string
	// Blank reads a value of only spaces as not set, which is how a compose file passes an absent variable.
	Blank bool
	valid func(string) bool
}

func number(ok func(float64) bool) func(string) bool {
	return func(v string) bool {
		n, valid := jsnum.Number(v)
		return valid && !math.IsInf(n, 0) && ok(n)
	}
}

func whole(lo, hi float64) func(string) bool {
	return number(func(n float64) bool { _, safe := jsnum.SafeInteger(n); return safe && n >= lo && n <= hi })
}

func oneOf(values ...string) func(string) bool {
	return func(v string) bool { return slices.Contains(values, v) }
}

var (
	anyText   = func(string) bool { return true }
	named     = func(v string) bool { return jsnum.Trim(v) != "" }
	positive  = number(func(n float64) bool { return n > 0 })
	notNeg    = number(func(n float64) bool { return n >= 0 })
	count     = whole(1, jsnum.MaxSafeInteger)
	countZero = whole(0, jsnum.MaxSafeInteger)
	flag      = oneOf("0", "1")
	truth     = oneOf("true", "false")

	emailShape    = regexp.MustCompile(`^(?:[A-Za-z0-9_'+\-]+\.)*[A-Za-z0-9_'+\-]*[A-Za-z0-9_+-]@(?:[A-Za-z0-9][A-Za-z0-9\-]*\.)+[A-Za-z]{2,}$`)
	headerShape   = regexp.MustCompile(`^[a-z0-9-]+$`)
	currencyShape = regexp.MustCompile(`^[A-Za-z]{3}$`)
	cidrShape     = regexp.MustCompile(`^([^/\s]+)(?:/(\d{1,3}))?$`)
)

func isURL(v string) bool {
	u, err := url.Parse(jsnum.Trim(v))
	if err != nil || u.Scheme == "" {
		return false
	}
	if u.Scheme == "http" || u.Scheme == "https" {
		return u.Hostname() != ""
	}
	return true
}

func isIP(v string) bool {
	_, err := netip.ParseAddr(v)
	return err == nil
}

func selfIPs(v string) bool {
	if jsnum.Trim(v) == "" {
		return true
	}
	for _, a := range strings.Split(v, ",") {
		if a = jsnum.Trim(a); !isIP(a) || strings.Contains(a, "%") {
			return false
		}
	}
	return true
}

func cidrs(v string) bool {
	for _, a := range strings.Split(v, ",") {
		if a = jsnum.Trim(a); a == "" {
			continue
		}
		m := cidrShape.FindStringSubmatch(a)
		if m == nil || !isIP(m[1]) {
			return false
		}
		addr, _ := netip.ParseAddr(m[1])
		bits, _ := jsnum.Number(m[2])
		if m[2] != "" && int(bits) > addr.BitLen() {
			return false
		}
	}
	return true
}

func plain(ok func(string) bool, names ...string) (out []Setting) {
	for _, n := range names {
		out = append(out, Setting{n, false, ok})
	}
	return out
}

func blankable(ok func(string) bool, names ...string) (out []Setting) {
	for _, n := range names {
		out = append(out, Setting{n, true, ok})
	}
	return out
}

// Settings is the schema.
func Settings() []Setting {
	return slices.Concat(
		plain(oneOf("development", "test", "production"), "NODE_ENV"),
		plain(isURL, "DATABASE_URL", "DATABASE_URL_NONOWNER", "STOREFRONT_URL", "SOURCE_DATABASE_URL"),
		blankable(isURL, "ADMIN_PUBLIC_URL", "ADMIN_HANDOFF_ISSUER"),
		plain(count, "PORT", "PGPOOL_MAX", "PGJOBS_POOL_MAX", "PGLOCKS_POOL_MAX", "PGADVISORY_LOCK_WAIT_MS", "PGADVISORY_WORKFLOW_ALARM_MS", "PG_CONNECTION_BUDGET", "SMTP_PORT",
			"CART_TTL_DAYS", "CART_ABANDON_HOURS", "CART_RETENTION_DAYS", "ENTITLEMENT_TTL_SECONDS", "JOBS_CONCURRENCY", "JOBS_CRITICAL_CONCURRENCY", "JOBS_PASS_DEADLINE_MS",
			"JOBS_FAST_INTERVAL_MS", "JOBS_AUTO_DELIVER_DAYS", "JOBS_RELEASE_STALE_TTL_MIN", "JOBS_PURGE_CANCELLED_HOURS", "JOBS_TRASH_ABANDONED_MINUTES", "PAYMENT_INTENT_DEADLINE_MIN",
			"JOBS_WEBHOOK_REAPER_GRACE_MIN", "JOBS_PROCESSED_EVENT_REAPER_RETENTION_DAYS", "JOBS_GATEWAY_RECOVERY_AGE_MIN", "JOBS_GATEWAY_RECOVERY_MAX_ATTEMPTS", "SEZZLE_SESSION_EXPIRY_MIN",
			"API_BODY_LIMIT_BYTES", "ADMIN_AUTH_ACCOUNT_MAX_FAILURES", "ADMIN_AUTH_IP_MAX_FAILURES"),
		plain(countZero, "PGPOOL_IDLE_TIMEOUT_MS", "PGPOOL_CONNECTION_TIMEOUT_MS", "ADMIN_AGENT_TOKEN_TTL_DAYS"),
		plain(whole(1000, 600_000), "SHUTDOWN_TIMEOUT_MS"),
		blankable(whole(1, 16), "PGADVISORY_POOL_MAX"),
		plain(positive, "SESSION_TTL_DAYS", "SESSION_RENEW_WINDOW_DAYS", "MAGIC_LINK_TTL_MINUTES", "ADMIN_SESSION_TTL_DAYS"),
		plain(notNeg, "ADMIN_SESSION_IDLE_HOURS"),
		blankable(flag, "PG_CONNECTION_BUDGET_ENFORCE"),
		plain(flag, "ALLOW_FORCE_TRUNCATE", "CATALOG_MANIFEST_JOBS_ENABLED", "STOREKIT_ONLINE_CHECKS", "STOREKIT_ALLOW_SANDBOX", "JOBS_ENABLED", "JOBS_PUSH_ENABLED", "JOBS_AUTO_DELIVER_APPLY",
			"JOBS_SESSION_REAPER_APPLY", "JOBS_OUTBOX_RETENTION_APPLY", "JOBS_RELEASE_STALE_APPLY", "OPENAI_CAPI_VALIDATE_ONLY", "VERACORE_ORDERS_APPLY", "VERACORE_TRACKING_APPLY",
			"VERACORE_STOCK_APPLY", "VERACORE_SEND_PRICES", "JOBS_PURGE_CANCELLED_APPLY", "JOBS_TRASH_ABANDONED_APPLY", "JOBS_WEBHOOK_REAPER_APPLY", "JOBS_PROCESSED_EVENT_REAPER_APPLY",
			"JOBS_GATEWAY_RECOVERY_APPLY", "BEHIND_CLOUDFLARE", "ADMIN_TOTP_SEAL_EXISTING", "PASSKEYS_ENABLED", "DEBUG_ERRORS"),
		blankable(truth, "SMTP_ENABLED", "SESSION_RENEWABLE", "MAGIC_LINK_ENABLED", "TURNSTILE_DISABLED", "FUNCTIONAL_CHECK_FORCE_FAIL"),
		blankable(oneOf("off", "loopback", "admin"), "METRICS_ACCESS"),
		plain(oneOf("postgres", "memory"), "RATE_LIMIT_BACKEND"),
		plain(oneOf("production", "sandbox"), "APNS_DEFAULT_ENVIRONMENT"),
		plain(oneOf("off", "privileged", "all"), "ADMIN_REQUIRE_TOTP"),
		blankable(func(v string) bool { return headerShape.MatchString(jsnum.Lower(jsnum.Trim(v))) }, "METRICS_REQUEST_START_HEADER"),
		plain(named, "PGAPPNAME", "DEV_DEFAULT_STORE_SLUG", "APPS_DEVICE_HEADER", "APPS_LICENSE_HEADER"),
		plain(selfIPs, "OUTBOUND_SELF_IPS"),
		blankable(cidrs, "TRUSTED_PROXY_CIDRS"),
		blankable(func(v string) bool { return jsnum.Len(v) >= 32 }, "CACHE_ADMIN_TOKEN"),
		blankable(emailShape.MatchString, "SMTP_FROM", "GMAIL_USER", "FROM_EMAIL", "ADMIN_EMAIL"),
		plain(emailShape.MatchString, "CONTACT_EMAIL"),
		blankable(currencyShape.MatchString, "BOOTSTRAP_STORE_CURRENCY"),
		plain(anyText, "HOST", "ASSET_DIR", "MAINTENANCE_FLAG_FILE", "DOWNLOAD_DIR", "DOWNLOAD_URL_SECRET", "ARTIFACT_EXTERNAL_HOST_ALLOWLIST", "STRIPE_SECRET_KEY", "STRIPE_WEBHOOK_SECRET",
			"STRIPE_PUBLISHABLE_KEY", "STRIPE_SECRET_KEY_TEST", "STRIPE_SECRET_KEY_LIVE", "STRIPE_WEBHOOK_SECRET_TEST", "STRIPE_WEBHOOK_SECRET_LIVE", "STRIPE_PUBLISHABLE_KEY_TEST",
			"STRIPE_PUBLISHABLE_KEY_LIVE", "SELLRIGHT_MASTER_KEY", "GATEWAY_ACCOUNTS_JSON", "GOOGLE_CLIENT_ID", "MAGIC_LINK_PATH", "CONTACT_FORM_SECRET", "LICENSING_HMAC_SECRET", "COOKIE_SECRET",
			"TURNSTILE_SECRET_KEY", "CATALOG_DIR", "STORE_SLUG", "TRUSTED_PROXY_HEADER", "FORBIDDEN_SENDER_DOMAINS", "STORE_HOST_STRIP_PREFIXES", "APPS_APP_KEY_HEADERS"),
		blankable(anyText, "SMTP_HOST", "SMTP_USER", "SMTP_PASS", "EMAIL_PASS", "EMAIL_FROM_BY_APP", "EMAIL_NAME_BY_APP", "STOREFRONT_URL_BY_APP", "STOREFRONT_ORIGIN_BY_STORE", "CLOUDFLARE_ZONE_ID",
			"CLOUDFLARE_ZONE_ID_BY_APP", "CLOUDFLARE_API_TOKEN", "CLOUDFLARE_API_TOKEN_BY_APP", "STOREFRONT_HOSTS_BY_STORE", "CLOUDFLARE_ZONE_ID_BY_HOST", "APPLE_CLIENT_IDS", "ADMIN_PASSWORD",
			"BOOTSTRAP_STORE_SLUG", "FUNCTIONAL_CHECK_STORE_SLUG", "BOOTSTRAP_STORE_NAME", "BOOTSTRAP_STORE_HOSTNAMES", "BOOTSTRAP_STORE_URL", "APNS_KEY_P8", "APNS_KEY_ID", "APNS_TEAM_ID", "APNS_BUNDLE_ID",
			"OPENAI_CAPI_PIXEL_ID", "OPENAI_CAPI_KEY", "VERACORE_BASE_URL", "VERACORE_USERNAME", "VERACORE_PASSWORD", "VERACORE_STORE_SLUG", "VERACORE_SYSTEM_ID", "VERACORE_ORDERS_SINCE",
			"VERACORE_FREIGHT_CODES", "ADMIN_HANDOFF_CLIENTS", "HUB_ORIGIN", "HUB_TARGETS", "HUB_VAULT_KEYS", "ADMIN_CORS_ORIGINS", "APPS_FALLBACK_STORE_SLUG"),
	)
}

// fileBacked may be mounted as a file named by NAME_FILE. The list is fixed, so that no other name can make the process
// read a file.
var fileBacked = []string{"DATABASE_URL", "DATABASE_URL_NONOWNER", "SMTP_PASS", "EMAIL_PASS", "DOWNLOAD_URL_SECRET", "STRIPE_SECRET_KEY", "STRIPE_WEBHOOK_SECRET", "STRIPE_SECRET_KEY_TEST",
	"STRIPE_SECRET_KEY_LIVE", "STRIPE_WEBHOOK_SECRET_TEST", "STRIPE_WEBHOOK_SECRET_LIVE", "GATEWAY_ACCOUNTS_JSON", "ADMIN_PASSWORD", "CONTACT_FORM_SECRET", "LICENSING_HMAC_SECRET", "COOKIE_SECRET",
	"TURNSTILE_SECRET_KEY", "SOURCE_DATABASE_URL", "APNS_KEY_P8"}

// environment resolves mounted files and checks every setting. The result reads a blank value of a Blank setting as not
// set. Errors name the setting and never show its value, which may be a pasted secret.
func environment(get Lookup, readFile func(string) ([]byte, error)) (Lookup, []error) {
	var errs []error
	files := map[string]string{}
	for _, name := range fileBacked {
		if v, _ := get(name); v != "" { // a value given directly wins
			continue
		}
		path, _ := get(name + "_FILE")
		if path == "" {
			continue
		}
		b, err := readFile(path)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s_FILE: the file cannot be read", name))
			continue
		}
		files[name] = strings.TrimRight(string(b), "\r\n")
	}
	blank := map[string]bool{}
	resolved := func(name string) (string, bool) {
		if v, ok := files[name]; ok {
			return v, true
		}
		v, set := get(name)
		if set && blank[name] && jsnum.Trim(v) == "" {
			return "", false
		}
		return v, set
	}
	for _, s := range Settings() {
		blank[s.Name] = s.Blank
		if v, set := resolved(s.Name); set && !s.valid(v) {
			errs = append(errs, fmt.Errorf("%s: invalid value", s.Name))
		}
	}
	return resolved, errs
}

var notProduction = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:dev|test)(?:[^a-z0-9]|$)`)

// productionErrors is what a production start must have beyond well-formed values.
func productionErrors(c Config) (errs []error) {
	if c.Env != "production" {
		return nil
	}
	if u, err := url.Parse(c.DatabaseURL); err == nil {
		switch database := strings.TrimPrefix(u.Path, "/"); {
		case database == "":
			errs = append(errs, errors.New("DATABASE_URL: must name the production database"))
		case notProduction.MatchString(database):
			errs = append(errs, errors.New("DATABASE_URL: points at a development or test database"))
		}
	}
	if u, err := url.Parse(c.StorefrontURL); err == nil {
		if host := strings.ToLower(u.Hostname()); host == "example.com" || strings.HasSuffix(host, ".example.com") {
			errs = append(errs, errors.New("STOREFRONT_URL: must be a real deployment URL in production"))
		}
	}
	return errs
}

// forbiddenSenders refuses sender addresses of domains the deployment must never write from.
func forbiddenSenders(get Lookup, from string) error {
	raw, _ := get("FORBIDDEN_SENDER_DOMAINS")
	other, _ := get("FROM_EMAIL")
	byApp, _ := get("EMAIL_FROM_BY_APP")
	for _, field := range []struct{ name, address string }{{"SMTP_FROM", from}, {"FROM_EMAIL", other}, {"EMAIL_FROM_BY_APP", byApp}} {
		at := strings.LastIndex(field.address, "@")
		if at < 0 {
			continue
		}
		domain := jsnum.Lower(field.address[at+1:])
		for _, d := range strings.Split(raw, ",") {
			if d = jsnum.Lower(jsnum.Trim(d)); d != "" && (domain == d || strings.HasSuffix(domain, "."+d)) {
				return fmt.Errorf("%s: uses a sender domain FORBIDDEN_SENDER_DOMAINS refuses", field.name)
			}
		}
	}
	return nil
}
