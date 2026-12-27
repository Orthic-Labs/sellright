package account

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// Checkout takes the default address. With two of them it would take whichever came first.
func TestOneDefaultAddress(t *testing.T) {
	db, owner := testdb.Open(t, "4"), testdb.Owner(t)
	id := testdb.Store(t, owner, "account-default", "{}")
	cfg, err := auth.ConfigFromLookup(func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	st := &stores.Store{ID: id}
	s := &Service{Deps: Deps{DB: db, Auth: auth.New(cfg, db, slog.New(slog.NewTextHandler(io.Discard, nil)))}}
	s.StoreFor = func(*http.Request) (*stores.Store, error) { return st, nil }
	var customerID string
	if err := owner.QueryRow(t.Context(), "INSERT INTO customer (store_id, email, email_verified) VALUES ($1, 'default@example.com', true) RETURNING id::text", id).Scan(&customerID); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(t.Context(), "INSERT INTO session (store_id, customer_id, token_hash, expires_at) VALUES ($1, $2, $3, '2090-01-01')", id, customerID, hash("default session")); err != nil {
		t.Fatal(err)
	}
	defaults := func() (out string) {
		if err := db.WithStore(t.Context(), id, func(ctx context.Context, tx *tenancy.Tx) error {
			return tx.QueryRow(ctx, "SELECT coalesce(string_agg(line1 || CASE WHEN is_default_shipping THEN 's' ELSE '' END || CASE WHEN is_default_billing THEN 'b' ELSE '' END, ' ' ORDER BY line1), '') FROM address WHERE customer_id = $1", customerID).Scan(&out)
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	send := func(h func(http.ResponseWriter, *http.Request) error, address, body string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer default session")
		r.Header.Set("Content-Type", "application/json")
		r.SetPathValue("id", address)
		if err := h(httptest.NewRecorder(), r); err != nil {
			t.Fatal(err)
		}
	}
	for _, w := range []struct{ body, want string }{
		{`{"line1":"1","city":"C","country":"US","isDefaultShipping":true,"isDefaultBilling":true}`, "1sb"},
		{`{"line1":"2","city":"C","country":"US"}`, "1sb 2"},
		{`{"line1":"3","city":"C","country":"US","isDefaultShipping":true}`, "1b 2 3s"},
	} {
		if send(s.AddAddress, "", w.body); defaults() != w.want {
			t.Errorf("after %s: %s", w.body, defaults())
		}
	}
	var second string
	if err := owner.QueryRow(t.Context(), "SELECT id::text FROM address WHERE customer_id = $1 AND line1 = '2'", customerID).Scan(&second); err != nil {
		t.Fatal(err)
	}
	if send(s.UpdateAddress, second, `{"isDefaultShipping":true,"isDefaultBilling":true}`); defaults() != "1 2sb 3" {
		t.Errorf("after the change: %s", defaults())
	}
	if send(s.UpdateAddress, second, `{"isDefaultShipping":false}`); defaults() != "1 2b 3" {
		t.Errorf("after taking it away: %s", defaults())
	}
}
