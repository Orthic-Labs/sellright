package admincatalog

import (
	"crypto/subtle"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
)

// PurgeCache is POST /v1/admin/cache/purge, for deploy scripts. A shared token admits it, not an admin session. Every attempt
// spends the caller's budget before the token is compared, so that the token cannot be guessed at speed.
func (s *Service) PurgeCache() Handler {
	body := reqin.Shape(field("storeSlug", reqin.String(reqin.Min(1))), field("urls", reqin.Optional(reqin.Array(reqin.String(reqin.URL()), reqin.Max(100)))))
	return func(w http.ResponseWriter, r *http.Request) error {
		b, err := reqin.Body(r, body)
		if err != nil {
			return reqin.AdminError(err)
		}
		if s.CacheAdminToken == "" {
			return refuse(http.StatusServiceUnavailable, "CACHE_ADMIN_TOKEN is not configured")
		}
		wait, err := s.Limiter.AttemptRetryAfter(r.Context(), s.ClientIP(r), "cache-purge")
		if err != nil {
			return err
		}
		if wait > 0 {
			e := httpx.NewError(http.StatusTooManyRequests, "", "rate limited — try again shortly")
			e.RetryAfter = time.Duration(wait) * time.Second
			return e
		}
		token, _ := auth.Header(r, auth.CacheAdminTokenHeader)
		if subtle.ConstantTimeCompare([]byte(token), []byte(s.CacheAdminToken.Reveal())) != 1 {
			return refuse(http.StatusUnauthorized, "invalid or missing cache admin token")
		}
		slug := b.Text("storeSlug")
		if !s.Cache.Configured(r.Context(), slug) {
			return httpx.WriteJSON(w, http.StatusOK, obj{kv("ok", true), kv("purged", false), kv("reason", "no Cloudflare zone/token configured for this store")})
		}
		urls := texts(b.List("urls"))
		if len(urls) == 0 {
			urls = s.Cache.StandardURLs(slug)
		}
		return httpx.WriteJSON(w, http.StatusOK, obj{kv("ok", true), kv("purged", s.Cache.PurgeURLs(r.Context(), slug, urls))})
	}
}
