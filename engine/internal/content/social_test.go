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

// The shop links to its social accounts, so only web addresses are handed out, also when something else is stored.
func TestSocialAccountsAreWebAddresses(t *testing.T) {
	db := testdb.Open(t, "4")
	key, err := secrets.ParseKey(strings.Repeat("k", 43))
	if err != nil {
		t.Fatal(err)
	}
	stripes, err := stripe.New(db, key, stripe.CredsFromEnv(func(string) (string, bool) { return "", false }), gateway.TestEndpoint{})
	if err != nil {
		t.Fatal(err)
	}
	st := &stores.Store{ID: "00000000-0000-4000-8000-00000000005f", Slug: "shop", Currency: "USD", Config: []byte(`{"identity":{"social":{"instagram":"https://www.instagram.com/shop",
		"facebook":"javascript:alert(1)","twitter":" https://x.com/shop","tiktok":"","youtube":"HTTP://youtube.com/@shop"}}}`)}
	s, err := content.New(content.Deps{DB: db, StoreFor: func(*http.Request) (*stores.Store, error) { return st, nil }, Stripe: stripes, Accounts: gateway.NewAccounts(db, key, "")})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	if err := s.Identity(w, httptest.NewRequest(http.MethodGet, "/v1/shop/identity", nil)); err != nil {
		t.Fatal(err)
	}
	if want := `"social":{"instagram":"https://www.instagram.com/shop","tiktok":"","youtube":"HTTP://youtube.com/@shop"}`; !strings.Contains(w.Body.String(), want) {
		t.Errorf("%s\nwant %s", w.Body, want)
	}
}
