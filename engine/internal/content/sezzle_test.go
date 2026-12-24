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

// The storefront is offered Sezzle exactly when Sezzle would take the shop's orders.
func TestSezzleIsOfferedWhereItServes(t *testing.T) {
	db := testdb.Open(t, "4")
	key, err := secrets.ParseKey(strings.Repeat("k", 43))
	if err != nil {
		t.Fatal(err)
	}
	stripes, err := stripe.New(db, key, stripe.CredsFromEnv(func(string) (string, bool) { return "", false }), gateway.TestEndpoint{})
	if err != nil {
		t.Fatal(err)
	}
	const store = "00000000-0000-4000-8000-00000000005e"
	for name, c := range map[string]struct {
		address, currency, mode string
		offered                 bool
	}{
		"https and dollars": {"https://shop.example.com", "USD", "live", true},
		"local, sandbox":    {"http://localhost:4100", "USD", "test", true},
		"local, live":       {"http://localhost:4100", "USD", "live", false},
		"no address":        {"", "USD", "live", false},
		"euros":             {"https://shop.example.com", "EUR", "live", false},
	} {
		st := &stores.Store{ID: store, Slug: "shop", Currency: c.currency,
			Config: []byte(`{"storefrontUrl":"` + c.address + `","payments":{"sezzle":true},"paymentAccounts":{"sezzle":"one"}}`)}
		accounts := gateway.NewAccounts(db, key, `[{"accountId":"one","storeId":"`+store+`","method":"sezzle","mode":"`+c.mode+`","publicKey":"synthetic","privateKey":"synthetic"}]`)
		s, err := content.New(content.Deps{DB: db, StoreFor: func(*http.Request) (*stores.Store, error) { return st, nil }, Stripe: stripes, Accounts: accounts})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		if err := s.Config(w, httptest.NewRequest(http.MethodGet, "/v1/shop/config", nil)); err != nil {
			t.Fatal(name, err)
		}
		if got := strings.Contains(w.Body.String(), `"sezzle":true`); got != c.offered {
			t.Errorf("%s: %s", name, w.Body)
		}
	}
}
