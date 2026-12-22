package adminsystem

// config/v1: what this process is configured to do, without a secret in it. `intended` is what an old and a new runtime
// must agree on, `deployment` is where this one runs. A secret appears as whether it is set and a fingerprint: of the
// public half for the signing key, else an HMAC keyed by a random salt kept in the database, so that a weak secret cannot
// be confirmed against the answer alone. This is TypeScript's sdk/effective-config.ts.

import (
	"cmp"
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/licensing"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	saltKey           = "config_fingerprint_salt"
	fingerprintDomain = "sellright/config/v1:"
)

// symmetricSecrets are fingerprinted in this order. Only the names are fixed; a value never leaves this file.
var symmetricSecrets = []string{
	"COOKIE_SECRET", "LICENSING_HMAC_SECRET", "DOWNLOAD_URL_SECRET", "CONTACT_FORM_SECRET",
	"SELLRIGHT_MASTER_KEY", "CACHE_ADMIN_TOKEN", "CLOUDFLARE_API_TOKEN",
	"STRIPE_SECRET_KEY", "STRIPE_SECRET_KEY_TEST", "STRIPE_SECRET_KEY_LIVE",
	"STRIPE_WEBHOOK_SECRET", "STRIPE_WEBHOOK_SECRET_TEST", "STRIPE_WEBHOOK_SECRET_LIVE",
	"SMTP_PASS", "TURNSTILE_SECRET_KEY", "APNS_KEY_P8", "GATEWAY_ACCOUNTS_JSON",
}

// Running is the Reports of a serving process: the build identity and the configuration projection.
type Running struct {
	Build
	Composition
	DB     *tenancy.DB
	Config config.Config
	// StartedAt and Port are null in the answer when unknown.
	StartedAt *time.Time
	Port      *int
	// Verified says the process checked the database's migrations against its own before serving.
	Verified bool
	// JobNames lists the jobs of a process that runs the scheduler (Config.JobsEnabled); nil: the names are not known.
	JobNames func() []string
}

// EffectiveConfig is projectEffectiveConfig for one store.
func (p Running) EffectiveConfig(ctx context.Context, store *auth.StoreAccess) (any, error) {
	slug, raw := store.Slug, ""
	err := p.DB.WithStore(ctx, store.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		err := tx.QueryRow(ctx, "SELECT slug, config::text FROM store WHERE id = $1 LIMIT 1", store.StoreID).Scan(&slug, &raw)
		if tenancy.NoRows(err) {
			return nil
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	stored := storedConfig(raw)
	cfg, _ := stored.(map[string]any) // nil, like any non-object, has no settings

	hostnames := []any{}
	if list, ok := cfg["hostnames"].([]any); ok {
		for _, h := range list {
			if s, ok := h.(string); ok {
				hostnames = append(hostnames, s)
			}
		}
	}

	manifests, _ := cfg["legalManifests"].(map[string]any)
	legal := obj{}
	for _, app := range jsKeys(manifests) {
		if app == "__proto__" { // assigning it on the source's plain object sets nothing
			continue
		}
		sum, err := contentFingerprint(manifests[app])
		if err != nil {
			return nil, err
		}
		legal = append(legal, kv(app, sum))
	}
	legal = objectOrder(legal)

	lookup := p.Config.Lookup
	value := func(name string) string { v, _ := lookup(name); return v }
	orElse := func(name, fallback string) string {
		if v, set := lookup(name); set {
			return v
		}
		return fallback
	}
	orNull := func(name string) any {
		if v, set := lookup(name); set {
			return v
		}
		return nil
	}

	section, overrides := authSection(cfg)
	sessions, err := auth.ConfigFromLookup(lookup)
	if err != nil {
		return nil, err
	}
	normal, err := jsonx.Marshal(map[string]any{"auth": finite(section)})
	if err != nil {
		return nil, err
	}
	session := sessions.SessionPolicy(normal)

	magic := value("MAGIC_LINK_ENABLED") == "true"
	if v, ok := section["magicLink"].(bool); ok {
		magic = v
	}
	magicTTL := 15.0
	if n, ok := jsnum.Number(value("MAGIC_LINK_TTL_MINUTES")); ok && n > 0 {
		magicTTL = n
	}
	if n, ok := section["magicLinkTtlMinutes"].(json.Number); ok {
		if f, err := n.Float64(); err == nil && f > 0 {
			magicTTL = f
		}
	}
	path := orElse("MAGIC_LINK_PATH", "/account/magic-link")
	if s, ok := section["magicLinkPath"].(string); ok && jsnum.Trim(s) != "" {
		path = jsnum.Trim(s)
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}

	content, err := contentFingerprint(stored)
	if err != nil {
		return nil, err
	}
	secrets, err := p.secrets(ctx)
	if err != nil {
		return nil, err
	}

	build, err := p.BuildInfo(ctx)
	if err != nil {
		return nil, err
	}
	build = slices.DeleteFunc(build, func(f jsval.Field) bool { return f.Key == "plugins" })

	var startedAt, port, migrations any
	if p.StartedAt != nil {
		startedAt = jsval.ISO(*p.StartedAt)
	}
	if p.Port != nil {
		port = *p.Port
	}
	if p.Verified {
		migrations = obj{kv("engineTable", p.engineTable()), kv("pluginTables", p.pluginTables()), kv("mode", "verify")}
	}

	// `??` falls back only when the first name is unset, not when it is empty.
	first := func(a, b string) string {
		if v, set := lookup(a); set {
			return v
		}
		return value(b)
	}
	names := []string{}
	if p.Config.JobsEnabled && p.JobNames != nil {
		names = append(names, p.JobNames()...)
	}
	stripeMode := "test"
	if jsval.Get(stored, "stripe", "mode") == "live" {
		stripeMode = "live"
	}
	accounts, _ := cfg["paymentAccounts"].(map[string]any)
	gatewayOf := func(method string) obj {
		mode := "test"
		if jsval.Get(stored, "payments", method, "mode") == "live" {
			mode = "live"
		}
		var id any
		if s, ok := accounts[method].(string); ok {
			id = s
		}
		return obj{kv("mode", mode), kv("accountId", id)}
	}

	return obj{
		kv("schema", "config/v1"),
		kv("store", obj{kv("slug", slug)}),
		kv("intended", obj{
			kv("storeConfig", obj{
				kv("hostnames", hostnames),
				kv("legalManifests", legal),
				kv("auth", obj{
					kv("magicLink", magic),
					kv("magicLinkTtlMinutes", number(magicTTL)),
					kv("magicLinkPath", path),
					kv("sessionTtlDays", number(session.TTLMS/86_400_000)),
					kv("renewable", session.Renewable),
					kv("sessionRenewWindowDays", number(session.RenewWindowMS/86_400_000)),
					kv("overrides", overrides),
				}),
				kv("contentFingerprint", content),
			}),
			kv("env", obj{
				kv("NODE_ENV", p.Config.Env),
				kv("STOREFRONT_URL", p.Config.StorefrontURL),
				kv("SESSION_TTL_DAYS", number(sessions.SessionTTLDays)),
				kv("SESSION_RENEWABLE", choose(value("SESSION_RENEWABLE") == "true")),
				kv("MAGIC_LINK_ENABLED", choose(value("MAGIC_LINK_ENABLED") == "true")),
				kv("DEV_DEFAULT_STORE_SLUG", p.Config.DevDefaultStoreSlug),
				kv("SMTP_ENABLED", orNull("SMTP_ENABLED")),
				kv("SMTP_FROM", p.Config.MailFrom),
				kv("FORBIDDEN_SENDER_DOMAINS", value("FORBIDDEN_SENDER_DOMAINS")),
				kv("APPS_APP_KEY_HEADERS", orElse("APPS_APP_KEY_HEADERS", "x-viewright-app,x-app-key")),
				kv("APPS_FALLBACK_STORE_SLUG", orNull("APPS_FALLBACK_STORE_SLUG")),
				kv("ARTIFACT_EXTERNAL_HOST_ALLOWLIST", value("ARTIFACT_EXTERNAL_HOST_ALLOWLIST")),
			}),
			kv("secrets", secrets),
			kv("plugins", p.sections(func(s Plugin) obj { return s.Intended })),
		}),
		kv("deployment", obj{
			kv("build", build),
			kv("process", obj{kv("pid", os.Getpid()), kv("startedAt", startedAt)}),
			kv("port", port),
			kv("configuredPort", p.Config.Port),
			kv("host", p.Config.Host),
			kv("paths", obj{
				kv("assetDir", orElse("ASSET_DIR", "var/assets")),
				kv("downloadDir", orElse("DOWNLOAD_DIR", "var/downloads")),
				kv("maintenanceFlagFile", p.Config.MaintenanceFlagFile),
				kv("catalogDir", orNull("CATALOG_DIR")),
			}),
			kv("database", databaseIdentity(p.Config.DatabaseURL)),
			kv("providers", obj{
				kv("stripe", obj{
					kv("mode", stripeMode),
					kv("keyModes", obj{kv("test", keyMode(first("STRIPE_SECRET_KEY_TEST", "STRIPE_SECRET_KEY"))), kv("live", keyMode(value("STRIPE_SECRET_KEY_LIVE")))}),
					kv("webhookSecretsSet", obj{kv("test", first("STRIPE_WEBHOOK_SECRET_TEST", "STRIPE_WEBHOOK_SECRET") != ""), kv("live", value("STRIPE_WEBHOOK_SECRET_LIVE") != "")}),
				}),
				kv("nmi", gatewayOf("nmi")),
				kv("sezzle", gatewayOf("sezzle")),
			}),
			kv("jobs", obj{
				kv("enabled", p.Config.JobsEnabled), // a serving process refuses the setting; a worker runs the scheduler
				kv("configured", p.Config.JobsEnabled),
				kv("names", names),
				kv("maintenance", flagExists(p.Config.MaintenanceFlagFile)),
			}),
			kv("migrations", migrations),
			kv("plugins", p.sections(func(s Plugin) obj { return s.Deployment })),
			kv("pluginNames", p.names()),
		}),
	}, nil
}

func choose(on bool) string {
	if on {
		return "true"
	}
	return "false"
}

// number is a float as JSON.stringify writes it: null when it is not finite.
func number(f float64) any {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return nil
	}
	return f
}

func flagExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

// storedConfig is the store's config as the source reads the column: a stored string that itself holds JSON is decoded
// once more, and null is an empty object. Numbers keep their text until they are printed.
func storedConfig(raw string) any {
	decode := func(text string) (v any, ok bool) {
		if !json.Valid([]byte(text)) {
			return nil, false
		}
		d := json.NewDecoder(strings.NewReader(text))
		d.UseNumber()
		return v, d.Decode(&v) == nil
	}
	v, _ := decode(raw)
	if s, is := v.(string); is {
		if inner, ok := decode(s); ok {
			v = inner
		}
	}
	if v == nil {
		return map[string]any{}
	}
	return v
}

// authSection is config.auth and its sorted keys. A list counts as an object whose keys are its positions.
func authSection(cfg map[string]any) (map[string]any, []string) {
	section, _ := cfg["auth"].(map[string]any)
	names := jsKeys(section)
	if list, ok := cfg["auth"].([]any); ok {
		for i := range list {
			names = append(names, strconv.Itoa(i))
		}
		slices.SortFunc(names, compareUnits)
	}
	return section, names
}

// finite replaces numbers no float holds, which the source reads as Infinity and no setting accepts.
func finite(section map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range section {
		if n, ok := v.(json.Number); ok {
			if _, err := n.Float64(); err != nil {
				continue
			}
		}
		out[k] = v
	}
	return out
}

func compareUnits(a, b string) int {
	return slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b)))
}

// jsKeys is Object.keys(o).sort().
func jsKeys(o map[string]any) []string {
	names := make([]string, 0, len(o))
	for k := range o {
		names = append(names, k)
	}
	slices.SortFunc(names, compareUnits)
	return names
}

// objectOrder is the order a JavaScript object lists its keys in: array positions first, by value, then the rest as added.
func objectOrder(o obj) obj {
	position := func(k string) (uint64, bool) {
		n, err := strconv.ParseUint(k, 10, 32)
		return n, err == nil && n < math.MaxUint32 && strconv.FormatUint(n, 10) == k
	}
	slices.SortStableFunc(o, func(a, b jsval.Field) int {
		m, first := position(a.Key)
		n, second := position(b.Key)
		switch {
		case first && second:
			return cmp.Compare(m, n)
		case first:
			return -1
		case second:
			return 1
		}
		return 0
	})
	return o
}

// canonicalJSON is JSON with every object's keys sorted.
func canonicalJSON(b []byte, v any) ([]byte, error) {
	var err error
	switch x := v.(type) {
	case []any:
		b = append(b, '[')
		for i, e := range x {
			if i > 0 {
				b = append(b, ',')
			}
			if b, err = canonicalJSON(b, e); err != nil {
				return nil, err
			}
		}
		return append(b, ']'), nil
	case map[string]any:
		b = append(b, '{')
		for i, k := range jsKeys(x) {
			if i > 0 {
				b = append(b, ',')
			}
			name, err := jsonx.Marshal(k)
			if err != nil {
				return nil, err
			}
			if b, err = canonicalJSON(append(append(b, name...), ':'), x[k]); err != nil {
				return nil, err
			}
		}
		return append(b, '}'), nil
	case json.Number:
		f, _ := strconv.ParseFloat(string(x), 64)
		if math.IsInf(f, 0) {
			return append(b, "null"...), nil
		}
		return append(b, jsval.Number(f)...), nil
	}
	text, err := jsonx.Marshal(v)
	return append(b, text...), err
}

func contentFingerprint(v any) (string, error) {
	text, err := canonicalJSON(nil, v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:]), nil
}

// fingerprintSalt is the installation's random salt, made on first use. Concurrent first users end with one value.
func (p Running) fingerprintSalt(ctx context.Context) (salt string, err error) {
	err = p.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		read := func() error {
			err := tx.QueryRow(ctx, "SELECT value FROM installation_setting WHERE key = $1", saltKey).Scan(&salt)
			if tenancy.NoRows(err) {
				return nil
			}
			return err
		}
		if err := read(); err != nil || salt != "" {
			return err
		}
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO installation_setting (key, value) VALUES ($1, $2) ON CONFLICT (key) DO NOTHING", saltKey, hex.EncodeToString(b)); err != nil {
			return err
		}
		return read()
	})
	if err == nil && len(salt) < 32 {
		err = errors.New("the installation fingerprint salt is missing or too short")
	}
	return salt, err
}

func (p Running) secrets(ctx context.Context) (obj, error) {
	salt, err := p.fingerprintSalt(ctx)
	if err != nil {
		return nil, err
	}
	entry := func(set bool, fingerprint any) obj { return obj{kv("set", set), kv("fingerprint", fingerprint)} }
	out := obj{kv("LICENSE_SIGNING_KEY", entry(false, nil))}
	if text := licensing.KeyFromEnv(p.Config.Lookup); text != "" {
		out[0] = kv("LICENSE_SIGNING_KEY", entry(true, publicKeyFingerprint(text)))
	}
	for _, name := range symmetricSecrets {
		secret, _ := p.Config.Lookup(name)
		if secret == "" {
			out = append(out, kv(name, entry(false, nil)))
			continue
		}
		mac := hmac.New(sha256.New, []byte(salt))
		mac.Write([]byte(fingerprintDomain + name + "\x00" + secret))
		out = append(out, kv(name, entry(true, hex.EncodeToString(mac.Sum(nil))[:16])))
	}
	return out, nil
}

// publicKeyFingerprint is the SHA-256 of the public half of a private key, or nil when the text is no usable key.
func publicKeyFingerprint(text string) any {
	block, _ := pem.Decode([]byte(text))
	if block == nil {
		return nil
	}
	var key any
	var err error
	switch block.Type {
	case "PRIVATE KEY":
		key, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	case "RSA PRIVATE KEY":
		key, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	case "EC PRIVATE KEY":
		key, err = x509.ParseECPrivateKey(block.Bytes)
	default:
		return nil
	}
	signer, ok := key.(interface{ Public() crypto.PublicKey })
	if err != nil || !ok {
		return nil
	}
	der, err := x509.MarshalPKIXPublicKey(signer.Public())
	if err != nil {
		return nil
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

func keyMode(key string) any {
	switch {
	case key == "":
		return nil
	case strings.Contains(key, "_live_"):
		return "live"
	case strings.Contains(key, "_test_"):
		return "test"
	}
	return "other"
}

// databaseIdentity names the database without its password.
func databaseIdentity(raw string) obj {
	unparsable := obj{kv("host", "(unparseable)"), kv("port", ""), kv("database", ""), kv("role", "")}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return unparsable
	}
	host, port := u.Hostname(), u.Port()
	if strings.HasPrefix(u.Host, "[") {
		if a, err := netip.ParseAddr(host); err == nil {
			if a.Is4In6() {
				b := a.As16()
				host = "::ffff:" + strconv.FormatUint(uint64(b[12])<<8|uint64(b[13]), 16) + ":" + strconv.FormatUint(uint64(b[14])<<8|uint64(b[15]), 16)
			} else {
				host = a.String()
			}
		}
		host = "[" + host + "]"
	}
	if port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return unparsable
		}
		port = strconv.FormatUint(n, 10)
	} else {
		port = "5432"
	}
	database, err := url.PathUnescape(strings.TrimPrefix(u.EscapedPath(), "/"))
	if err != nil {
		return unparsable
	}
	role := ""
	if u.User != nil {
		role = u.User.Username()
	}
	return obj{kv("host", host), kv("port", port), kv("database", database), kv("role", role)}
}
