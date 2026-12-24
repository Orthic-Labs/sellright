// Package container is SellRight for people who run Docker Compose: `container init` writes an example to start from, and
// `container prepare` readies the database before the service starts. HTTPS, backups and updates stay with them.
package container

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Orthic-Labs/sellright/engine/internal/dbroles"
	"github.com/Orthic-Labs/sellright/engine/internal/edge"
	"github.com/Orthic-Labs/sellright/engine/internal/version"
)

//go:embed compose.yaml
var compose []byte

const usage = "usage: sellright-engine container init --domain NAME [--storefront NAME] | prepare | healthy\n"

// Operator runs an operator command of this program with some settings replaced.
type Operator func(ctx context.Context, command string, extra map[string]string) int

// Main runs `sellright-engine container <args>`.
func Main(ctx context.Context, args []string, out, errOut io.Writer, run Operator) int {
	command := ""
	if len(args) > 0 {
		command = args[0]
	}
	var err error
	switch command {
	case "init":
		err = initialize(args[1:], "/out", out, errOut)
	case "prepare":
		err = prepare(ctx, run)
	case "healthy":
		err = healthy(ctx)
	default:
		fmt.Fprint(errOut, usage)
		return 2
	}
	if errors.Is(err, flag.ErrHelp) {
		return 2
	}
	if err != nil {
		fmt.Fprintln(errOut, "sellright:", err)
		return 1
	}
	return 0
}

// initialize writes the example into dir. It never replaces a file: the secrets in them open the database.
func initialize(args []string, dir string, out, errOut io.Writer) error {
	domain, storefront := "", ""
	f := flag.NewFlagSet("container init", flag.ContinueOnError)
	f.SetOutput(errOut)
	f.StringVar(&domain, "domain", "", "the admin's domain, for example admin.example.com")
	f.StringVar(&storefront, "storefront", "", "also run the storefront, on this domain")
	if err := f.Parse(args); err != nil {
		return flag.ErrHelp
	}
	domain, err := edge.Hostname(domain)
	if err != nil {
		return fmt.Errorf("--domain: %w", err)
	}
	shop, profile := domain, ""
	if storefront != "" {
		if storefront, err = edge.Hostname(storefront); err != nil {
			return fmt.Errorf("--storefront: %w", err)
		}
		shop, profile = storefront, "COMPOSE_PROFILES=storefront\n"
	}
	owner, app := dbroles.Secret(32), dbroles.Secret(32)
	files := []struct{ name, text string }{
		{"compose.yaml", string(compose)},
		{".env", "# To update: change the version, then run docker compose up -d\nSELLRIGHT_VERSION=" + version.Engine + "\n" + profile},
		{"database.env", "# PostgreSQL's administrator and the database's owner. Only the postgres and prepare services see these.\n" +
			"POSTGRES_PASSWORD=" + dbroles.Secret(32) + "\nOWNER_DATABASE_URL=" + databaseURL("sellright", owner) + "\n"},
		{"sellright.env", settings(domain, storefront, shop, app)},
	}
	for _, file := range files {
		if _, err := os.Lstat(filepath.Join(dir, file.name)); err == nil {
			return errors.New(file.name + " is already there; nothing was written")
		}
	}
	for _, file := range files {
		if err := os.WriteFile(filepath.Join(dir, file.name), []byte(file.text), 0o600); err != nil {
			return err
		}
	}
	fmt.Fprintf(out, "Written: compose.yaml, .env, database.env, sellright.env\nKeep a copy of sellright.env away from this machine: its master key opens the stored payment settings.\n\n"+
		"Start:       docker compose up -d\nClaim link:  docker compose exec sellright sellright-engine setup-link   (open https://%s/setup?token=<what it prints>)\n"+
		"HTTPS:       point your proxy at 127.0.0.1:3300 for %s\n", domain, strings.Join(names(domain, storefront), " and "))
	return nil
}

func names(domain, storefront string) []string {
	if storefront == "" {
		return []string{domain}
	}
	return []string{domain, storefront}
}

func databaseURL(role, password string) string {
	return "postgres://" + role + ":" + password + "@postgres:5432/" + dbroles.Database
}

func settings(domain, storefront, shop, app string) string {
	return `NODE_ENV=production
HOST=0.0.0.0
PORT=3300
JOBS_ENABLED=1
DATABASE_URL=` + databaseURL("sellright_app", app) + `

# HTTPS is your proxy's. It must set X-Real-IP and X-Forwarded-Proto itself, and pass the Host header on.
SELLRIGHT_DOMAIN=` + domain + `
SELLRIGHT_STOREFRONT_DOMAINS=` + storefront + `
SELLRIGHT_STOREFRONT_UPSTREAM=http://storefront:4100
SELLRIGHT_TLS=off
ADMIN_PUBLIC_URL=https://` + domain + `
STOREFRONT_URL=https://` + shop + `

BOOTSTRAP_STORE_SLUG=shop
BOOTSTRAP_STORE_NAME=My Store
BOOTSTRAP_STORE_HOSTNAMES=` + shop + `
BOOTSTRAP_STORE_URL=https://` + shop + `
STORE_SLUG=shop

ASSET_DIR=/var/lib/sellright/assets
DOWNLOAD_DIR=/var/lib/sellright/downloads
CATALOG_DIR=/var/lib/sellright/catalog
MAINTENANCE_FLAG_FILE=/var/lib/sellright/state/MAINTENANCE

SELLRIGHT_MASTER_KEY=` + dbroles.Secret(32) + `
RECOVERY_KIT_ID=` + dbroles.Secret(8) + `
DOWNLOAD_URL_SECRET=` + dbroles.Secret(32) + `
COOKIE_SECRET=` + dbroles.Secret(32) + `
LICENSING_HMAC_SECRET=` + dbroles.Secret(32) + `
CONTACT_FORM_SECRET=` + dbroles.Secret(32) + `

# Mail
#SMTP_ENABLED=true
#SMTP_HOST=
#SMTP_PORT=587
#SMTP_USER=
#SMTP_PASS=
#SMTP_FROM=
`
}

// prepare makes the accounts and the database when they are missing, migrates, and creates the first store. It runs before every
// start, and changes nothing when there is nothing to do.
func prepare(ctx context.Context, run Operator) error {
	owner := os.Getenv("OWNER_DATABASE_URL")
	ownerPassword, err1 := dbroles.Password("OWNER_DATABASE_URL", owner)
	appPassword, err2 := dbroles.Password("DATABASE_URL", os.Getenv("DATABASE_URL"))
	admin, err3 := pgx.ParseConfig(owner)
	if err := errors.Join(err1, err2, err3); err != nil {
		return err
	}
	admin.User, admin.Password, admin.Database = "postgres", os.Getenv("POSTGRES_PASSWORD"), "postgres"
	exec := func(database string, scripts ...string) error {
		c := admin.Copy()
		c.Database = database
		db, err := pgx.ConnectConfig(ctx, c)
		if err != nil {
			return err
		}
		defer db.Close(ctx)
		for _, script := range append([]string{"SET log_statement = 'none'; SET log_min_error_statement = 'panic'"}, scripts...) {
			// The simple protocol: a script may hold several statements.
			if _, err := db.PgConn().Exec(ctx, script).ReadAll(); err != nil {
				return err
			}
		}
		return nil
	}
	if err := exec("postgres", dbroles.Roles(ownerPassword, appPassword)); err != nil {
		return err
	}
	there, err := databaseExists(ctx, admin)
	if err != nil {
		return err
	}
	if !there {
		if err := exec("postgres", dbroles.Create(dbroles.Database), dbroles.Connect(dbroles.Database)); err != nil {
			return err
		}
	}
	if err := exec(dbroles.Database, dbroles.Rights); err != nil {
		return err
	}
	for _, command := range []string{"migrate", "bootstrap"} {
		if code := run(ctx, command, map[string]string{"DATABASE_URL": owner}); code != 0 {
			return fmt.Errorf("%s failed", command)
		}
	}
	return nil
}

func databaseExists(ctx context.Context, admin *pgx.ConnConfig) (there bool, err error) {
	db, err := pgx.ConnectConfig(ctx, admin.Copy())
	if err != nil {
		return false, err
	}
	defer db.Close(ctx)
	err = db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_database WHERE datname = $1)", dbroles.Database).Scan(&there)
	return there, err
}

// healthy is the image's health check: it has no shell and no curl.
func healthy(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:3300/v1/readyz", nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errors.New(res.Status)
	}
	return nil
}
