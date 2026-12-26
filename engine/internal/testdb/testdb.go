// Package testdb opens the disposable test database. Tests that need it fail when it is not configured: a skipped
// database test must never read as a pass. Run without a database using `go test -short`.
package testdb

import (
	"context"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Env returns the runtime-role and owner URLs, refusing anything but a loopback database whose name ends in _test.
func Env(t *testing.T) (app, owner string) {
	t.Helper()
	if testing.Short() {
		t.Skip("needs a database (-short)")
	}
	app, owner = os.Getenv("ENGINE_TEST_DATABASE_URL"), os.Getenv("ENGINE_TEST_OWNER_DATABASE_URL")
	for name, raw := range map[string]string{"ENGINE_TEST_DATABASE_URL": app, "ENGINE_TEST_OWNER_DATABASE_URL": owner} {
		u, err := url.Parse(raw)
		if raw == "" || err != nil {
			t.Fatalf("%s must name a disposable database", name)
		}
		if h := u.Hostname(); (h != "127.0.0.1" && h != "::1" && h != "localhost") || !strings.HasSuffix(u.Path, "_test") {
			t.Fatalf("%s: refusing a database that is not loopback and *_test", name)
		}
	}
	return app, owner
}

// Config is a test configuration for url with a small pool.
func Config(t *testing.T, databaseURL string, poolMax string) config.Config {
	t.Helper()
	env := map[string]string{"NODE_ENV": "test", "DATABASE_URL": databaseURL, "PGPOOL_MAX": poolMax, "PGPOOL_CONNECTION_TIMEOUT_MS": "5000"}
	c, err := config.FromLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Open opens the engine's pools as the runtime role.
func Open(t *testing.T, poolMax string) *tenancy.DB {
	t.Helper()
	app, _ := Env(t)
	db, err := tenancy.Open(t.Context(), Config(t, app, poolMax), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

// Owner opens one owner connection for seeding.
func Owner(t *testing.T) *pgx.Conn {
	t.Helper()
	_, owner := Env(t)
	c, err := pgx.Connect(t.Context(), owner)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = c.Close(ctx)
	})
	return c
}

// Store inserts a store and deletes it, with everything below it, when the test ends.
func Store(t *testing.T, owner *pgx.Conn, slug, config string) string {
	t.Helper()
	var id string
	if err := owner.QueryRow(t.Context(), "INSERT INTO store(slug,name,currency,config) VALUES($1,$1,'USD',$2::jsonb) RETURNING id::text", slug, config).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// Reset empties every store and all rows below them.
func Reset(t *testing.T) {
	t.Helper()
	if _, err := Owner(t).Exec(t.Context(), "TRUNCATE store CASCADE"); err != nil {
		t.Fatal(err)
	}
}
