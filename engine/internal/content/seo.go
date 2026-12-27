package content

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

var (
	errSiteURL  = httpx.NewError(http.StatusServiceUnavailable, "SITE_URL_NOT_CONFIGURED", "siteUrl not configured for this store")
	errIndexNow = httpx.NewError(http.StatusNotFound, "INDEXNOW_NOT_CONFIGURED", "IndexNow is not configured for this store")
	errProduct  = httpx.NewError(http.StatusNotFound, "PRODUCT_NOT_FOUND", "not found")
)

// site resolves the store and refuses one without a public address: relative or guessed URLs would be worse than none.
func (s *Service) site(r *http.Request) (*Store, SEO, error) {
	st, err := s.StoreFor(r)
	if err != nil {
		return nil, SEO{}, err
	}
	c := SEOFor(st)
	if c.siteURL == "" {
		return nil, SEO{}, errSiteURL
	}
	return st, c, nil
}

type page struct {
	path     string
	lastmod  string   // "" for none
	pictures []string // paths below /assets
}

var xmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")

const (
	xmlHeader  = `<?xml version="1.0" encoding="UTF-8"?>`
	sitemapNS  = "http://www.sitemaps.org/schemas/sitemap/0.9"
	fiveMinute = "public, max-age=300"
)

func writeXML(w http.ResponseWriter, body string) error {
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", fiveMinute)
	_, err := w.Write([]byte(body))
	return err
}

func writeURLs(w http.ResponseWriter, site string, pages []page) error {
	var b strings.Builder
	b.WriteString(xmlHeader + `<urlset xmlns="` + sitemapNS + `"`)
	if slices.ContainsFunc(pages, func(p page) bool { return len(p.pictures) > 0 }) {
		b.WriteString(` xmlns:image="http://www.google.com/schemas/sitemap-image/1.1"`)
	}
	b.WriteString(">")
	for _, p := range pages {
		b.WriteString("<url><loc>" + xmlEscaper.Replace(site+p.path) + "</loc>")
		if p.lastmod != "" {
			b.WriteString("<lastmod>" + p.lastmod + "</lastmod>")
		}
		for _, picture := range p.pictures {
			b.WriteString("<image:image><image:loc>" + xmlEscaper.Replace(site+"/assets/"+picture) + "</image:loc></image:image>")
		}
		b.WriteString("</url>")
	}
	b.WriteString("</urlset>")
	return writeXML(w, b.String())
}

// entries runs a query of slug, name and updated_at and turns each row into a page.
func (s *Service) entries(ctx context.Context, st *Store, sql string, path func(slug string) string) ([]page, error) {
	var out []page
	err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		out, err = entries(ctx, tx, sql, path)
		return err
	})
	return out, err
}

func entries(ctx context.Context, tx *tenancy.Tx, sql string, path func(slug string) string) ([]page, error) {
	var out []page
	rows, err := tx.Query(ctx, sql, tx.StoreID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var slug, name string
		var updated time.Time
		if err := rows.Scan(&slug, &name, &updated); err != nil {
			return nil, err
		}
		if sql != productEntries || !junk(name, slug) {
			out = append(out, page{path: path(slug), lastmod: jsval.ISO(updated)})
		}
	}
	return out, rows.Err()
}

func postPath(slug string) string { return "/blog/" + jsval.EncodeComponent(slug) + "/" }

// SitemapURL is one line of a sitemap. LastMod is nil for a fixed page.
type SitemapURL struct {
	Loc     string  `json:"loc"`
	LastMod *string `json:"lastmod"`
}

// SitemapFile is one file of the index with everything it lists.
type SitemapFile struct {
	Name, Kind string
	URLs       []SitemapURL
}

// Sitemaps lists what the public sitemap routes serve, for the admin's preview. The store must have a site address.
func (c *SEO) Sitemaps(ctx context.Context, tx *tenancy.Tx) ([]SitemapFile, error) {
	fixed := make([]page, len(c.staticPaths))
	for i, p := range c.staticPaths {
		fixed[i].path = p
	}
	products, err := entries(ctx, tx, productEntries, c.ProductPath)
	if err != nil {
		return nil, err
	}
	collections, err := entries(ctx, tx, collectionEntries, CollectionPath)
	if err != nil {
		return nil, err
	}
	shown, err := galleries(ctx, tx)
	if err != nil {
		return nil, err
	}
	posts, err := entries(ctx, tx, postEntries, postPath)
	if err != nil {
		return nil, err
	}
	var files []SitemapFile
	for _, f := range []struct {
		kind  string
		pages []page
	}{{"main", fixed}, {"products", products}, {"collections", collections}, {"galleries", shown}, {"blog", posts}} {
		if (f.kind == "collections" || f.kind == "galleries") && len(f.pages) == 0 {
			continue
		}
		urls := make([]SitemapURL, len(f.pages))
		for i, p := range f.pages {
			urls[i].Loc = c.siteURL + p.path
			if p.lastmod != "" {
				urls[i].LastMod = &p.lastmod
			}
		}
		files = append(files, SitemapFile{"sitemap-" + f.kind + ".xml", f.kind, urls})
	}
	return files, nil
}

var (
	junkWords = []string{"history", "test", "tests", "sample", "samples", "demo", "demos"}
	junkText  = regexp.MustCompile(`(?i)sdfsdf`)
)

// junk marks test and placeholder products, which stay out of the product sitemap. It compares whole words: "Greatest" and
// "Demolition" are real products (#500). Anything but a letter ends a word. Case is folded letter by letter, not lowercased,
// because lowercasing can turn one letter into a letter and a mark.
func junk(name, slug string) bool {
	return slices.ContainsFunc([]string{name, slug}, func(s string) bool {
		words := strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) })
		return junkText.MatchString(s) || slices.ContainsFunc(words, func(w string) bool {
			return slices.ContainsFunc(junkWords, func(j string) bool { return strings.EqualFold(w, j) })
		})
	})
}

// whileSelling leaves out the pages that a store has only while it sells (Selling).
const whileSelling = ` and exists (select 1 from store where id = $1 and config->'selling' is distinct from 'false') `

const (
	productEntries = "select slug, name, updated_at from product where store_id = $1 and status = 'active' and deleted_at is null" + whileSelling + "order by slug"
	// A collection that holds pictures and no product has its page among the galleries.
	collectionEntries = "with recursive " + holdingPictures + ` select slug, name, updated_at from collection where store_id = $1 and published = true
		and (rules is not null or exists (select 1 from collection_product cp where cp.collection_id = collection.id)
			or id in (select id from shown) and id not in (select id from holding))` + whileSelling + "order by slug"
	postEntries = `select slug, title, updated_at from blog_post where store_id = $1 and is_published = true and (publish_date is null or publish_date <= now()) order by slug`
)

// shownCollections is a table of the published collections; an unpublished one hides those inside it.
const shownCollections = `shown as (select id, slug, parent_id, updated_at from collection where store_id = $1 and published and parent_id is null
	union select c.id, c.slug, c.parent_id, c.updated_at from shown join collection c on c.parent_id = shown.id where c.store_id = $1 and c.published)`

// holdingPictures adds a table of those with pictures, in themselves or in one inside.
const holdingPictures = shownCollections + `, holding as (select id, parent_id from shown where exists (select 1 from collection_asset ca where ca.store_id = $1 and ca.collection_id = shown.id)
	union select s.id, s.parent_id from holding join shown s on s.id = holding.parent_id)`

// galleries are the pages of the collections that hold pictures, in themselves or in one inside, each with its first 1,000
// pictures, the most a search engine reads for a page.
func galleries(ctx context.Context, tx *tenancy.Tx) (out []page, err error) {
	rows, err := tx.Query(ctx, "with recursive "+holdingPictures+`
		select slug, updated_at, array(select a.path from collection_asset ca join asset a on a.id = ca.asset_id where ca.store_id = $1 and ca.collection_id = shown.id order by ca.position, ca.asset_id limit 1000)
		from shown where id in (select id from holding) order by slug`, tx.StoreID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var slug string
		var updated time.Time
		var pictures []string
		if err := rows.Scan(&slug, &updated, &pictures); err != nil {
			return nil, err
		}
		out = append(out, page{GalleryPath(slug), jsval.ISO(updated), pictures})
	}
	return out, rows.Err()
}

func (s *Service) galleries(ctx context.Context, st *Store) (out []page, err error) {
	err = s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		out, err = galleries(ctx, tx)
		return err
	})
	return out, err
}

// SitemapGalleries is GET /v1/shop/seo/sitemap-galleries.xml.
func (s *Service) SitemapGalleries(w http.ResponseWriter, r *http.Request) error {
	st, c, err := s.site(r)
	if err != nil {
		return err
	}
	pages, err := s.galleries(r.Context(), st)
	if err != nil {
		return err
	}
	return writeURLs(w, c.siteURL, pages)
}

// Sitemap is GET /v1/shop/seo/sitemap.xml. The sitemaps of collections and galleries are listed only when they have pages.
func (s *Service) Sitemap(w http.ResponseWriter, r *http.Request) error {
	st, c, err := s.site(r)
	if err != nil {
		return err
	}
	collections, err := s.entries(r.Context(), st, collectionEntries, CollectionPath)
	if err != nil {
		return err
	}
	names := []string{"sitemap-main.xml", "sitemap-products.xml", "sitemap-blog.xml"}
	if len(collections) > 0 {
		names = slices.Insert(names, 2, "sitemap-collections.xml")
	}
	shown, err := s.galleries(r.Context(), st)
	if err != nil {
		return err
	}
	if len(shown) > 0 {
		names = slices.Insert(names, len(names)-1, "sitemap-galleries.xml")
	}
	body := xmlHeader + `<sitemapindex xmlns="` + sitemapNS + `">`
	for _, n := range names {
		body += "<sitemap><loc>" + xmlEscaper.Replace(c.siteURL+"/"+n) + "</loc></sitemap>"
	}
	return writeXML(w, body+"</sitemapindex>")
}

// SitemapMain is GET /v1/shop/seo/sitemap-main.xml.
func (s *Service) SitemapMain(w http.ResponseWriter, r *http.Request) error {
	_, c, err := s.site(r)
	if err != nil {
		return err
	}
	pages := make([]page, len(c.staticPaths))
	for i, p := range c.staticPaths {
		pages[i].path = p
	}
	return writeURLs(w, c.siteURL, pages)
}

func (s *Service) sitemapOf(w http.ResponseWriter, r *http.Request, sql string, path func(*SEO) func(string) string) error {
	st, c, err := s.site(r)
	if err != nil {
		return err
	}
	pages, err := s.entries(r.Context(), st, sql, path(&c))
	if err != nil {
		return err
	}
	return writeURLs(w, c.siteURL, pages)
}

// SitemapProducts is GET /v1/shop/seo/sitemap-products.xml.
func (s *Service) SitemapProducts(w http.ResponseWriter, r *http.Request) error {
	return s.sitemapOf(w, r, productEntries, func(c *SEO) func(string) string { return c.ProductPath })
}

// SitemapCollections is GET /v1/shop/seo/sitemap-collections.xml.
func (s *Service) SitemapCollections(w http.ResponseWriter, r *http.Request) error {
	return s.sitemapOf(w, r, collectionEntries, func(*SEO) func(string) string { return CollectionPath })
}

// SitemapBlog is GET /v1/shop/seo/sitemap-blog.xml.
func (s *Service) SitemapBlog(w http.ResponseWriter, r *http.Request) error {
	return s.sitemapOf(w, r, postEntries, func(*SEO) func(string) string { return postPath })
}

func trimRight(s string) string { return strings.TrimRightFunc(s, jsval.IsSpace) }

func slashed(p string) string {
	if strings.HasPrefix(p, "/") {
		return p
	}
	return "/" + p
}

func robotsTxt(c *SEO) string {
	var lines []string
	for _, h := range c.robotsHeader {
		if !strings.HasPrefix(h, "#") {
			h = "# " + h
		}
		lines = append(lines, h)
	}
	if len(lines) > 0 {
		lines = append(lines, "")
	}
	lines = append(append(append(lines, "User-agent: *"), c.robotsDirectives...), "Allow: /")
	for _, p := range c.robotsDisallow {
		lines = append(lines, "Disallow: "+slashed(p))
	}
	if c.robotsExtra != "" {
		lines = append(lines, "", c.robotsExtra)
	}
	// A comment that ends the extra block is the heading of the sitemaps: no blank line between them.
	if !strings.HasPrefix(c.robotsExtra[strings.LastIndexByte(c.robotsExtra, '\n')+1:], "#") {
		lines = append(lines, "")
	}
	lines = append(lines, "Sitemap: "+c.siteURL+"/sitemap.xml")
	for _, p := range c.robotsSitemaps {
		if p = slashed(p); p != "/sitemap.xml" {
			lines = append(lines, "Sitemap: "+c.siteURL+p)
		}
	}
	if c.robotsFooter != "" {
		lines = append(lines, "", c.robotsFooter)
	}
	return strings.Join(lines, "\n") + "\n"
}

func writeText(w http.ResponseWriter, body, cache string) error {
	w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
	w.Header().Set("Cache-Control", cache)
	_, err := w.Write([]byte(body))
	return err
}

// Robots is GET /v1/shop/seo/robots.txt.
func (s *Service) Robots(w http.ResponseWriter, r *http.Request) error {
	_, c, err := s.site(r)
	if err != nil {
		return err
	}
	return writeText(w, robotsTxt(&c), fiveMinute)
}

// IndexNowKey is GET /v1/shop/seo/indexnow-key.txt.
func (s *Service) IndexNowKey(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	c := SEOFor(st)
	if c.indexNowKey == "" {
		return errIndexNow
	}
	return writeText(w, c.indexNowKey, "public, max-age=3600")
}

// OrganizationLD is GET /v1/shop/seo/jsonld/organization.
func (s *Service) OrganizationLD(w http.ResponseWriter, r *http.Request) error {
	_, c, err := s.site(r)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", fiveMinute)
	return httpx.WriteJSON(w, http.StatusOK, jsval.Fields{{Key: "items", Value: []jsval.Fields{organizationLD(&c), websiteLD(&c)}}})
}

// ProductLD is GET /v1/shop/seo/jsonld/products/{slug}. Its offer holds the live price and availability, so it is never
// stored anywhere.
func (s *Service) ProductLD(w http.ResponseWriter, r *http.Request) error {
	slug := shopreq.Param(r, "slug")
	if slug == "" {
		return shopreq.NoRoute(w)
	}
	st, c, err := s.site(r)
	if err != nil {
		return err
	}
	var p *offered
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		p, err = loadOffer(ctx, tx, st, slug)
		return err
	})
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return httpx.WriteJSON(w, http.StatusOK, productLD(&c, p, s.now()))
}

// offered is a product as its JSON-LD needs it.
type offered struct {
	slug, name                   string
	description                  *string
	images                       []string
	currency                     string
	price                        *int64 // of the cheapest enabled variant; nil when there is none
	sku                          string
	inStock, preOrder, backorder bool
}

func loadOffer(ctx context.Context, tx *tenancy.Tx, st *Store, slug string) (*offered, error) {
	p := &offered{currency: st.Currency}
	var id string
	err := tx.QueryRow(ctx, `select id::text, slug, name, description from product where store_id = $1 and slug = $2 and status = 'active' and deleted_at is null limit 1`, st.ID, slug).
		Scan(&id, &p.slug, &p.name, &p.description)
	if tenancy.NoRows(err) {
		return nil, errProduct
	}
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select pv.sku, pv.price, pv.sale_price, pv.is_pre_order, pv.pre_order_price, pv.fulfillment_type::text,
		coalesce(stk.on_hand, 0), coalesce(stk.incoming, 0), coalesce(stk.allocated, 0)
		from product_variant pv left join stock stk on stk.variant_id = pv.id
		where pv.product_id = $1 and pv.enabled = true and pv.deleted_at is null order by pv.sku, pv.id`, id) // of equal prices, the first SKU
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rule := money.VariantPriceRuleFromConfig(st.Config)
	shipsNow := false
	for rows.Next() {
		var sku, fulfillment string
		var v money.VariantPrices
		var q stock.Quantities
		if err := rows.Scan(&sku, &v.Price, &v.SalePrice, &v.IsPreOrder, &v.PreOrderPrice, &fulfillment, &q.OnHand, &q.Incoming, &q.Allocated); err != nil {
			return nil, err
		}
		unlimited := fulfillment != "physical" || v.IsPreOrder
		p.inStock = p.inStock || unlimited || q.Sellable() > 0
		shipsNow = shipsNow || unlimited || q.Sellable() > 0 && q.ShipsNow() > 0
		p.preOrder = p.preOrder || v.IsPreOrder
		if unit := money.SelectUnitPrice(v, rule); p.price == nil || unit < *p.price {
			p.price, p.sku = &unit, sku
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	p.backorder = p.inStock && !shipsNow
	if rows, err = tx.Query(ctx, `select asset.path from product_asset join asset on asset.id = product_asset.asset_id
		where product_asset.product_id = $1 order by product_asset.position, product_asset.asset_id`, id); err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, err
		}
		p.images = append(p.images, path)
	}
	return p, rows.Err()
}

// CacheVersion is GET /v1/shop/cache-version: the time of the latest catalogue, content or stock write, so that a storefront
// can ask whether anything changed. It is a query, not a counter, and is never cached itself.
func (s *Service) CacheVersion(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	var latest time.Time
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, `select greatest(
			coalesce((select max(updated_at) from product where store_id = $1), 'epoch'::timestamptz),
			coalesce((select max(updated_at) from product_variant where store_id = $1), 'epoch'::timestamptz),
			coalesce((select max(updated_at) from collection where store_id = $1), 'epoch'::timestamptz),
			coalesce((select max(updated_at) from blog_post where store_id = $1), 'epoch'::timestamptz),
			coalesce((select max(updated_at) from stock where store_id = $1), 'epoch'::timestamptz),
			coalesce((select greatest(created_at, updated_at) from store where id = $1), 'epoch'::timestamptz))`, st.ID).Scan(&latest)
	})
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return httpx.WriteJSON(w, http.StatusOK, struct {
		Version string `json:"version"`
	}{strconv.FormatInt(latest.UnixMilli(), 36)})
}
