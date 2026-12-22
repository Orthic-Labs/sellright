package adminsettings

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/admincatalog/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	letters "github.com/Orthic-Labs/sellright/engine/internal/delivery/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

const masterKey = "kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk"

func owner(t *testing.T) replay.Owner {
	c := testdb.Owner(t)
	return replay.Owner{Exec: func(sql string) error { _, err := c.Exec(context.Background(), sql); return err }, Texts: func(sql string) (out []string, err error) {
		rows, err := c.Query(context.Background(), sql)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return out, rows.Err()
	}}
}

func lookup(settings map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) { v, ok := settings[name]; return v, ok }
}

// open builds the service around one scenario's stand-ins.
func open(t *testing.T, db *tenancy.DB, w *replay.World) (*Service, http.Handler, func()) {
	quiet := slog.New(slog.DiscardHandler)
	env := map[string]string{"SELLRIGHT_MASTER_KEY": masterKey, "STOREFRONT_URL": "https://store.example.com"}
	if w.Managed != "" {
		env["SMTP_HOST"], env["ADMIN_PUBLIC_URL"] = "relay.example.com", "https://admin.example.com/"
		env["STRIPE_SECRET_KEY_TEST"], env["STRIPE_WEBHOOK_SECRET"], env["STRIPE_SECRET_KEY_LIVE"] = "sk_test_managed0001", "whsec_managed", "sk_live_managed0002"
	}
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	config, err := auth.ConfigFromLookup(lookup(env))
	must(err)
	limits, err := ratelimit.ConfigFromLookup(lookup(env))
	must(err)
	key, err := secrets.ParseKey(masterKey)
	must(err)
	out, err := outbound.New(outbound.Options{Env: "test", TestLookup: replay.Lookup, TestDial: w.Dial})
	must(err)
	edge, err := cache.New(context.Background(), db, cache.Config{StorefrontURL: env["STOREFRONT_URL"], Token: "synthetic", Zone: "synthetic"}, quiet, cache.Options{TestEndpoint: w.Edge.URL + "/client/v4", TestBackoff: time.Millisecond})
	must(err)
	sessions := auth.New(config, db, quiet)
	s, err := New(Deps{DB: db, Auth: sessions, Cache: edge, Key: key, Accounts: gateway.NewAccounts(db, key, w.Managed), Stripe: stripe.CredsFromEnv(lookup(env)),
		Endpoint: gateway.TestEndpoint{Env: "test", BaseURL: w.Provider.URL}, Outbound: out, Mail: w, Letters: letters.New(effects.Config{StorefrontURL: env["STOREFRONT_URL"], SMTPFrom: "shop@default.example.com"}),
		Limiter: ratelimit.NewWithBackend(limits, ratelimit.NewMemory()), ClientIP: limits.ClientIP, StoreChanged: w.StoreChanged, StorefrontURL: env["STOREFRONT_URL"], AdminURL: env["ADMIN_PUBLIC_URL"],
		SMTPHost: env["SMTP_HOST"], Log: quiet})
	must(err)
	h, err := replay.Stack(s.Routes(), sessions, nil)
	must(err)
	return s, h, edge.Wait
}

// Every request was answered by the TypeScript engine over the same rows (testdata/README.md).
func TestMatchesTypeScript(t *testing.T) {
	db := testdb.Open(t, "4")
	rows := owner(t)
	// The scenarios claim hostnames, and one store holds a hostname at a time: none of another suite's is kept.
	if err := rows.Exec("UPDATE store SET config = config - 'hostnames' WHERE config ? 'hostnames'"); err != nil {
		t.Fatal(err)
	}
	replay.Run(t, "adminsettings.jsonl.gz", "ENGINE_ADMINSETTINGS_CORPUS", rows, func(w *replay.World) (http.Handler, func()) {
		_, h, wait := open(t, db, w)
		return h, wait
	})
}

func TestMatchesTypeScriptOnAManagedServer(t *testing.T) {
	db := testdb.Open(t, "4")
	rows := owner(t)
	if err := rows.Exec("UPDATE store SET config = config - 'hostnames' WHERE config ? 'hostnames'"); err != nil {
		t.Fatal(err)
	}
	replay.Run(t, "adminsettings-managed.jsonl.gz", "ENGINE_ADMINSETTINGS_MANAGED_CORPUS", rows, func(w *replay.World) (http.Handler, func()) {
		_, h, wait := open(t, db, w)
		return h, wait
	})
}
