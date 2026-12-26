package cart_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// TestBudgets: a cart has its own requests a minute, and the shoppers of one address do not spend each other's (#668).
func TestBudgets(t *testing.T) {
	a := newApp(t, "2")
	testdb.Store(t, testdb.Owner(t), "cart-budgets", "{}")
	shop := map[string]string{"X-Store-Slug": "cart-budgets"}
	get := func(token string) int { return a.serve(http.MethodGet, "/v1/shop/cart/"+token, nil, shop).Code }
	token := func(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

	for i := range 60 {
		if got := get(token(1)); got != http.StatusNotFound {
			t.Fatalf("request %d of a cart answered %d", i+1, got)
		}
	}
	if got := get(token(1)); got != http.StatusTooManyRequests {
		t.Fatalf("request 61 of a cart answered %d", got)
	}
	if got := get(token(2)); got != http.StatusNotFound {
		t.Fatalf("another cart of the same address answered %d", got)
	}
	// Made-up tokens do not get around the address's ceiling: 62 requests are spent.
	for n := 3; n < 3+238; n++ {
		if got := get(token(n)); got != http.StatusNotFound {
			t.Fatalf("cart %d answered %d", n, got)
		}
	}
	if got := get(token(999)); got != http.StatusTooManyRequests {
		t.Fatalf("request 301 of an address answered %d", got)
	}
}
