package content_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/content"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// The browser is sent to this address, so only a safe one is handed out, also when something else is stored.
func TestShopConfigTellsWhereToGoAfterSignIn(t *testing.T) {
	db := testdb.Open(t, "4")
	key, err := secrets.ParseKey(strings.Repeat("k", 43))
	if err != nil {
		t.Fatal(err)
	}
	stripes, err := stripe.New(db, key, stripe.CredsFromEnv(func(string) (string, bool) { return "", false }), gateway.TestEndpoint{})
	if err != nil {
		t.Fatal(err)
	}
	st := &stores.Store{ID: "00000000-0000-4000-8000-00000000006f", Slug: "shop", Currency: "USD"}
	s, err := content.New(content.Deps{DB: db, StoreFor: func(*http.Request) (*stores.Store, error) { return st, nil }, Stripe: stripes, Accounts: gateway.NewAccounts(db, key, "")})
	if err != nil {
		t.Fatal(err)
	}
	for config, want := range map[string]string{
		`{}`: `"afterSignInUrl":null`,
		`{"auth":{"afterSignInUrl":"https://example.com/welcome"}}`: `"afterSignInUrl":"https://example.com/welcome"`,
		`{"auth":{"afterSignInUrl":"javascript:alert(1)"}}`:         `"afterSignInUrl":null`,
		`{"auth":{"afterSignInUrl":5}}`:                             `"afterSignInUrl":null`,
	} {
		st.Config = []byte(config)
		w := httptest.NewRecorder()
		if err := s.Config(w, httptest.NewRequest(http.MethodGet, "/v1/shop/config", nil)); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %s\nwant %s", config, w.Body, want)
		}
	}
}
