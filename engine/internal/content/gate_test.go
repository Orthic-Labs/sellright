package content_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/content"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
)

// A preview is for whoever holds its token. The routes below are the ones a shared cache may otherwise keep.
func TestAPreviewIsNeverSharedByACache(t *testing.T) {
	const token, public = "synthetic-preview-token", "public, max-age=300"
	config := fmt.Sprintf(`{"published":false,"previewTokenHash":"%x"}`, sha256.Sum256([]byte(token)))
	ask := func(config, path string, carry func(*http.Request)) (int, string) {
		h := httpx.CachePolicy(content.PublishGate(func(*http.Request) (*stores.Store, error) {
			return &stores.Store{Config: json.RawMessage(config)}, nil
		})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Cache-Control", public)
			_, _ = w.Write([]byte("unpublished"))
		})))
		r, w := httptest.NewRequest("GET", path, nil), httptest.NewRecorder()
		carry(r)
		h.ServeHTTP(w, r)
		return w.Code, w.Header().Get("Cache-Control")
	}
	carriers := map[string]func(*http.Request){
		"header": func(r *http.Request) { r.Header.Set("X-Preview-Token", token) },
		"query":  func(r *http.Request) { r.URL.RawQuery = "preview_token=" + token },
		"cookie": func(r *http.Request) { r.Header.Set("Cookie", "a=b; sr_preview_token="+token) },
	}
	for _, name := range []string{"sitemap.xml", "sitemap-main.xml", "sitemap-products.xml", "sitemap-collections.xml", "sitemap-galleries.xml", "sitemap-blog.xml", "robots.txt", "jsonld/organization", "indexnow-key.txt"} {
		path := "/v1/shop/seo/" + name
		for by, carry := range carriers {
			if code, cache := ask(config, path, carry); code != 200 || cache != httpx.NoStore {
				t.Errorf("%s with the token in the %s: %d, Cache-Control %q", name, by, code, cache)
			}
		}
		if code, cache := ask(config, path, func(*http.Request) {}); code != 404 || cache != httpx.NoStore {
			t.Errorf("%s without a token: %d, Cache-Control %q", name, code, cache)
		}
		if code, cache := ask(`{}`, path, func(*http.Request) {}); code != 200 || cache != public {
			t.Errorf("%s of a published store: %d, Cache-Control %q", name, code, cache)
		}
	}
}
