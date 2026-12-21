// Package config reads the engine's environment. Names and defaults are the TypeScript engine's (packages/api/src/env.ts),
// so both engines start from the same env file.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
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
}

func (c Config) Production() bool { return c.Env == "production" }

// AdvisoryMax is min(4, ceil(PGPOOL_MAX/4)) unless PGADVISORY_POOL_MAX sets it.
func (c Config) AdvisoryMax() int {
	if c.AdvisoryPoolMax > 0 {
		return c.AdvisoryPoolMax
	}
	return max(1, min(4, (c.PoolMax+3)/4))
}

// JobsMax caps a process that does not run the scheduler at 2 connections unless PGJOBS_POOL_MAX was set explicitly.
func (c Config) JobsMax() int {
	if c.JobsEnabled || c.jobsPoolMaxSet {
		return c.JobsPoolMax
	}
	return min(c.JobsPoolMax, 2)
}

type reader struct {
	get  func(string) (string, bool)
	errs []error
}

func (r *reader) str(name, def string) string {
	if v, ok := r.get(name); ok {
		return v
	}
	return def
}

func (r *reader) integer(name string, def, lo, hi int) int {
	v, ok := r.get(name)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < lo || (hi > 0 && n > hi) {
		r.errs = append(r.errs, fmt.Errorf("%s: invalid value", name)) // never echo the value: it may be a pasted secret
		return def
	}
	return n
}

func (r *reader) ms(name string, def, lo, hi int) time.Duration {
	return time.Duration(r.integer(name, def, lo, hi)) * time.Millisecond
}

func (r *reader) url(name, def string) string {
	v := r.str(name, def)
	if v == "" {
		return v
	}
	if u, err := url.Parse(v); err != nil || u.Scheme == "" {
		r.errs = append(r.errs, fmt.Errorf("%s: not a URL", name))
	}
	return v
}

func (r *reader) flag(name string) bool { return r.str(name, "0") == "1" }

// Load reads the process environment.
func Load() (Config, error) { return FromLookup(os.LookupEnv) }

// FromLookup reads configuration from any lookup function (tests).
func FromLookup(get func(string) (string, bool)) (Config, error) {
	r := &reader{get: get}
	_, jobsSet := get("PGJOBS_POOL_MAX")
	c := Config{
		Env:                 r.str("NODE_ENV", "development"),
		Host:                r.str("HOST", "0.0.0.0"),
		Port:                r.integer("PORT", 3300, 1, 65535),
		DatabaseURL:         r.url("DATABASE_URL", ""),
		DatabaseURLNonOwner: r.url("DATABASE_URL_NONOWNER", ""),
		AppName:             r.str("PGAPPNAME", "sellright-api"),
		PoolMax:             r.integer("PGPOOL_MAX", 10, 1, 0),
		PoolIdleTimeout:     r.ms("PGPOOL_IDLE_TIMEOUT_MS", 10_000, 0, 0),
		PoolConnTimeout:     r.ms("PGPOOL_CONNECTION_TIMEOUT_MS", 5_000, 0, 0),
		JobsPoolMax:         r.integer("PGJOBS_POOL_MAX", 8, 1, 0),
		jobsPoolMaxSet:      jobsSet,
		LocksPoolMax:        r.integer("PGLOCKS_POOL_MAX", 4, 1, 0),
		AdvisoryPoolMax:     r.integer("PGADVISORY_POOL_MAX", 0, 1, 16),
		AdvisoryLockWait:    r.ms("PGADVISORY_LOCK_WAIT_MS", 5_000, 1, 0),
		AdvisoryAlarm:       r.ms("PGADVISORY_WORKFLOW_ALARM_MS", 120_000, 1, 0),
		JobsEnabled:         r.flag("JOBS_ENABLED"),
		ShutdownTimeout:     r.ms("SHUTDOWN_TIMEOUT_MS", 10_000, 1_000, 600_000),
		BodyLimitBytes:      int64(r.integer("API_BODY_LIMIT_BYTES", 2*1024*1024, 1, 0)),
		DebugErrors:         r.flag("DEBUG_ERRORS"),
		StorefrontURL:       r.url("STOREFRONT_URL", "https://store.example.com"),
		AdminPublicURL:      r.url("ADMIN_PUBLIC_URL", ""),
		AdminCORSOrigins:    list(r.str("ADMIN_CORS_ORIGINS", "")),
		DevDefaultStoreSlug: r.str("DEV_DEFAULT_STORE_SLUG", "damned"),
		HostStripPrefixes:   list(strings.ToLower(r.str("STORE_HOST_STRIP_PREFIXES", ""))),
		MaintenanceFlagFile: r.str("MAINTENANCE_FLAG_FILE", "var/state/MAINTENANCE"),
		MigrationsDir:       r.str("SELLRIGHT_MIGRATIONS_DIR", ""),
		AllowPrivilegedRole: r.flag("SELLRIGHT_TEST_ALLOW_PRIVILEGED_ROLE"),
	}
	switch c.Env {
	case "development", "test", "production":
	default:
		r.errs = append(r.errs, errors.New("NODE_ENV: must be development, test or production"))
	}
	if c.DatabaseURL == "" {
		r.errs = append(r.errs, errors.New("DATABASE_URL: required"))
	}
	if c.AllowPrivilegedRole && c.Env != "test" {
		r.errs = append(r.errs, errors.New("SELLRIGHT_TEST_ALLOW_PRIVILEGED_ROLE is refused unless NODE_ENV=test"))
	}
	if c.AdminPublicURL == "" {
		c.AdminPublicURL = strings.TrimRight(c.StorefrontURL, "/") + "/admin"
	}
	c.AdminPublicURL = strings.TrimRight(c.AdminPublicURL, "/")
	return c, errors.Join(r.errs...)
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
