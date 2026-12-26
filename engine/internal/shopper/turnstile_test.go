package shopper

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/account/turnstile"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/storekeys"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

type answers func(*http.Request) (*http.Response, error)

func (f answers) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The bot check uses the sealed key of the store, then the one in its settings. A sealed key that cannot be opened refuses (#685).
func TestTheBotChecksKey(t *testing.T) {
	db, owner := testdb.Open(t, "2"), testdb.Owner(t)
	id := testdb.Store(t, owner, "shopper-turnstile", `{"turnstileSecret":"plain"}`)
	key, err := secrets.ParseKey(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	sent := ""
	s := &Service{Deps: Deps{DB: db, Key: key, Log: slog.New(slog.DiscardHandler), HTTP: &http.Client{Transport: answers(func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		sent = string(b)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"success":true}`)), Request: r}, nil
	})}}, cfg: Config{Turnstile: turnstile.Config{Production: true, Secret: "deployment"}}}
	st := &stores.Store{ID: id, Slug: "shopper-turnstile", Config: []byte(`{"turnstileSecret":"plain"}`)}
	check := func(passed bool, want string) {
		t.Helper()
		sent = ""
		if got := s.botPassed(httptest.NewRequest("POST", "/", nil), st, "token", ""); got != passed || !strings.Contains(sent, want) {
			t.Errorf("passed %v, sent %q; want %v with %q", got, sent, passed, want)
		}
	}
	check(true, "secret=plain")
	if err := db.WithStore(t.Context(), id, func(ctx context.Context, tx *tenancy.Tx) error {
		return storekeys.Save(ctx, tx, key, storekeys.TurnstileForms, "sealed", "test")
	}); err != nil {
		t.Fatal(err)
	}
	check(true, "secret=sealed")
	st.Config = nil
	check(true, "secret=sealed")
	if _, err := owner.Exec(t.Context(), "UPDATE store_secret SET ciphertext = 'AAAA' WHERE store_id = $1", id); err != nil {
		t.Fatal(err)
	}
	if check(false, ""); sent != "" {
		t.Error("asked Cloudflare without the key")
	}
	if err := db.WithStore(t.Context(), id, func(ctx context.Context, tx *tenancy.Tx) error {
		return storekeys.Save(ctx, tx, key, storekeys.TurnstileForms, "", "test")
	}); err != nil {
		t.Fatal(err)
	}
	check(true, "secret=deployment")
}
