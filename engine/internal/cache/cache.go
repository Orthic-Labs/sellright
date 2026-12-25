// Package cache purges storefront pages from the edge cache (Cloudflare) after a change commits. A purge is never a condition
// of the change: a store without Cloudflare settings purges nothing, and a failure is logged, retried and, for edits that write
// a row in the same transaction, never forgotten. Stock changes purge nothing, because cached pages hold no stock.
package cache

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/content"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/manifest"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Config holds the environment. The ...ByStore values are "slug=value,..." lists that win over the plain ones.
type Config struct {
	StorefrontURL string // STOREFRONT_URL
	OriginByStore string // STOREFRONT_ORIGIN_BY_STORE
	Token         secrets.Secret
	TokenByStore  secrets.Secret
	Zone          string // CLOUDFLARE_ZONE_ID
	ZoneByStore   string // CLOUDFLARE_ZONE_ID_BY_APP
	HostsByStore  string // STOREFRONT_HOSTS_BY_STORE: "slug=host|host"
	ZoneByHost    string // CLOUDFLARE_ZONE_ID_BY_HOST: "host=zone,..."
}

func ConfigFromLookup(get func(string) (string, bool)) Config {
	v := func(name string) string { s, _ := get(name); return s }
	c := Config{StorefrontURL: v("STOREFRONT_URL"), OriginByStore: v("STOREFRONT_ORIGIN_BY_STORE"), Token: secrets.Secret(v("CLOUDFLARE_API_TOKEN")),
		TokenByStore: secrets.Secret(v("CLOUDFLARE_API_TOKEN_BY_APP")), Zone: v("CLOUDFLARE_ZONE_ID"), ZoneByStore: v("CLOUDFLARE_ZONE_ID_BY_APP"),
		HostsByStore: v("STOREFRONT_HOSTS_BY_STORE"), ZoneByHost: v("CLOUDFLARE_ZONE_ID_BY_HOST")}
	if c.StorefrontURL == "" {
		c.StorefrontURL = "https://store.example.com"
	}
	return c
}

// lookup reads one key of a "key=value,..." list. The last entry wins.
func lookup(list, key string) (value string) {
	key = jsnum.Lower(jsnum.Trim(key))
	for _, entry := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == '\n' || r == ';' }) {
		k, v, ok := strings.Cut(entry, "=")
		if v = jsnum.Trim(v); ok && v != "" && key != "" && jsnum.Lower(jsnum.Trim(k)) == key {
			value = v
		}
	}
	return value
}

func (c *Config) origin(slug string) string {
	o := lookup(c.OriginByStore, slug)
	if o == "" {
		o = c.StorefrontURL
	}
	return strings.TrimRight(o, "/")
}

func (c *Config) token(slug string) secrets.Secret {
	if t := lookup(c.TokenByStore.Reveal(), slug); t != "" {
		return secrets.Secret(t)
	}
	return c.Token
}

func (c *Config) zone(slug string) string {
	if z := lookup(c.ZoneByStore, slug); z != "" {
		return z
	}
	return c.Zone
}

// hosts lists the extra names a store's shop is served on. None for the usual single-host store.
func (c *Config) hosts(slug string) []string {
	var out []string
	for h := range strings.SplitSeq(lookup(c.HostsByStore, slug), "|") {
		if h = jsnum.Lower(jsnum.Trim(h)); h != "" && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out
}

// Configured reports whether purges of the store have a zone and a token.
func (c *Config) Configured(slug string) bool {
	return c.token(slug) != "" && (c.zone(slug) != "" || slices.ContainsFunc(c.hosts(slug), func(h string) bool { return lookup(c.ZoneByHost, h) != "" }))
}

type Event string

const (
	BlogContent    Event = "blog-content"
	Collection     Event = "collection"
	StoreConfig    Event = "store-config"
	Maintenance    Event = "maintenance"
	ProductContent Event = "product-content"
)

type Outcome string

const (
	Purged  Outcome = "purged"
	Skipped Outcome = "skipped" // nothing to purge against; not a failure
	Failed  Outcome = "failed"
)

// spec is a list of URLs, or the store's whole host.
type spec struct {
	URLs       []string `json:"urls,omitempty"`
	Everything bool     `json:"everything,omitempty"`
}

const (
	endpoint       = "https://api.cloudflare.com/client/v4"
	attemptTimeout = 5 * time.Second
	maxAttempts    = 3
	backoff        = time.Second // then four times as long each time
	urlsPerCall    = 30
	hostsPerCall   = 100
	hostInstead    = 100 // past this many URLs one purge of the host is cheaper than many calls
)

// Options replaces the network address and the waiting time in tests.
type Options struct {
	Key          secrets.Key                     // opens the keys that owners connect
	Contain      func(*http.Client) *http.Client // keeps the calls inside a sandbox; nil does not
	TestEndpoint string
	TestBackoff  time.Duration
}

// Service implements manifest.Purger.
type Service struct {
	Config
	db       *tenancy.DB
	key      secrets.Key
	log      *slog.Logger
	base     context.Context
	endpoint string
	backoff  time.Duration
	client   *http.Client
	running  sync.WaitGroup
}

var _ manifest.Purger = (*Service)(nil)

// New returns a purger whose detached work lives until ctx ends.
func New(ctx context.Context, db *tenancy.DB, cfg Config, log *slog.Logger, o Options) (*Service, error) {
	if db == nil || log == nil || cfg.StorefrontURL == "" {
		return nil, errors.New("cache: a dependency is missing")
	}
	s := &Service{Config: cfg, db: db, key: o.Key, log: log, base: ctx, endpoint: endpoint, backoff: backoff,
		client: &http.Client{Timeout: attemptTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if o.Contain != nil {
		s.client = o.Contain(s.client)
	}
	if o.TestEndpoint != "" {
		u, err := url.Parse(o.TestEndpoint)
		if err != nil || u.Hostname() != "127.0.0.1" {
			return nil, errors.New("cache: a test endpoint must be on the loopback interface")
		}
		s.endpoint = o.TestEndpoint
	}
	if o.TestBackoff > 0 {
		s.backoff = o.TestBackoff
	}
	return s, nil
}

// Wait blocks until detached purges have ended.
func (s *Service) Wait() { s.running.Wait() }

func hostname(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func distinct(list []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range list {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// PurgeURLs purges absolute URLs once, on every host of the store. It is false without settings, for no URLs, and when any
// call was refused.
func (s *Service) PurgeURLs(ctx context.Context, slug string, urls []string) bool {
	if len(urls) == 0 {
		return false
	}
	l, err := s.link(ctx, slug)
	if err != nil {
		s.log.Error("cloudflare purge failed", "err", err, "storeSlug", slug, "count", len(urls))
	}
	return l != nil && s.purgeURLs(ctx, l, slug, urls)
}

func (s *Service) purgeURLs(ctx context.Context, l *link, slug string, urls []string) bool {
	hosts := s.hosts(slug)
	var all []string
	for _, raw := range urls {
		raw = l.at(raw)
		all = append(all, raw)
		if u, err := url.Parse(raw); err == nil && slices.Contains(hosts, strings.ToLower(u.Hostname())) {
			tail := raw[strings.Index(raw, u.Host)+len(u.Host):]
			if tail, _, _ = strings.Cut(tail, "#"); !strings.HasPrefix(tail, "/") {
				tail = "/" + tail
			}
			tail = asRequested(tail)
			for _, h := range hosts {
				all = append(all, u.Scheme+"://"+h+tail)
			}
		}
	}
	if len(hosts) > 0 {
		all = distinct(all)
	}
	return s.send(ctx, l, slug, "files", all, hostname, urlsPerCall)
}

// asRequested writes a path and query the way browsers request it, which is how the edge stored the page.
func asRequested(tail string) string {
	const hex, inPath, inQuery = "0123456789ABCDEF", "\"<>`{}^", "\"<>'"
	var b strings.Builder
	special := inPath
	for i := range len(tail) {
		c := tail[i]
		if c == '?' {
			special = inQuery
		}
		if c <= ' ' || c > '~' || strings.IndexByte(special, c) >= 0 {
			b.Write([]byte{'%', hex[c>>4], hex[c&15]})
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func (s *Service) purgeHost(ctx context.Context, l *link, slug, host string) bool {
	list := []string{host}
	if siblings := s.hosts(slug); slices.Contains(siblings, strings.ToLower(host)) {
		list = distinct(append(list, siblings...))
	}
	return s.send(ctx, l, slug, "hosts", list[:min(len(list), hostsPerCall)], strings.ToLower, hostsPerCall)
}

// send groups items by zone and purges each group in batches. One failure does not stop the rest.
func (s *Service) send(ctx context.Context, l *link, slug, field string, items []string, hostOf func(string) string, batch int) bool {
	var zones []string
	groups := map[string][]string{}
	for _, item := range items {
		zone := l.zone(hostOf(item))
		if groups[zone] == nil {
			zones = append(zones, zone)
		}
		groups[zone] = append(groups[zone], item)
	}
	ok := true
	for _, zone := range zones {
		if zone == "" {
			s.log.Error("cloudflare purge has no zone for host", "storeSlug", slug, "count", len(groups[zone]))
			ok = false
			continue
		}
		for part := range slices.Chunk(groups[zone], batch) {
			if _, _, err := s.ask(ctx, l.token, http.MethodPost, "/zones/"+zone+"/purge_cache", map[string][]string{field: part}); err != nil {
				s.log.Error("cloudflare purge failed", "err", err, "storeSlug", slug, "count", len(part))
				ok = false
			}
		}
	}
	return ok
}

// run purges with retries and reports the last failure once, under the name the alerting looks for.
func (s *Service) run(ctx context.Context, event Event, slug string, what spec, attempts int, quiet bool) Outcome {
	origin := s.origin(slug)
	if origin == "" {
		return Skipped
	}
	l, unread := s.link(ctx, slug)
	if unread == nil && l == nil {
		return Skipped
	}
	if unread != nil && event == Maintenance { // the switch has to work without a database, and at once
		s.log.Warn("the edge cache was not cleared: without the database it is unknown whether the store has a Cloudflare connection", "err", unread, "storeSlug", slug)
		return Skipped
	}
	urls := distinct(what.URLs)
	whole := what.Everything || len(urls) > hostInstead
	host := hostname(origin)
	for n := range attempts {
		if n > 0 {
			select {
			case <-ctx.Done():
				return Failed
			case <-time.After(s.backoff << (2 * (n - 1))):
			}
		}
		if unread != nil && n > 0 {
			if l, unread = s.link(ctx, slug); unread == nil && l == nil {
				return Skipped
			}
		}
		if unread != nil {
			s.log.Error("the store's Cloudflare connection could not be read", "err", unread, "storeSlug", slug)
			continue
		}
		try, cancel := context.WithTimeout(ctx, attemptTimeout)
		ok := false
		if whole {
			ok = s.purgeHost(try, l, slug, hostname(l.at(origin)))
		} else {
			ok = len(urls) > 0 && s.purgeURLs(try, l, slug, urls)
		}
		cancel()
		if ok {
			return Purged
		}
	}
	if quiet {
		s.log.Warn("cache purge retry failed (queued for another attempt)", "event", event, "storeSlug", slug)
	} else {
		s.log.Error("cache purge failed after retries", "alert", "cache_purge_failed", "event", event, "storeSlug", slug, "host", host, "urlCount", len(urls), "attempts", attempts)
	}
	return Failed
}

// StandardURLs is the home page, the shop list and the sitemaps that name products.
func (s *Service) StandardURLs(slug string) []string {
	o := s.origin(slug)
	return []string{o + "/", o + "/shop/", o + "/sitemap.xml", o + "/sitemap-products.xml"}
}

func (s *Service) productSpec(slug string, scope *manifest.PurgeScope) spec {
	if scope == nil { // the affected pages are not known
		return spec{Everything: true}
	}
	o, urls := s.origin(slug), s.StandardURLs(slug)
	for _, p := range scope.ProductPaths {
		if p != "" {
			urls = append(urls, o+p)
		}
	}
	collections := slices.DeleteFunc(distinct(scope.CollectionSlugs), func(c string) bool { return c == "" })
	if len(collections) > 0 {
		urls = append(urls, o+"/sitemap-collections.xml")
	}
	for _, c := range collections {
		urls = append(urls, o+content.CollectionPath(c))
	}
	return spec{URLs: distinct(urls)}
}

// AfterPublish purges the pages of changed products after their new files are live, never before: an edge that refilled in
// between would keep the old page.
func (s *Service) AfterPublish(ctx context.Context, slug string, scope *manifest.PurgeScope) bool {
	return s.run(ctx, ProductContent, slug, s.productSpec(slug, scope), maxAttempts, false) != Failed
}

// Detached purges the pages of changed products where no catalogue files are published. Call it after the commit.
func (s *Service) Detached(slug string, scope *manifest.PurgeScope) {
	s.fire(ProductContent, slug, s.productSpec(slug, scope), nil)
}

// PurgeHost purges the whole shop and waits: a maintenance switch has to be visible before its command returns.
func (s *Service) PurgeHost(ctx context.Context, slug string) Outcome {
	return s.run(ctx, Maintenance, slug, spec{Everything: true}, maxAttempts, false)
}

// QueueBlog, QueueCollections and QueueStoreConfig record a purge in the edit's own transaction and try it right after the
// commit. An edit that rolls back leaves nothing.

func (s *Service) QueueBlog(ctx context.Context, tx *tenancy.Tx, slug string, posts ...string) {
	o := s.origin(slug)
	urls := []string{o + "/", o + "/blog/", o + "/sitemap-blog.xml", o + "/sitemap.xml"}
	for _, p := range distinct(posts) {
		if p != "" {
			urls = append(urls, o+"/blog/"+jsval.EncodeComponent(p)+"/")
		}
	}
	s.queue(ctx, tx, BlogContent, slug, spec{URLs: urls})
}

func (s *Service) QueueCollections(ctx context.Context, tx *tenancy.Tx, slug string, collections ...string) {
	o := s.origin(slug)
	urls := []string{o + "/shop/", o + "/sitemap-collections.xml", o + "/sitemap.xml"}
	for _, c := range distinct(collections) {
		if c != "" {
			urls = append(urls, o+content.CollectionPath(c))
		}
	}
	s.queue(ctx, tx, Collection, slug, spec{URLs: urls})
}

// QueueGalleries purges the pages of galleries and their list; no slug, no purge.
func (s *Service) QueueGalleries(ctx context.Context, tx *tenancy.Tx, slug string, galleries ...string) {
	if galleries = distinct(galleries); len(galleries) == 0 {
		return
	}
	o := s.origin(slug)
	what := spec{URLs: []string{o + "/", o + "/galleries/", o + "/sitemap-galleries.xml", o + "/sitemap.xml"}}
	for _, g := range galleries {
		what.URLs = append(what.URLs, o+content.GalleryPath(g))
	}
	if len(galleries) > 100 {
		what = spec{Everything: true}
	}
	s.queue(ctx, tx, Collection, slug, what)
}

func (s *Service) QueueStoreConfig(ctx context.Context, tx *tenancy.Tx, slug string) {
	s.queue(ctx, tx, StoreConfig, slug, spec{Everything: true})
}

func (s *Service) queue(ctx context.Context, tx *tenancy.Tx, event Event, slug string, what spec) {
	id, err := insert(ctx, tx, event, slug, what)
	if err != nil {
		s.log.Error("failed to queue durable cache purge (in-memory retry only for this trigger)", "err", err, "event", event, "storeSlug", slug)
	}
	tx.AfterCommit(func() { s.fire(event, slug, what, &id) })
}

// fire starts the immediate attempt. queued is the row an edit already wrote; without one the row is written alongside.
func (s *Service) fire(event Event, slug string, what spec, queued *string) {
	s.running.Go(func() {
		row := make(chan string, 1)
		if queued != nil {
			row <- *queued
		} else {
			go func() {
				id := ""
				err := s.db.WithoutStore(s.base, func(ctx context.Context, tx *tenancy.Tx) (err error) {
					id, err = insert(ctx, tx, event, slug, what)
					return err
				})
				if err != nil {
					s.log.Error("failed to queue durable cache purge (in-memory retry only for this trigger)", "err", err, "event", event, "storeSlug", slug)
				}
				row <- id
			}()
		}
		outcome := s.run(s.base, event, slug, what, maxAttempts, false)
		if id := <-row; id != "" {
			if err := s.settle(id, outcome); err != nil {
				s.log.Error("failed to settle durable cache purge row (the drain retries it harmlessly)", "err", err)
			}
		}
	})
}

func parseSpec(raw string) (what spec, ok bool) {
	v := jsval.Parse(json.RawMessage(raw))
	if jsval.Get(v, "everything") == true {
		return spec{Everything: true}, true
	}
	list, ok := jsval.Get(v, "urls").([]any)
	for _, u := range list {
		if s, isText := u.(string); isText {
			what.URLs = append(what.URLs, s)
		}
	}
	return what, ok
}
