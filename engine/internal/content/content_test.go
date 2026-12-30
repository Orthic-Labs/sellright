package content_test

import (
	"bytes"
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/content"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

var validUntil = regexp.MustCompile(`"priceValidUntil":"([^"]*)"`)

// Every request was answered by the TypeScript engine over the same rows (testdata/README.md). ENGINE_CONTENT_CORPUS points
// at a larger generated file.
func TestMatchesTypeScriptResponses(t *testing.T) {
	owner, db := testdb.Owner(t), testdb.Open(t, "4")
	key, err := secrets.ParseKey(strings.Repeat("k", 43)) // the generator's
	if err != nil {
		t.Fatal(err)
	}
	stripes, err := stripe.New(db, key, stripe.CredsFromEnv(func(string) (string, bool) { return "", false }), gateway.TestEndpoint{})
	if err != nil {
		t.Fatal(err)
	}
	resolver := stores.NewResolver(db, false, "damned", nil)
	storeFor := func(r *http.Request) (*stores.Store, error) {
		return resolver.ForRequest(r.Context(), r.Header.Get("X-Store-Slug"), r.Header.Get("X-Forwarded-Host"), r.Host)
	}
	s, err := content.New(content.Deps{DB: db, StoreFor: storeFor, Stripe: stripes, Accounts: gateway.NewAccounts(db, key, ""),
		SignIn: content.SignIn{GoogleClientID: " env-google ", Passkeys: true}})
	if err != nil {
		t.Fatal(err)
	}
	h := replay.Stack(replay.Routes{
		"/v1/shop/config": s.Config, "/v1/shop/stripe-key": s.StripeKey, "/v1/shop/identity": s.Identity, "/v1/shop/blog": s.Posts, "/v1/shop/blog/{slug}": s.Post,
		"/v1/shop/shipping-methods": s.ShippingMethods, "/v1/shop/cache-version": s.CacheVersion, "/v1/shop/seo/sitemap.xml": s.Sitemap,
		"/v1/shop/seo/sitemap-main.xml": s.SitemapMain, "/v1/shop/seo/sitemap-products.xml": s.SitemapProducts, "/v1/shop/seo/sitemap-collections.xml": s.SitemapCollections,
		"/v1/shop/seo/sitemap-blog.xml": s.SitemapBlog, "/v1/shop/seo/robots.txt": s.Robots, "/v1/shop/seo/indexnow-key.txt": s.IndexNowKey,
		"/v1/shop/seo/jsonld/organization": s.OrganizationLD, "/v1/shop/seo/jsonld/products/{slug}": s.ProductLD, "/v1/shop/subscriber/confirm/{token}": s.ConfirmPage,
		"/v1/shop/subscriber/unsubscribe/{token}": s.UnsubscribePage, "/v1/shop/restock-request/cancel/{token}": s.RestockCancelPage,
	}, content.PublishGate(storeFor))
	replay.Run(t, "content.jsonl.gz", "ENGINE_CONTENT_CORPUS", func(sql string) error { _, err := owner.Exec(context.Background(), sql); return err }, h,
		func(s *replay.Step, got []byte) bool {
			// An offer is valid for a year from the day it is asked for.
			if m := validUntil.FindSubmatch(got); m != nil {
				day, err := time.Parse(time.DateOnly, string(m[1]))
				left := time.Until(day)
				return err == nil && left > 363*24*time.Hour && left <= 365*24*time.Hour && bytes.Equal(validUntil.ReplaceAll(got, nil), validUntil.ReplaceAll([]byte(s.Body), nil))
			}
			// The TypeScript engine handed out whatever was stored as a social account; the shop links to web addresses only. And it said
			// https://localhost for a store whose own address is only in storefrontUrl.
			if strings.HasPrefix(s.Path, "/v1/shop/identity") {
				want := strings.Replace(s.Body, `"social":{"instagram":"i",`, `"social":{`, 1)
				own := strings.Replace(want, `"siteOrigin":"https://localhost"`, `"siteOrigin":"https://front.example"`, 1)
				return string(got) == want || string(got) == own
			}
			// The TypeScript engine offered Sezzle to shops that it then turns every order of away (sezzle.Serves).
			if strings.HasPrefix(s.Path, "/v1/shop/config") {
				return bytes.Contains(got, []byte(`"sezzle":false`)) && string(got) == strings.Replace(s.Body, `"sezzle":true`, `"sezzle":false`, 1)
			}
			return strings.HasPrefix(s.Path, "/v1/shop/shipping-methods") && replay.SameUnordered(got, []byte(s.Body), "methods")
		})
}
