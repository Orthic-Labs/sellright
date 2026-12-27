package admincatalog

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/manifest"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

type told struct{ pages []string }

func (*told) StockChanged(string, ...string) {}
func (a *told) ContentChanged(_ string, _ []string, p *manifest.PurgeScope) {
	a.pages = append(a.pages, p.ProductPaths...)
}

// A cached page may state the price for search engines, so every change of it has to empty the product's page (#692).
func TestAPriceEmptiesTheProductsPage(t *testing.T) {
	s, send := staffed(t, testdb.Open(t, "4"), "price-page")
	call := func(method, path, body string) (made struct{ ID string }) {
		t.Helper()
		w := send(method, path, "application/json", body)
		if w.Code != http.StatusOK && w.Code != http.StatusCreated {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		_ = json.Unmarshal(w.Body.Bytes(), &made)
		return made
	}
	product := call("POST", "/v1/admin/products", `{"name":"Knife","slug":"knife"}`).ID
	variant := call("POST", "/v1/admin/products/"+product+"/variants", `{"sku":"PRICE-1","name":"Knife","price":7500}`).ID
	for _, change := range []string{`{"price":8000}`, `{"salePrice":7000}`, `{"salePrice":null}`} {
		seen := &told{}
		s.Publish = seen
		call("PATCH", "/v1/admin/variants/"+variant, change)
		if !slices.Contains(seen.pages, "/products/knife/") {
			t.Errorf("%s: emptied %q", change, seen.pages)
		}
	}
}
