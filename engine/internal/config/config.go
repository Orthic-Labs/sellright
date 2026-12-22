// Package config reads the engine's environment. Names and defaults are the TypeScript engine's (packages/api/src/env.ts),
// so both engines start from the same env file.
package config

import (
	"cmp"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

type Config struct {
	// Lookup is the checked environment, with mounted files read. The packages that read their own settings get it.
	Lookup Lookup

	Env                 string // development | test | production
	Host                string
	Port                int
	DatabaseURL         string
	DatabaseURLNonOwner string
	AppName             string

	PoolMax             int
	PoolIdleTimeout     time.Duration
	PoolConnTimeout     time.Duration
	JobsPoolMax         int
	jobsPoolMaxSet      bool
	LocksPoolMax        int
	AdvisoryPoolMax     int // 0 = formula
	AdvisoryLockWait    time.Duration
	AdvisoryAlarm       time.Duration
	JobsEnabled         bool
	ShutdownTimeout     time.Duration
	BodyLimitBytes      int64
	DebugErrors         bool
	StorefrontURL       string
	AdminPublicURL      string
	AdminCORSOrigins    []string
	DevDefaultStoreSlug string
	HostStripPrefixes   []string
	MaintenanceFlagFile string
	MigrationsDir       string
	AllowPrivilegedRole bool // test only

	CartTTLDays, CartAbandonHours, CartRetentionDays int
	IntentDeadline                                   time.Duration
	GatewayAccounts, MasterKey                       string // secrets: never log a Config
	MailFrom                                         string
	MetricsAccess                                    string // off | loopback | admin
	ManifestEnabled                                  bool
	CatalogDir, StoreSlug                            string
	StoreKitOnline, StoreKitSandbox                  bool
	EntitlementSeconds                               int64 // 0: the default
	OutboundSelfIPs                                  string
	Passkeys                                         bool
	AdminIdleHours                                   float64
}

func (c Config) Production() bool { return c.Env == "production" }

// AdvisoryMax is min(4, ceil(PGPOOL_MAX/4)) unless PGADVISORY_POOL_MAX sets it. A process that runs the jobs has at least
// two whatever is set: it follows a provider's event under the event's lock and records the payment under the order's,
// and with one connection the second lock would wait for the first for ever.
func (c Config) AdvisoryMax() int {
	n := c.AdvisoryPoolMax
	if n <= 0 {
		n = max(1, min(4, (c.PoolMax+3)/4))
	}
	if c.JobsEnabled {
		n = max(2, n)
	}
	return n
}

// JobsMax caps a process that does not run the scheduler at 2 connections unless PGJOBS_POOL_MAX was set explicitly.
func (c Config) JobsMax() int {
	if c.JobsEnabled || c.jobsPoolMaxSet {
		return c.JobsPoolMax
	}
	return min(c.JobsPoolMax, 2)
}

type reader struct{ get Lookup }

func (r reader) str(name, def string) string {
	if v, ok := r.get(name); ok {
		return v
	}
	return def
}

// integer reads a setting the schema has already checked.
func (r reader) integer(name string, def int) int {
	v, ok := r.get(name)
	if !ok {
		return def
	}
	n, _ := jsnum.Number(v)
	return int(n)
}

func (r reader) ms(name string, def int) time.Duration {
	return time.Duration(r.integer(name, def)) * time.Millisecond
}

func (r reader) flag(name string) bool { return r.str(name, "0") == "1" }

// Load reads the process environment.
func Load() (Config, error) { return FromLookup(os.LookupEnv) }

// FromLookup reads configuration from any lookup function (tests).
func FromLookup(raw func(string) (string, bool)) (Config, error) {
	get, errs := environment(raw, os.ReadFile)
	r := reader{get}
	_, jobsSet := get("PGJOBS_POOL_MAX")
	c := Config{
		Lookup:              get,
		Env:                 r.str("NODE_ENV", "development"),
		Host:                r.str("HOST", "0.0.0.0"),
		Port:                r.integer("PORT", 3300),
		DatabaseURL:         r.str("DATABASE_URL", ""),
		DatabaseURLNonOwner: r.str("DATABASE_URL_NONOWNER", ""),
		AppName:             jsnum.Trim(r.str("PGAPPNAME", "sellright-api")),
		PoolMax:             r.integer("PGPOOL_MAX", 10),
		PoolIdleTimeout:     r.ms("PGPOOL_IDLE_TIMEOUT_MS", 10_000),
		PoolConnTimeout:     r.ms("PGPOOL_CONNECTION_TIMEOUT_MS", 5_000),
		JobsPoolMax:         r.integer("PGJOBS_POOL_MAX", 8),
		jobsPoolMaxSet:      jobsSet,
		LocksPoolMax:        r.integer("PGLOCKS_POOL_MAX", 4),
		AdvisoryPoolMax:     r.integer("PGADVISORY_POOL_MAX", 0),
		AdvisoryLockWait:    r.ms("PGADVISORY_LOCK_WAIT_MS", 5_000),
		AdvisoryAlarm:       r.ms("PGADVISORY_WORKFLOW_ALARM_MS", 120_000),
		JobsEnabled:         r.flag("JOBS_ENABLED"),
		ShutdownTimeout:     r.ms("SHUTDOWN_TIMEOUT_MS", 10_000),
		BodyLimitBytes:      int64(r.integer("API_BODY_LIMIT_BYTES", 2*1024*1024)),
		DebugErrors:         r.flag("DEBUG_ERRORS"),
		StorefrontURL:       r.str("STOREFRONT_URL", "https://store.example.com"),
		AdminPublicURL:      r.str("ADMIN_PUBLIC_URL", ""),
		AdminCORSOrigins:    list(r.str("ADMIN_CORS_ORIGINS", "")),
		DevDefaultStoreSlug: jsnum.Trim(r.str("DEV_DEFAULT_STORE_SLUG", "damned")),
		HostStripPrefixes:   list(strings.ToLower(r.str("STORE_HOST_STRIP_PREFIXES", ""))),
		MaintenanceFlagFile: r.str("MAINTENANCE_FLAG_FILE", "var/state/MAINTENANCE"),
		MigrationsDir:       r.str("SELLRIGHT_MIGRATIONS_DIR", ""),
		AllowPrivilegedRole: r.flag("SELLRIGHT_TEST_ALLOW_PRIVILEGED_ROLE"),

		CartTTLDays:        r.integer("CART_TTL_DAYS", 1),
		CartAbandonHours:   r.integer("CART_ABANDON_HOURS", 4),
		CartRetentionDays:  r.integer("CART_RETENTION_DAYS", 1),
		IntentDeadline:     time.Duration(r.integer("PAYMENT_INTENT_DEADLINE_MIN", 60)) * time.Minute,
		GatewayAccounts:    r.str("GATEWAY_ACCOUNTS_JSON", "[]"),
		MasterKey:          r.str("SELLRIGHT_MASTER_KEY", ""),
		MailFrom:           cmp.Or(r.str("SMTP_FROM", ""), r.str("FROM_EMAIL", ""), r.str("GMAIL_USER", ""), "noreply@sellright.local"),
		MetricsAccess:      r.str("METRICS_ACCESS", "off"),
		ManifestEnabled:    r.flag("CATALOG_MANIFEST_JOBS_ENABLED"),
		CatalogDir:         r.str("CATALOG_DIR", ""),
		StoreSlug:          r.str("STORE_SLUG", ""),
		StoreKitOnline:     r.str("STOREKIT_ONLINE_CHECKS", "1") == "1",
		StoreKitSandbox:    r.str("STOREKIT_ALLOW_SANDBOX", "1") == "1",
		EntitlementSeconds: int64(r.integer("ENTITLEMENT_TTL_SECONDS", 0)),
		OutboundSelfIPs:    r.str("OUTBOUND_SELF_IPS", ""),
		Passkeys:           r.str("PASSKEYS_ENABLED", "1") == "1",
		AdminIdleHours:     12,
	}
	if v, ok := get("ADMIN_SESSION_IDLE_HOURS"); ok {
		c.AdminIdleHours, _ = jsnum.Number(v)
	}
	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL: required"))
	}
	if c.AllowPrivilegedRole && c.Env != "test" {
		errs = append(errs, errors.New("SELLRIGHT_TEST_ALLOW_PRIVILEGED_ROLE is refused unless NODE_ENV=test"))
	}
	errs = append(errs, productionErrors(c)...)
	if len(errs) == 0 {
		errs = append(errs, forbiddenSenders(get, c.MailFrom))
	}
	if c.AdminPublicURL == "" {
		c.AdminPublicURL = strings.TrimRight(c.StorefrontURL, "/") + "/admin"
	}
	c.AdminPublicURL = strings.TrimRight(c.AdminPublicURL, "/")
	return c, errors.Join(errs...)
}

func list(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
