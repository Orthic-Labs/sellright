package compose_test

import (
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/compose"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// A site that does not sell takes no cart and no order; what it sold before stays within reach.
func TestASiteThatDoesNotSellTakesNoOrder(t *testing.T) {
	owner := testdb.Owner(t)
	testdb.Store(t, owner, "sells-things", "{}")
	testdb.Store(t, owner, "sells-nothing", `{"selling":false}`)
	h := newApp(t, nil, compose.Extensions{}).Server.Handler()
	ask := func(store, method, path string) (int, bool) {
		w := send(h, method, path, strings.NewReader("{}"), "Content-Type", "application/json", "X-Store-Slug", store)
		return w.Code, strings.Contains(w.Body.String(), "NOT_SELLING")
	}
	const token = "/v1/shop/cart/0a11e000-0000-4000-8000-000000000001"
	for path, method := range map[string]string{"/v1/shop/cart": "POST", "/v1/shop/cart/estimate": "POST", "/v1/shop/cart/legacy-migration": "POST", token + "/lines": "PATCH",
		token + "/express-quote": "POST", token + "/reopen": "POST", token + "/merge": "POST", "/v1/shop/checkout": "POST", "/v1/shop/subscribe": "POST"} {
		if code, refused := ask("sells-nothing", method, path); code != 403 || !refused {
			t.Errorf("%s %s: %d", method, path, code)
		}
		if code, refused := ask("sells-things", method, path); refused {
			t.Errorf("%s %s of a shop that sells: %d", method, path, code)
		}
	}
	for path, method := range map[string]string{"/v1/shop/orders/X-1": "GET", "/v1/shop/orders/X-1/pay": "POST", token: "GET"} {
		if code, refused := ask("sells-nothing", method, path); refused {
			t.Errorf("%s %s: %d", method, path, code)
		}
	}
}
