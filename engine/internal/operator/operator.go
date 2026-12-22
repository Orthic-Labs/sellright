// Package operator holds the command-line tasks of the engine, ported from packages/api/src/scripts. Arguments,
// environment names, output, exit codes and database effects are those of the TypeScript commands; deploy tooling reads
// them.
package operator

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/maintenance"
	"github.com/Orthic-Labs/sellright/engine/internal/migrator"
	"github.com/Orthic-Labs/sellright/engine/internal/restore"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// App is what functional-check asks in-process.
type App struct {
	Handler http.Handler
	Close   func()
}

// Host is what a command gets from its process.
type Host struct {
	Env            func(string) (string, bool)
	Stdout, Stderr io.Writer
	// Stdin is what `restore receive` reads; nil is the process's own.
	Stdin io.Reader
	// Build puts the engine together on an open database. Only functional-check calls it.
	Build func(context.Context, config.Config, *tenancy.DB, *slog.Logger) (App, error)
}

type command func(*run) int

// commands is the closed set; Has and Run read the same table.
func commands() map[string]command {
	return map[string]command{
		"migrate": migrate, "bootstrap": bootstrap, "setup-link": setupLink, "seed-admin": seedAdmin, "agent-token": agentToken,
		"maintenance": maintenanceCommand, "gen-signing-key": genSigningKey, "totp-secrets": totpSecrets, "functional-check": functionalCheck,
		"restore": restoreFiles,
	}
}

// Has reports whether name is an operator command.
func Has(name string) bool { return commands()[name] != nil }

// Run runs a command and returns its exit code. args are those after the command's name.
func Run(ctx context.Context, name string, args []string, h Host) int {
	c := commands()[name]
	if c == nil {
		fmt.Fprintf(h.Stderr, "unknown command %q\n", name)
		return 1
	}
	r := &run{ctx: ctx, args: args, Host: h, log: slog.New(slog.NewJSONHandler(h.Stdout, nil)).With("service", "sellright-engine")}
	defer r.close()
	return c(r)
}

type run struct {
	Host
	ctx  context.Context
	args []string
	log  *slog.Logger
	db   *tenancy.DB
}

// arg is process.argv[n+2]: "" and false when it was not given.
func (r *run) arg(n int) (string, bool) {
	if n < len(r.args) {
		return r.args[n], true
	}
	return "", false
}

func (r *run) out(format string, a ...any)  { fmt.Fprintf(r.Stdout, format+"\n", a...) }
func (r *run) errf(format string, a ...any) { fmt.Fprintf(r.Stderr, format+"\n", a...) }

// failed reports an unexpected error the way the scripts do, without the JavaScript stack.
func (r *run) failed(prefix string, err error) int {
	name := "Error"
	var timeout *migrator.LockTimeoutError
	if errors.As(err, &timeout) {
		name = "MigrationLockTimeoutError"
	}
	r.errf("%s %s: %s", prefix, name, err)
	return 1
}

// config reads and checks the whole environment, as the first read of env does in the TypeScript scripts.
func (r *run) config() (config.Config, error) {
	c, err := config.FromLookup(r.Env)
	if err != nil {
		return c, fmt.Errorf("configuration: %w", err)
	}
	return c, nil
}

func (r *run) close() {
	if r.db != nil {
		r.db.Close()
	}
}

// open gives the command its database. No connection is made until a statement needs one, and the role is not checked:
// the scripts run with whatever DATABASE_URL names.
func (r *run) open(c config.Config) (*tenancy.DB, error) {
	db, err := tenancy.Open(r.ctx, c, r.log)
	r.db = db
	return db, err
}

func (r *run) database() (config.Config, *tenancy.DB, error) {
	c, err := r.config()
	if err != nil {
		return c, nil, err
	}
	db, err := r.open(c)
	return c, db, err
}

// one runs a single statement in its own transaction: the scripts autocommit each statement, so what one wrote stays
// when a later one fails.
func (r *run) one(db *tenancy.DB, fn func(context.Context, *tenancy.Tx) error) error {
	return db.WithoutStore(r.ctx, fn)
}

func migrate(r *run) int {
	dir, set := r.Env("MIGRATIONS_DIR")
	if !set {
		// This binary has no packaged folder, so the engine's own setting names it.
		dir, _ = r.Env("SELLRIGHT_MIGRATIONS_DIR")
	}
	if dir == "" {
		return r.failed("[migrate] failed", errors.New("MIGRATIONS_DIR (or SELLRIGHT_MIGRATIONS_DIR) is required"))
	}
	r.out("[migrate] applying migrations from %s", dir)
	c, err := r.config()
	if err != nil {
		return r.failed("[migrate] failed", err)
	}
	if err := migrator.Run(r.ctx, c.DatabaseURL, dir, migrator.Options{Log: func(m string) { r.out("%s", m) }}); err != nil {
		return r.failed("[migrate] failed", err)
	}
	r.out("[migrate] database is up to date")
	return 0
}

func setupLink(r *run) int {
	_, db, err := r.database()
	if err != nil {
		return r.failed("[setup-link] failed", err)
	}
	token, expires, err := auth.IssueSetupClaimToken(r.ctx, db, time.Now())
	if errors.Is(err, auth.ErrSetupAlreadyClaimed) {
		r.errf("[setup-link] this installation is already claimed — use reset-admin instead")
		return 1
	}
	if err != nil {
		return r.failed("[setup-link] failed", err)
	}
	// stdout carries the token and nothing else: deploy/sellright.sh captures it.
	r.errf("[setup-link] token issued, expires %s (single use, invalidates any prior unused token)", expires.Format("2006-01-02T15:04:05.000Z"))
	r.out("%s", token)
	return 0
}

func genSigningKey(r *run) int {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return r.failed("[gen-signing-key] failed", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		return r.failed("[gen-signing-key] failed", err)
	}
	// stdout is the secret alone, so it can be captured on its own.
	_, _ = r.Stdout.Write(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	list := make([]string, len(public))
	for i, b := range public {
		list[i] = strconv.Itoa(int(b))
	}
	fmt.Fprintf(r.Stderr, "\n--- PRIVATE KEY above (stdout) ---\n"+
		"Set it as LICENSE_SIGNING_KEY in packages/api/.env (single line, escape newlines as \\n).\n"+
		"NEVER commit it.\n\n"+
		"--- PUBLIC KEY (embed in each app, non-secret) ---\n"+
		"hex:        %s\nbase64url:  %s\nRust [u8;32]: [%s]\n",
		hex.EncodeToString(public), base64.RawURLEncoding.EncodeToString(public), strings.Join(list, ", "))
	return 0
}

// unusedDatabase satisfies the configuration where nothing connects: the flag must work while the database is down or
// not configured. Production still needs the real setting.
const unusedDatabase = "postgres://unused@127.0.0.1:1/unused"

func maintenanceCommand(r *run) int {
	const prefix = "[maintenance] failed"
	cmd, _ := r.arg(0)
	if cmd != "on" && cmd != "off" && cmd != "status" {
		r.errf("usage: maintenance-cli.js <on|off|status> [reason]")
		return 1
	}
	env := r.Env
	c, err := config.FromLookup(func(name string) (string, bool) {
		v, set := env(name)
		if name == "DATABASE_URL" && v == "" {
			file, _ := env("DATABASE_URL_FILE")
			mode, _ := env("NODE_ENV")
			if file == "" && mode != "production" {
				return unusedDatabase, true
			}
		}
		return v, set
	})
	if err != nil {
		return r.failed(prefix, fmt.Errorf("configuration: %w", err))
	}
	if cmd == "status" {
		r.out("%s", maintenance.Status(c.MaintenanceFlagFile))
		return 0
	}
	on := cmd == "on"
	reason, given := r.arg(1)
	if !given {
		reason = "update"
	}
	// The flag first; the purge only once the write has landed.
	if err := maintenance.Set(c.MaintenanceFlagFile, on, reason, time.Now()); err != nil {
		return r.failed(prefix, err)
	}
	purge := r.purge(c, on)
	r.out("maintenance: %s", cmd)
	code := 0
	if maintenance.On(c.MaintenanceFlagFile) != on {
		code = 1
	}
	r.out("maintenance: edge purge %s", purge)
	return code
}

// purge empties the store's edge cache. It never changes the exit code.
func (r *run) purge(c config.Config, on bool) cache.Outcome {
	if c.StoreSlug == "" {
		r.log.Error("maintenance toggled but no store slug to purge", "err", "STORE_SLUG unset", "alert", "cache_purge_failed", "event", "maintenance", "phase", "resolve", "on", on)
		return cache.Failed
	}
	db, err := r.open(c)
	var edge *cache.Service
	if err == nil {
		edge, err = cache.New(r.ctx, db, cache.ConfigFromLookup(c.Lookup), r.log, cache.Options{})
	}
	if err != nil {
		r.log.Error("maintenance edge purge crashed", "err", err, "alert", "cache_purge_failed", "event", "maintenance", "storeSlug", c.StoreSlug)
		return cache.Failed
	}
	return edge.PurgeHost(r.ctx, c.StoreSlug)
}

// lower is String.prototype.toLowerCase after trim.
func lower(s string) string { return jsnum.Lower(jsnum.Trim(s)) }

// restoreFiles is one step of package restore. It needs neither configuration nor a database.
func restoreFiles(r *run) int {
	in := r.Stdin
	if in == nil {
		in = os.Stdin
	}
	return restore.Main(r.args, in, r.Stderr)
}
