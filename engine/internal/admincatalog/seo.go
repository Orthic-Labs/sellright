package admincatalog

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/content"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// set gives a key a value where it stands, or adds it at the end. drop removes one.
func set(o obj, key string, v any) obj {
	if i := slices.IndexFunc(o, func(f jsval.Field) bool { return f.Key == key }); i >= 0 {
		o[i].Value = v
		return o
	}
	return append(o, kv(key, v))
}

func drop(o obj, key string) obj {
	return slices.DeleteFunc(o, func(f jsval.Field) bool { return f.Key == key })
}

func object(v any) obj {
	switch v := v.(type) {
	case *reqin.Object:
		return without(v)
	case obj:
		return v
	}
	return obj{}
}

func encoded(v any) (string, error) { b, err := jsonx.Marshal(v); return string(b), err }

func value(o obj, key string) any {
	if i := slices.IndexFunc(o, func(f jsval.Field) bool { return f.Key == key }); i >= 0 {
		return o[i].Value
	}
	return nil
}

// changed is one edit of store.config: the config before and after.
type changed struct{ before, after obj }

// editConfig changes store.config under the store's row lock, so that two admins editing different settings cannot undo each
// other. record runs in the same transaction. An edit that changes nothing writes nothing, but is still recorded.
func (s *Service) editConfig(c *call, edit func(config obj) obj, record func(ctx context.Context, tx *tenancy.Tx, e changed) error) (e changed, err error) {
	err = s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
		var raw string
		if err := tx.QueryRow(ctx, "select coalesce(config, '{}')::text from store where id = $1 for no key update", tx.StoreID()).Scan(&raw); err != nil {
			return err
		}
		stored, err := reqin.Decode([]byte(raw))
		if err != nil {
			return err
		}
		e.before = object(stored)
		e.after = edit(object(stored))
		old, err := encoded(e.before)
		if err != nil {
			return err
		}
		next, err := encoded(e.after)
		if err != nil {
			return err
		}
		if old != next {
			if _, err := tx.Exec(ctx, "update store set config = $2::text::jsonb where id = $1", tx.StoreID(), next); err != nil {
				return err
			}
		}
		if err := record(ctx, tx, e); err != nil {
			return err
		}
		if old != next { // reviews and seo both reach the page shell
			s.Cache.QueueStoreConfig(ctx, tx, c.st.Slug)
		}
		return nil
	})
	if err != nil {
		return e, err
	}
	s.StoreChanged(c.st.Slug)
	if err := s.DB.WithoutStore(c.Context(), func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, "select pg_notify('store_cache_invalidate', $1)", `{"slug":`+quoted(c.st.Slug)+`}`)
		return err
	}); err != nil {
		s.Log.Error("store cache invalidation broadcast failed (60s TTL is the fallback)", "err", err)
	}
	return e, nil
}

func quoted(s string) string { q, _ := encoded(s); return q }

func (s *Service) seoOf(c *call) (content.SEO, error) {
	st := stores.Store{}
	err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "select name, config from store where id = $1", tx.StoreID()).Scan(&st.Name, &st.Config)
	})
	return content.SEOFor(&st), err
}

// SEOConfig is GET /v1/admin/seo/config: the settings in effect, defaults included.
func (s *Service) SEOConfig() Handler { return s.route(input{}, s.showSEO) }

func (s *Service) showSEO(c *call) error {
	seo, err := s.seoOf(c)
	if err != nil {
		return err
	}
	return c.ok(append(seo.Admin(), kv("indexNowConfigured", seo.IndexNowKey() != "")))
}

var productPattern = regexp.MustCompile(`^/[^` + jsval.SpaceClass + `?#]*$`)

// span is a pair of days, the first not above the second.
func span() reqin.Type {
	inOrder := func(v any) bool {
		l, _ := v.([]any)
		if len(l) != 2 {
			return true // the length has its own complaint
		}
		a, okA := l[0].(float64)
		b, okB := l[1].(float64)
		return !okA || !okB || a <= b || a > 365 || b < 0
	}
	return reqin.Optional(reqin.Array(reqin.Int(reqin.AtLeast(0), reqin.AtMost(365)), reqin.Min(2), reqin.Max(2), reqin.Refine(inOrder, "min must not exceed max")))
}

func seoPatch() reqin.Type {
	opt, nul := reqin.Optional, reqin.Nullish
	url, line := reqin.String(reqin.URL()), reqin.Optional(reqin.String(reqin.Max(200)))
	address := reqin.Shape(field("streetAddress", line), field("addressLocality", line), field("addressRegion", line), field("postalCode", line), field("addressCountry", line))
	country := reqin.String(reqin.Pattern(`^[A-Za-z]{2}$`))
	lines, block := opt(reqin.Array(reqin.String(reqin.Max(500)))), nul(reqin.String(reqin.Max(16384)))
	pattern := reqin.Refine(func(v any) bool {
		p, _ := v.(string)
		return productPattern.MatchString(p) && !strings.HasPrefix(p, "//") && strings.Count(p, "{slug}") == 1
	}, "must be an absolute path containing {slug}, e.g. /shop/{slug}/")
	oneSlash := reqin.Refine(func(v any) bool { p, _ := v.(string); return !strings.HasPrefix(p, "//") }, "an absolute path such as /shop")
	return reqin.Shape(field("siteUrl", nul(url)), field("contactEmail", nul(reqin.String(reqin.Email()))),
		field("organization", opt(reqin.Shape(field("name", anyText), field("logo", nul(url)), field("sameAs", opt(reqin.Array(url))), field("image", nul(url)), field("description", nul(reqin.String(reqin.Max(1000)))),
			field("telephone", nul(reqin.String(reqin.Max(40)))), field("founder", nul(reqin.Shape(field("name", text(1, 200)), field("id", opt(url))))), field("address", nul(address))))),
		field("searchPath", nul(reqin.String(reqin.Pattern(`^\/[^`+jsval.SpaceClass+`?#{}]*$`), oneSlash))),
		field("shipping", nul(reqin.Shape(field("rate", reqin.String(reqin.Pattern(`^\d{1,6}(\.\d{1,2})?$`))), field("country", country), field("handlingDays", span()), field("transitDays", span())))),
		field("returns", nul(reqin.Shape(field("days", reqin.Int(reqin.AtLeast(1), reqin.AtMost(365))), field("country", country), field("fees", reqin.Enum("customer", "free"))))),
		field("robotsDisallow", opt(reqin.Array(reqin.String()))), field("staticPaths", opt(reqin.Array(reqin.String()))), field("productUrlPattern", nul(reqin.String(pattern))),
		field("indexNowKey", nul(reqin.String(reqin.Pattern(`(?i)^[a-f0-9]{8,128}$`)))), field("robotsHeader", lines), field("robotsDirectives", lines), field("robotsExtra", block),
		field("robotsSitemaps", opt(reqin.Array(reqin.String(reqin.Pattern(`^\/?[A-Za-z0-9._\/-]+$`))))), field("robotsFooter", block))
}

// patchSEO applies the sent fields to config.seo. null clears a setting; an empty list brings its defaults back.
func patchSEO(seo obj, b *reqin.Object) obj {
	old := slices.Clone(seo)
	for _, k := range b.Keys() {
		v := b.Value(k)
		switch k {
		case "siteUrl", "contactEmail":
			seo = set(seo, k, v)
		case "organization":
			org := object(value(old, k))
			for _, f := range object(v) {
				org = set(org, f.Key, f.Value)
			}
			seo = set(seo, k, org)
		case "indexNowKey":
			seo = set(seo, "indexNow", set(object(value(old, "indexNow")), "key", v))
		case "robotsDisallow", "staticPaths":
			if len(b.List(k)) == 0 {
				if v = content.DefaultStaticPaths(); k == "robotsDisallow" {
					v = content.DefaultRobotsDisallow()
				}
			}
			seo = set(seo, k, v)
		default:
			if v == nil {
				seo = drop(seo, k)
			} else {
				seo = set(seo, k, v)
			}
		}
	}
	return seo
}

// UpdateSEOConfig is PATCH /v1/admin/seo/config.
func (s *Service) UpdateSEOConfig() Handler {
	return s.route(input{body: seoPatch(), may: []func(*auth.StoreAccess) error{auth.RequireManage}}, func(c *call) error {
		if _, err := s.editConfig(c, func(config obj) obj {
			old, _ := encoded(object(value(config, "seo")))
			seo := patchSEO(object(value(config, "seo")), c.body)
			if next, err := encoded(seo); err == nil && next == old { // no empty block for a store that has none
				return config
			}
			return set(config, "seo", seo)
		}, func(ctx context.Context, tx *tenancy.Tx, e changed) error {
			from, err := encoded(object(value(e.before, "seo")))
			if err != nil {
				return err
			}
			to, err := encoded(object(value(e.after, "seo")))
			if err != nil {
				return err
			}
			return c.audit(ctx, tx, "store", tx.StoreID(), "seo_config_updated", nil, from, to)
		}); err != nil {
			return err
		}
		return s.showSEO(c)
	})
}

var (
	errNoKey  = refuse(http.StatusConflict, "IndexNow is not configured for this store — set indexNowKey via PATCH /v1/admin/seo/config first")
	errNoSite = refuse(http.StatusConflict, "siteUrl is not configured for this store — set it via PATCH /v1/admin/seo/config first")
)

const indexNowURL = "https://api.indexnow.org/indexnow" // fixed: no store setting decides where this goes

type submission struct {
	OK     bool   `json:"ok"`
	Status int    `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
}

// submit tells the search engines about URLs. A failure is an answer, not an error: nothing was lost by it.
func (s *Service) submit(ctx context.Context, seo *content.SEO, urls []string) (submission, error) {
	if seo.SiteURL() == "" {
		return submission{Error: "siteUrl is not configured for this store"}, nil
	}
	var list []string
	seen := map[string]bool{}
	for _, u := range urls {
		if u = jsnum.Trim(u); u != "" && !seen[u] {
			seen[u] = true
			list = append(list, u)
		}
	}
	if len(list) == 0 {
		return submission{Error: "no URLs to submit"}, nil
	}
	_, host, _ := strings.Cut(seo.SiteURL(), "://")
	body, err := jsonx.Marshal(obj{kv("host", host), kv("key", seo.IndexNowKey()), kv("keyLocation", seo.SiteURL()+"/"+seo.IndexNowKey()+".txt"), kv("urlList", list)})
	if err != nil {
		return submission{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, indexNowURL, bytes.NewReader(body))
	if err != nil {
		return submission{}, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	res, err := s.IndexNow(req)
	if errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err) {
		return submission{Error: "The operation was aborted due to timeout"}, nil
	}
	if err != nil {
		return submission{Error: "fetch failed"}, nil
	}
	res.Body.Close()
	return submission{OK: res.StatusCode >= 200 && res.StatusCode < 300, Status: res.StatusCode}, nil
}

// SubmitIndexNow is POST /v1/admin/seo/indexnow/submit.
func (s *Service) SubmitIndexNow() Handler {
	body := reqin.Shape(field("urls", reqin.Array(reqin.String(reqin.URL()), reqin.Min(1), reqin.Max(10000))))
	return s.route(writing("", body), func(c *call) error {
		seo, err := s.seoOf(c)
		if err != nil {
			return err
		}
		if seo.IndexNowKey() == "" {
			return errNoKey
		}
		out, err := s.submit(c.Context(), &seo, texts(c.body.List("urls")))
		if err != nil {
			return err
		}
		return c.ok(out)
	})
}

func (s *Service) sitemapsOf(c *call, seo *content.SEO) (files []content.SitemapFile, total int, err error) {
	err = s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		files, err = seo.Sitemaps(ctx, tx)
		return err
	})
	for _, f := range files {
		total += len(f.URLs)
	}
	return files, total, err
}

// Sitemaps is GET /v1/admin/seo/sitemaps: what the shop's sitemaps list now, 2000 lines of each file.
func (s *Service) Sitemaps() Handler {
	const most = 2000
	return s.route(input{}, func(c *call) error {
		seo, err := s.seoOf(c)
		if err != nil {
			return err
		}
		site := seo.SiteURL()
		flags := obj{kv("indexNowConfigured", seo.IndexNowKey() != ""), kv("cloudflareConfigured", s.Cache.Configured(c.Context(), c.st.Slug))}
		if site == "" {
			return c.ok(append(obj{kv("configured", false), kv("siteUrl", nil), kv("indexUrl", nil), kv("totalUrls", 0), kv("files", []any{})}, flags...))
		}
		files, total, err := s.sitemapsOf(c, &seo)
		if err != nil {
			return err
		}
		shown := make([]obj, len(files))
		for i, f := range files {
			n := len(f.URLs)
			shown[i] = obj{kv("name", f.Name), kv("url", site+"/"+f.Name), kv("kind", f.Kind), kv("count", n), kv("urls", f.URLs[:min(n, most)]), kv("truncated", n > most)}
		}
		return c.ok(append(obj{kv("configured", true), kv("siteUrl", site), kv("indexUrl", site+"/sitemap.xml"), kv("totalUrls", total), kv("files", shown)}, flags...))
	})
}

// RefreshSitemaps is POST /v1/admin/seo/sitemaps/refresh. Sitemaps are built on every request, so refreshing means dropping
// the copies at the edge and, when asked, telling the search engines.
func (s *Service) RefreshSitemaps() Handler {
	type told struct {
		Attempted bool    `json:"attempted"`
		Submitted int     `json:"submitted"`
		OK        *bool   `json:"ok"`
		Status    *int    `json:"status"`
		Error     *string `json:"error"`
	}
	return s.route(writing("", reqin.Shape(field("indexNow", reqin.Default(reqin.Bool(), false)))), func(c *call) error {
		seo, err := s.seoOf(c)
		if err != nil {
			return err
		}
		site := seo.SiteURL()
		if site == "" {
			return errNoSite
		}
		if c.body.Flag("indexNow") && seo.IndexNowKey() == "" {
			return errNoKey
		}
		files, total, err := s.sitemapsOf(c, &seo)
		if err != nil {
			return err
		}
		// The collection file is purged even while nothing lists it: a cached copy must not outlive the last collection.
		var purge []string
		for _, name := range []string{"", "-main", "-products", "-collections", "-blog"} {
			purge = append(purge, site+"/sitemap"+name+".xml")
		}
		configured := s.Cache.Configured(c.Context(), c.st.Slug)
		purged := configured && s.Cache.PurgeURLs(c.Context(), c.st.Slug, purge)
		var out told
		if c.body.Flag("indexNow") {
			var urls []string
			seen := map[string]bool{}
			for _, f := range files {
				for _, u := range f.URLs {
					if !seen[u.Loc] {
						seen[u.Loc] = true
						urls = append(urls, u.Loc)
					}
				}
			}
			urls = urls[:min(len(urls), 10000)]
			r, err := s.submit(c.Context(), &seo, urls)
			if err != nil {
				return err
			}
			out.Attempted, out.OK = true, &r.OK
			if r.OK {
				out.Submitted = len(urls)
			}
			if r.Status != 0 {
				out.Status = &r.Status
			}
			if r.Error != "" {
				out.Error = &r.Error
			}
		}
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			return c.audit(ctx, tx, "store", tx.StoreID(), "sitemaps_refreshed", obj{kv("totalUrls", total), kv("cdnConfigured", configured), kv("cdnPurged", purged), kv("indexNow", out)})
		}); err != nil {
			return err
		}
		return c.ok(obj{kv("totalUrls", total), kv("cdn", obj{kv("configured", configured), kv("purged", purged), kv("urls", purge)}), kv("indexNow", out)})
	})
}
