package gateway_test

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/gatewaytest"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// The rows seed the same stores, secrets sealed by TypeScript, payments and attempts in this database, then repeat
// every lookup the TypeScript engine answered. The engine's side runs as the runtime role under row-level security.
func TestDatabaseLookupsMatchTypeScript(t *testing.T) {
	db, owner := testdb.Open(t, "4"), testdb.Owner(t)
	key, err := secrets.ParseKey(strings.Repeat("5a", 32))
	if err != nil {
		t.Fatal(err)
	}
	accounts := gateway.NewAccounts(db, key, "")
	svc, err := stripe.New(db, key, stripe.EnvCreds{}, gateway.TestEndpoint{})
	if err != nil {
		t.Fatal(err)
	}
	clean := func() {
		for _, table := range []string{"payment_attempt", "payment", "subscription", "store_secret", `"order"`} {
			if _, err := owner.Exec(t.Context(), "DELETE FROM "+table+" WHERE store_id IN (SELECT id FROM store WHERE slug LIKE 'gw-oracle-%')"); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := owner.Exec(t.Context(), "DELETE FROM store WHERE slug LIKE 'gw-oracle-%'"); err != nil {
			t.Fatal(err)
		}
	}
	clean()
	ctx := t.Context()
	rep := gatewaytest.NewReport(t)
	flat := func(a gateway.Account) any {
		return map[string]any{"accountId": a.AccountID, "storeId": a.StoreID, "method": a.Method, "mode": a.Mode,
			"keys": []string{a.SecurityKey.Reveal(), a.TokenizationKey.Reveal(), a.PublicKey.Reveal(), a.PrivateKey.Reveal()}}
	}
	for _, r := range gatewaytest.Rows(t, "database.jsonl") {
		rep.Rows[r.Kind]++
		var in struct {
			SQL                                     string
			Args                                    []*string
			Store                                   string
			Method, Provider                        gateway.Method
			Mode                                    gateway.Mode
			Config                                  json.RawMessage
			PaymentRef, SubscriptionRef, AccountRef string
			Key                                     struct{ Ref, Method, Operation, AttemptID string }
			Status                                  string
			At                                      time.Time
		}
		if err := json.Unmarshal(r.In, &in); err != nil {
			t.Fatal(err)
		}
		var got any
		var err error
		switch r.Kind {
		case "seed":
			args := make([]any, len(in.Args))
			for i, a := range in.Args {
				args[i] = a
			}
			if _, err := owner.Exec(ctx, in.SQL, args...); err != nil {
				t.Fatalf("%v in %s", err, r.In)
			}
			continue
		case "named":
			var a gateway.Account
			if a, err = accounts.Named(ctx, in.Store, in.Method, gateway.DBAccountID, in.Mode); err == nil {
				got = flat(a)
			}
		case "forstore":
			var a gateway.Account
			if a, err = accounts.ForStore(ctx, in.Store, in.Method, in.Config); err == nil {
				got = flat(a)
			}
		case "stripe":
			var c stripe.Creds
			if c, err = svc.Resolve(ctx, in.Store, in.Mode); err == nil {
				got = []string{c.SecretKey.Reveal(), c.WebhookSecret.Reveal(), c.PublishableKey.Reveal()}
			}
		case "tenant":
			got, err = gateway.StoreForEvent(ctx, db, in.Provider, gateway.EventRefs{PaymentRef: in.PaymentRef,
				SubscriptionRef: in.SubscriptionRef, AccountRef: in.AccountRef, Mode: in.Mode})
		case "observe":
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			moved := gateway.RecordObservationDetached(ctx, db, log, in.Store, gateway.AttemptKey{AttemptID: in.Key.AttemptID, Method: in.Key.Method,
				Operation: in.Key.Operation, ProviderRef: in.Key.Ref}, gateway.Observation{Status: in.Status, At: in.At})
			var status *string
			var at string
			if err := owner.QueryRow(ctx, "SELECT provider_status, to_char(provider_observed_at AT TIME ZONE 'UTC','YYYY-MM-DD HH24:MI:SS.US') FROM payment_attempt WHERE provider_ref='pi_obs'").Scan(&status, &at); err != nil {
				t.Fatal(err)
			}
			got = map[string]any{"moved": moved, "status": status, "at": at}
		default:
			t.Fatalf("unknown kind %q", r.Kind)
		}
		switch {
		case r.Error != nil && err == nil:
			rep.Mismatch(r, gatewaytest.JSON(t, got))
		case r.Error != nil: // a failed decryption has the runtime's own wording; everything else has ours
			if (err.Error() != *r.Error && !errors.Is(err, secrets.ErrOpen)) || gateway.NotConfigured(err) != r.NotConfigured {
				rep.Mismatch(r, err.Error())
			}
		case err != nil || !gatewaytest.SameJSON(t, gatewaytest.JSON(t, got), string(r.Out)):
			rep.Mismatch(r, gatewaytest.JSON(t, got))
		}
	}
	rep.Done("seed", "named", "forstore", "stripe", "tenant", "observe")
	clean()
}
