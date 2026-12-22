package compose_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/compose"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// The three jobs that finish a Sezzle payment, in the worker as it is deployed: a webhook's event, a shopper who came
// back too early, and an authorisation nobody took.
func TestWorkerFinishesSezzlePayments(t *testing.T) {
	owner, ctx := testdb.Owner(t), t.Context()
	testdb.Reset(t)
	store := testdb.Store(t, owner, "hosted", `{"payments":{"sezzle":true},"paymentAccounts":{"sezzle":"sz"}}`)
	attempt := func(n int) string { return fmt.Sprintf("0000000%d-0000-4000-8000-0000000000aa", n) }
	for n, set := range map[int]string{1: "", 2: "", 3: "created_at = now() - interval '20 minutes'"} {
		if _, err := owner.Exec(ctx, `WITH o AS (INSERT INTO "order" (store_id, code, state, currency, subtotal, grand_total, receipt_token) VALUES ($1, 'SZ-' || $2::int, 'PendingPayment', 'USD', 1000, 1000, 'r') RETURNING id),
			p AS (INSERT INTO payment (store_id, order_id, amount, currency, method, provider_ref, state, gateway_account, gateway_mode) SELECT $1, id, 1000, 'USD', 'sezzle', 'ref-' || $2::int, 'Authorized', 'sz', 'test' FROM o RETURNING id, order_id)
			INSERT INTO payment_attempt (id, store_id, order_id, operation, method, account_id, mode, amount, currency, idempotency_key, fingerprint, status, provider_ref, context, payment_id)
			SELECT $3, $1, order_id, 'session', 'sezzle', 'sz', 'test', 1000, 'USD', 'k' || $2::int, 'f', 'pending', 'ref-' || $2::int, '{}', CASE WHEN $2::int = 2 THEN id END FROM p`, store, n, attempt(n)); err != nil {
			t.Fatal(err)
		}
		if set != "" {
			if _, err := owner.Exec(ctx, "UPDATE payment_attempt SET "+set+" WHERE id = $1", attempt(n)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := owner.Exec(ctx, `INSERT INTO gateway_event (store_id, method, account_id, mode, event_id, event_type, provider_ref) VALUES ($1, 'sezzle', 'sz', 'test', 'e', 'order.captured', 'ref-1')`, store); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var asked []string
	taken := map[string]bool{"ref-1": true, "ref-2": true}
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/v2")
		ref, action, _ := strings.Cut(strings.TrimPrefix(path, "/order/"), "/")
		switch {
		case path == "/authentication":
			_, _ = io.WriteString(w, `{"token":"t"}`)
		case action != "":
			asked = append(asked, action+" "+r.Header.Get("Sezzle-Request-Id"))
			taken[ref] = true
			_, _ = io.WriteString(w, `{"uuid":"c"}`)
		default:
			captures := ""
			if taken[ref] {
				captures = `{"uuid":"c","amount":{"amount_in_cents":1000,"currency":"USD"}}`
			}
			fmt.Fprintf(w, `{"uuid":%q,"reference_id":%q,"order_amount":{"amount_in_cents":1000,"currency":"USD"},"authorization":{"approved":true,"captures":[%s]}}`, ref, attempt(int(ref[4]-'0')), captures)
		}
	}))
	defer fake.Close()
	// The jobs process of a store runs with three connections.
	cfg, err := settings(t, map[string]string{"JOBS_ENABLED": "1", "PGPOOL_MAX": "3", "HARNESS_FAKE_PROVIDER": fake.URL,
		"GATEWAY_ACCOUNTS_JSON": `[{"accountId":"sz","storeId":"` + store + `","method":"sezzle","mode":"test","publicKey":"synthetic","privateKey":"synthetic"}]`})
	if err != nil {
		t.Fatal(err)
	}
	db, err := tenancy.Open(ctx, cfg, quiet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	w, err := compose.NewWorker(ctx, cfg, db, quiet, compose.Extensions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Stop(context.Background()); w.Close(context.Background()) })
	w.Scheduler.Start()
	open := -1
	for end := time.Now().Add(20 * time.Second); open != 0 && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if err := owner.QueryRow(ctx, `SELECT count(*) FROM "order" WHERE state <> 'Paid'`).Scan(&open); err != nil {
			t.Fatal(err)
		}
	}
	var state string
	if err := owner.QueryRow(ctx, `SELECT coalesce((SELECT string_agg(code || ' ' || state, ', ' ORDER BY code) FROM "order"), '') || '; ' || coalesce((SELECT string_agg(status || ' ' || coalesce(result::text, ''), ', ' ORDER BY id) FROM payment_attempt), '') ||
		'; event ' || coalesce((SELECT string_agg(status || ' ' || coalesce(last_error, ''), ', ') FROM gateway_event), '')`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := "capture " + attempt(3) + ":capture"; open != 0 || len(asked) != 1 || asked[0] != want {
		t.Errorf("%s; Sezzle was asked for %v, want %s", state, asked, want)
	}
}
