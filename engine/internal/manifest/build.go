// Package manifest publishes a store's catalogue as static files: one complete, store-marked generation at a time, in the
// two formats storefronts read. It holds availability, never a quantity, and is rebuilt right after every stock change:
// there is no interval, debounce or stock cache. A shopper's live stock is still read from the API.
package manifest

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"time"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/content"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type link struct {
	URL string `json:"url"`
}

type preview struct {
	Preview *string `json:"preview"`
}

type span struct {
	Min int64 `json:"min"`
	Max int64 `json:"max"`
}

type rating struct {
	Average float64 `json:"average"`
	Count   int64   `json:"count"`
}

type option struct {
	Group         string `json:"group"`
	GroupID       string `json:"groupId"`
	GroupPosition int64  `json:"groupPosition"`
	Code          string `json:"code"`
	Name          string `json:"name"`
	Position      int64  `json:"position"`
}

// entryV1, detailV1 and variantV1 are the original format: an id is a slug or a SKU, and money is a bare amount.
type entryV1 struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	Slug              string    `json:"slug"`
	FeaturedImage     *link     `json:"featuredImage"`
	PriceRange        span      `json:"priceRange"`
	InStock           bool      `json:"inStock"`
	Tags              []*string `json:"tags"`
	HasMultiplePrices bool      `json:"hasMultiplePrices"`
	SalePrice         *int64    `json:"salePrice"`
	PreOrderPrice     *int64    `json:"preOrderPrice"`
	ShipDate          *string   `json:"shipDate"`
	ShipDateLabel     *string   `json:"shipDateLabel"`
	IsPreOrder        bool      `json:"isPreOrder"`
	Rating            *rating   `json:"rating,omitempty"`
}

type detailV1 struct {
	LastUpdated       string      `json:"lastUpdated"`
	ID                string      `json:"id"`
	ProductID         string      `json:"productId"`
	Name              string      `json:"name"`
	Slug              string      `json:"slug"`
	Description       *string     `json:"description"`
	FeaturedImage     *link       `json:"featuredImage"`
	Assets            []preview   `json:"assets"`
	PriceRange        span        `json:"priceRange"`
	Tags              []*string   `json:"tags"`
	HasMultiplePrices bool        `json:"hasMultiplePrices"`
	InStock           bool        `json:"inStock"`
	HasVariantAssets  bool        `json:"hasVariantAssets"`
	Rating            *rating     `json:"rating,omitempty"`
	Variants          []variantV1 `json:"variants"`
}

type variantV1 struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	SKU            string    `json:"sku"`
	Price          int64     `json:"price"`
	Options        []option  `json:"options"`
	Assets         []preview `json:"assets"`
	SalePrice      *int64    `json:"salePrice"`
	PreOrderPrice  *int64    `json:"preOrderPrice"`
	ShipDate       *string   `json:"shipDate"`
	ShipDateLabel  *string   `json:"shipDateLabel"`
	BackorderLabel *string   `json:"backorderLabel"`
	IsPreOrder     bool      `json:"isPreOrder"`
}

// The second format has real ids and amounts that say their currency and whether tax is included.
type amount struct {
	Amount       int64  `json:"amount"`
	Currency     string `json:"currency"`
	TaxInclusive bool   `json:"taxInclusive"`
}

type amounts struct {
	Min amount `json:"min"`
	Max amount `json:"max"`
}

type picture struct {
	URL      string  `json:"url"`
	Alt      *string `json:"alt"`
	Position int     `json:"position"`
}

type entryV2 struct {
	DisplayPriceRange *amounts  `json:"displayPriceRange,omitempty"`
	ID                string    `json:"id"`
	Slug              string    `json:"slug"`
	Name              string    `json:"name"`
	Tags              []*string `json:"tags"`
	PriceRange        amounts   `json:"priceRange"`
	HasMultiplePrices bool      `json:"hasMultiplePrices"`
	InStock           bool      `json:"inStock"`
	Images            []picture `json:"images"`
	HasSale           bool      `json:"hasSale"`
	HasPreOrder       bool      `json:"hasPreOrder"`
	Rating            *rating   `json:"rating,omitempty"`
}

type detailV2 struct {
	DisplayPriceRange *amounts     `json:"displayPriceRange,omitempty"`
	DisplayOnly       *[]variantV2 `json:"displayOnlyVariants,omitempty"` // disabled choices, shown crossed out; never for sale
	ID                string       `json:"id"`
	Slug              string       `json:"slug"`
	Name              string       `json:"name"`
	Tags              []*string    `json:"tags"`
	PriceRange        amounts      `json:"priceRange"`
	HasMultiplePrices bool         `json:"hasMultiplePrices"`
	InStock           bool         `json:"inStock"`
	Images            []picture    `json:"images"`
	HasSale           bool         `json:"hasSale"`
	HasPreOrder       bool         `json:"hasPreOrder"`
	LastUpdated       string       `json:"lastUpdated"`
	Description       *string      `json:"description"`
	Variants          []variantV2  `json:"variants"`
	Rating            *rating      `json:"rating,omitempty"`
}

type variantV2 struct {
	ID             string    `json:"id"`
	SKU            string    `json:"sku"`
	Name           string    `json:"name"`
	Price          amount    `json:"price"`
	CompareAtPrice *amount   `json:"compareAtPrice"` // the base price, only when something lower is charged
	SalePrice      *amount   `json:"salePrice"`
	PreOrderPrice  *amount   `json:"preOrderPrice"`
	IsPreOrder     bool      `json:"isPreOrder"`
	ShipDate       *string   `json:"shipDate"`
	ShipDateLabel  *string   `json:"shipDateLabel"`
	BackorderLabel *string   `json:"backorderLabel"`
	Options        []option  `json:"options"`
	Images         []picture `json:"images"`
}

// listed is one product of a manifest: what its order and reuse depend on, and its JSON.
type listed struct {
	id, slug, name string
	json           json.RawMessage
}

type detail struct {
	slug string
	json []byte
}

// built holds both formats of the same products, read in one transaction.
type built struct {
	v1, v2             []listed
	details1, details2 []detail
}

type dbVariant struct {
	id, sku, name                  string
	prices                         money.VariantPrices
	shipDate, shipLabel, backorder *string
	enabled                        bool
	fulfillment                    string
	unit                           int64 // what the store charges for it now
}

func (v *dbVariant) available(sellable map[string]int64) bool {
	return v.fulfillment != "physical" || v.prices.IsPreOrder || sellable[v.id] > 0 // no stock row reads as zero
}

type dbProduct struct {
	id, slug, name     string
	description, image *string
	tags               []*string
}

var absoluteAsset = regexp.MustCompile(`^(https?://|/)`)

// assetURL is nil for no asset; an empty path is none.
func assetURL(path *string) *string {
	if path == nil || *path == "" {
		return nil
	}
	if absoluteAsset.MatchString(*path) {
		return path
	}
	u := "/assets/" + *path
	return &u
}

func each[T any](ctx context.Context, tx *tenancy.Tx, sql string, args []any, scan func(row interface{ Scan(...any) error }) (T, error)) ([]T, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

type keyed[T any] struct {
	key   string
	value T
}

func byKey[T any](rows []keyed[T]) map[string][]T {
	out := map[string][]T{}
	for _, r := range rows {
		out[r.key] = append(out[r.key], r.value)
	}
	return out
}

func assetsOf(ctx context.Context, tx *tenancy.Tx, sql string, ids []string) (map[string][]*string, error) {
	rows, err := each(ctx, tx, sql, []any{tx.StoreID(), ids}, func(r interface{ Scan(...any) error }) (k keyed[*string], err error) {
		var path string
		err = r.Scan(&k.key, &path)
		k.value = assetURL(&path)
		return k, err
	})
	return byKey(rows), err
}

// build reads the active products, or only those in productIDs when it is not nil, and shapes both formats.
func build(ctx context.Context, tx *tenancy.Tx, st *stores.Store, now string, productIDs []string) (*built, error) {
	b := &built{}
	products, err := each(ctx, tx, `select p.id::text, p.slug, p.name, p.description, p.tags, a.path from product p left join asset a on a.id = p.featured_asset_id and a.store_id = $1
		where p.store_id = $1 and p.status = 'active' and p.deleted_at is null and ($2::text[] is null or p.id = any($2::text[]::uuid[])) order by p.name`, []any{st.ID, productIDs},
		func(r interface{ Scan(...any) error }) (p dbProduct, err error) {
			err = r.Scan(&p.id, &p.slug, &p.name, &p.description, &p.tags, &p.image)
			if p.tags == nil {
				p.tags = []*string{}
			}
			return p, err
		})
	if err != nil || len(products) == 0 {
		return b, err
	}
	ids := make([]string, len(products))
	for i := range products {
		ids[i] = products[i].id
	}
	ratings, err := catalog.Ratings(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	rule := money.VariantPriceRuleFromConfig(st.Config)
	showDisabled := jsval.Get(jsval.Parse(st.Config), "catalog", "showDisabledVariants") == true
	rows, err := each(ctx, tx, `select product_id::text, id::text, sku, name, price, sale_price, is_pre_order, pre_order_price, ship_date, metafields::text, backorder_label, enabled, fulfillment_type::text
		from product_variant where product_id = any($1::text[]::uuid[]) and deleted_at is null and (enabled or $2) order by sku`, []any{ids, showDisabled},
		func(r interface{ Scan(...any) error }) (k keyed[*dbVariant], err error) {
			v := &dbVariant{}
			var ship *time.Time
			var metafields, label *string
			err = r.Scan(&k.key, &v.id, &v.sku, &v.name, &v.prices.Price, &v.prices.SalePrice, &v.prices.IsPreOrder, &v.prices.PreOrderPrice, &ship, &metafields, &label, &v.enabled, &v.fulfillment)
			v.shipDate, v.shipLabel, v.backorder, v.unit = jsval.ISOOrNil(ship), shipLabel(metafields), catalog.BackorderLabel(label), money.SelectUnitPrice(v.prices, rule)
			k.value = v
			return k, err
		})
	if err != nil {
		return nil, err
	}
	variants := byKey(rows)
	variantIDs := make([]string, len(rows))
	for i, r := range rows {
		variantIDs[i] = r.value.id
	}
	sellable := map[string]int64{}
	if _, err = each(ctx, tx, "select variant_id::text, on_hand, incoming, allocated from stock where store_id = $1 and variant_id = any($2::text[]::uuid[])", []any{st.ID, variantIDs},
		func(r interface{ Scan(...any) error }) (_ struct{}, err error) {
			var id string
			var q stock.Quantities
			err = r.Scan(&id, &q.OnHand, &q.Incoming, &q.Allocated)
			sellable[id] = q.SellableRaw()
			return struct{}{}, err
		}); err != nil {
		return nil, err
	}
	optionRows, err := each(ctx, tx, `select vo.variant_id::text, g.name, g.id::text, g.position, o.id::text, o.value, o.position from variant_option vo
		join product_option o on o.id = vo.option_id join product_option_group g on g.id = o.group_id
		where vo.store_id = $1 and vo.variant_id = any($2::text[]::uuid[]) order by g.position, g.id, o.position, o.id`, []any{st.ID, variantIDs}, // the merchant's order
		func(r interface{ Scan(...any) error }) (k keyed[option], err error) {
			o := &k.value
			err = r.Scan(&k.key, &o.Group, &o.GroupID, &o.GroupPosition, &o.Code, &o.Name, &o.Position)
			return k, err
		})
	if err != nil {
		return nil, err
	}
	options := byKey(optionRows)
	gallery, err := assetsOf(ctx, tx, `select pa.product_id::text, a.path from product_asset pa join asset a on a.id = pa.asset_id
		where pa.store_id = $1 and pa.product_id = any($2::text[]::uuid[]) order by pa.position`, ids)
	if err != nil {
		return nil, err
	}
	own, err := assetsOf(ctx, tx, `select va.variant_id::text, a.path from variant_asset va join asset a on a.id = va.asset_id
		where va.store_id = $1 and va.variant_id = any($2::text[]::uuid[]) order by va.position, va.asset_id`, variantIDs)
	if err != nil {
		return nil, err
	}

	for i := range products {
		p := &products[i]
		var score *rating
		if r, ok := ratings[p.id]; ok {
			score = &rating{r.Average, r.Count}
		}
		s := shaper{st: st, now: now, options: options, own: own}
		e1, d1, e2, d2 := s.product(p, variants[p.id], sellable, gallery[p.id], score, showDisabled)
		for _, x := range []struct {
			into *[]listed
			v    any
		}{{&b.v1, e1}, {&b.v2, e2}} {
			raw, err := jsonx.Marshal(x.v)
			if err != nil {
				return nil, err
			}
			*x.into = append(*x.into, listed{p.id, p.slug, p.name, raw})
		}
		for _, x := range []struct {
			into *[]detail
			v    any
		}{{&b.details1, d1}, {&b.details2, d2}} {
			raw, err := jsonx.Marshal(x.v)
			if err != nil {
				return nil, err
			}
			*x.into = append(*x.into, detail{p.slug, raw})
		}
	}
	return b, nil
}

// shipLabel is the display copy of a pre-order date. Only text counts.
func shipLabel(metafields *string) *string {
	if metafields == nil {
		return nil
	}
	if s, _ := jsval.Text(jsval.Get(jsval.Parse(json.RawMessage(*metafields)), "shipDateLabel")); s != "" {
		return &s
	}
	return nil
}

type shaper struct {
	st      *stores.Store
	now     string
	options map[string][]option
	own     map[string][]*string
}

func (s *shaper) money(cents int64) amount { return amount{cents, s.st.Currency, s.st.TaxInclusive} }

func (s *shaper) moneyOrNil(cents *int64) *amount {
	if cents == nil {
		return nil
	}
	a := s.money(*cents)
	return &a
}

func (s *shaper) optionsOf(v *dbVariant) []option {
	if o := s.options[v.id]; o != nil {
		return o
	}
	return []option{}
}

func previews(urls []*string) []preview {
	out := make([]preview, len(urls))
	for i, u := range urls {
		out[i].Preview = u
	}
	return out
}

func pictures(urls []*string) []picture {
	out := []picture{}
	for i, u := range urls {
		if u != nil {
			out = append(out, picture{URL: *u, Position: i})
		}
	}
	return out
}

func rangeOf(variants []*dbVariant) (r span) {
	for i, v := range variants {
		if i == 0 {
			r = span{v.unit, v.unit}
		}
		r = span{min(r.Min, v.unit), max(r.Max, v.unit)}
	}
	return r
}

func (s *shaper) variant(v *dbVariant) variantV2 {
	out := variantV2{ID: v.id, SKU: v.sku, Name: v.name, Price: s.money(v.unit), SalePrice: s.moneyOrNil(v.prices.SalePrice), PreOrderPrice: s.moneyOrNil(v.prices.PreOrderPrice),
		IsPreOrder: v.prices.IsPreOrder, ShipDate: v.shipDate, ShipDateLabel: v.shipLabel, BackorderLabel: v.backorder, Options: s.optionsOf(v), Images: pictures(s.own[v.id])}
	if v.unit < v.prices.Price {
		out.CompareAtPrice = s.moneyOrNil(&v.prices.Price)
	}
	return out
}

func (s *shaper) product(p *dbProduct, all []*dbVariant, sellable map[string]int64, gallery []*string, score *rating, showDisabled bool) (*entryV1, *detailV1, *entryV2, *detailV2) {
	var sold, hidden []*dbVariant
	for _, v := range all {
		if v.enabled {
			sold = append(sold, v)
		} else {
			hidden = append(hidden, v)
		}
	}
	prices := rangeOf(sold)
	inStock := slices.ContainsFunc(sold, func(v *dbVariant) bool { return v.available(sellable) })
	var featured *link
	cover := []picture{}
	if u := assetURL(p.image); u != nil {
		featured, cover = &link{*u}, []picture{{URL: *u}}
	}
	e1 := &entryV1{ID: p.slug, Name: p.name, Slug: p.slug, FeaturedImage: featured, PriceRange: prices, InStock: inStock, Tags: p.tags, HasMultiplePrices: prices.Min != prices.Max, Rating: score}
	if len(sold) > 0 {
		first := slices.MinFunc(sold, func(a, b *dbVariant) int { return cmp.Compare(a.unit, b.unit) }) // of equal prices, the first SKU
		e1.SalePrice, e1.PreOrderPrice, e1.ShipDate, e1.ShipDateLabel, e1.IsPreOrder = first.prices.SalePrice, first.prices.PreOrderPrice, first.shipDate, first.shipLabel, first.prices.IsPreOrder
	}
	d1 := &detailV1{LastUpdated: s.now, ID: p.slug, ProductID: p.id, Name: p.name, Slug: p.slug, Description: p.description, FeaturedImage: featured, Assets: previews(gallery), PriceRange: prices,
		Tags: p.tags, HasMultiplePrices: e1.HasMultiplePrices, InStock: inStock, Rating: score, Variants: []variantV1{}}
	e2 := &entryV2{ID: p.id, Slug: p.slug, Name: p.name, Tags: p.tags, PriceRange: amounts{s.money(prices.Min), s.money(prices.Max)}, HasMultiplePrices: e1.HasMultiplePrices, InStock: inStock, Images: cover, Rating: score}
	variants := []variantV2{}
	for _, v := range sold {
		d1.HasVariantAssets = d1.HasVariantAssets || len(s.own[v.id]) > 0
		d1.Variants = append(d1.Variants, variantV1{ID: v.sku, Name: v.name, SKU: v.sku, Price: v.unit, Options: s.optionsOf(v), Assets: previews(s.own[v.id]), SalePrice: v.prices.SalePrice,
			PreOrderPrice: v.prices.PreOrderPrice, ShipDate: v.shipDate, ShipDateLabel: v.shipLabel, BackorderLabel: v.backorder, IsPreOrder: v.prices.IsPreOrder})
		e2.HasSale = e2.HasSale || v.prices.SalePrice != nil && *v.prices.SalePrice < v.prices.Price
		e2.HasPreOrder = e2.HasPreOrder || v.prices.IsPreOrder
		variants = append(variants, s.variant(v))
	}
	var displayOnly *[]variantV2
	if showDisabled {
		list := []variantV2{}
		for _, v := range hidden {
			list = append(list, s.variant(v))
		}
		displayOnly = &list
		if len(all) > 0 {
			shown := rangeOf(all)
			e2.DisplayPriceRange = &amounts{s.money(shown.Min), s.money(shown.Max)}
		}
	}
	d2 := &detailV2{DisplayPriceRange: e2.DisplayPriceRange, DisplayOnly: displayOnly, ID: p.id, Slug: p.slug, Name: p.name, Tags: p.tags, PriceRange: e2.PriceRange, HasMultiplePrices: e2.HasMultiplePrices,
		InStock: inStock, Images: pictures(gallery), HasSale: e2.HasSale, HasPreOrder: e2.HasPreOrder, LastUpdated: s.now, Description: p.description, Variants: variants, Rating: score}
	return e1, d1, e2, d2
}

// comparer returns String.prototype.localeCompare. A collator is not safe for concurrent use, hence one per call.
func comparer() func(a, b string) int {
	c := collate.New(language.Und)
	return c.CompareString
}

func sortByName(list []listed) {
	compare := comparer()
	slices.SortStableFunc(list, func(a, b listed) int { return compare(a.name, b.name) })
}

// merge joins two lists in name order; of equal names the unchanged product comes first.
func merge(unchanged, fresh []listed) []listed {
	sortByName(fresh)
	compare := comparer()
	out := make([]listed, 0, len(unchanged)+len(fresh))
	for len(unchanged) > 0 && len(fresh) > 0 {
		if compare(unchanged[0].name, fresh[0].name) <= 0 {
			out, unchanged = append(out, unchanged[0]), unchanged[1:]
		} else {
			out, fresh = append(out, fresh[0]), fresh[1:]
		}
	}
	return append(append(out, unchanged...), fresh...)
}

type envelope struct {
	LastUpdated string            `json:"lastUpdated"`
	TotalItems  int               `json:"totalItems"`
	DefaultSort string            `json:"defaultSort"`
	Products    []json.RawMessage `json:"products"`
}

func document(now string, products []listed) ([]byte, error) {
	list := make([]json.RawMessage, len(products))
	for i := range products {
		list[i] = products[i].json
	}
	return jsonx.Marshal(envelope{now, len(list), "name", list})
}

// Purger removes storefront pages from the edge cache.
type Purger interface {
	// AfterPublish purges and waits for the outcome, retries included. A nil scope is the whole host. ok is false when the
	// purge failed; having nothing to purge against is not a failure.
	AfterPublish(ctx context.Context, storeSlug string, scope *PurgeScope) (ok bool)
	// Detached queues a purge durably and returns at once.
	Detached(storeSlug string, scope *PurgeScope)
}

// PurgeScope names the pages a product change can appear on, besides the home, shop and sitemap pages every purge includes.
type PurgeScope struct{ ProductPaths, CollectionSlugs []string }

// PurgeError reports a generation that is live although the purge after it failed. The caller keeps its durable marker, so
// that the drain publishes and purges again.
type PurgeError struct {
	Generation string
	Products   int
}

func (*PurgeError) Error() string { return "Catalog published but edge purge failed" }

// Publisher builds and publishes generations. It keeps no state.
type Publisher struct {
	DB     *tenancy.DB
	Stores interface {
		BySlug(ctx context.Context, slug string) (*stores.Store, error)
	}
	Purge Purger // nil never purges
	Now   func() time.Time
}

// Request names what to publish. VariantIDs and ProductIDs limit the database work to their products; the generation is
// complete either way. Neither means everything.
type Request struct {
	Dir, StoreSlug         string
	VariantIDs, ProductIDs []string
	NoPurge                bool // a stock change: cached pages hold no stock
}

type Published struct {
	Generation string
	Products   int
}

// affected resolves the request to products of this store, whatever their state: one that was just archived has to leave the
// manifest. A foreign id resolves to nothing.
func affected(ctx context.Context, tx *tenancy.Tx, r *Request) (ids, slugs, collections []string, err error) {
	rows, err := each(ctx, tx, `select id::text, slug from product where store_id = $1 and (id = any($2::text[]::uuid[])
		or id in (select product_id from product_variant where store_id = $1 and id = any($3::text[]::uuid[])))`, []any{tx.StoreID(), nonNil(r.ProductIDs), nonNil(r.VariantIDs)},
		func(r interface{ Scan(...any) error }) (k keyed[string], err error) {
			return k, r.Scan(&k.key, &k.value)
		})
	if err != nil || len(rows) == 0 {
		return nil, nil, nil, err
	}
	for _, r := range rows {
		ids, slugs = append(ids, r.key), append(slugs, r.value)
	}
	collections, err = catalog.SlugsForProducts(ctx, tx, ids)
	return ids, slugs, collections, err
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// Publish writes one new complete generation and makes it current. Call it while holding the store's publisher lease.
func (p *Publisher) Publish(ctx context.Context, r Request) (Published, error) {
	now := jsval.ISO(p.Now())
	st, err := p.Stores.BySlug(ctx, r.StoreSlug)
	if err != nil {
		return Published{}, err
	}
	scoped := len(r.VariantIDs)+len(r.ProductIDs) > 0
	var known *PurgeScope // the pages of the products that asked for this
	var out Published
	done := false
	if scoped {
		if current := readReusable(r.Dir, r.StoreSlug); current != nil {
			g, scope, err := p.scoped(ctx, st, &r, current, now)
			if err != nil {
				return Published{}, err
			}
			if g != nil {
				out, err = publish(r.Dir, r.StoreSlug, g, p.Now)
				if done = err == nil; done {
					known = scope
				} else if !errors.Is(err, errReuse) {
					return Published{}, err
				}
			}
		}
	}
	if !done { // nothing to build on, or it changed under us: start over from the database, once
		g := &generation{}
		if err := p.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
			b, err := build(ctx, tx, st, now, nil)
			if err != nil {
				return err
			}
			sortByName(b.v1)
			sortByName(b.v2)
			return g.fill(now, b.v1, b.v2, b)
		}); err != nil {
			return Published{}, err
		}
		if out, err = publish(r.Dir, r.StoreSlug, g, p.Now); err != nil {
			return Published{}, err
		}
	}
	if r.NoPurge || p.Purge == nil {
		return out, nil
	}
	if !done && scoped {
		// The whole host is purged below, but that takes far longer to reach the edge than a list of pages.
		if err := p.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
			_, slugs, collections, err := affected(ctx, tx, &r)
			if len(slugs) > 0 {
				p.Purge.AfterPublish(ctx, r.StoreSlug, scopeFor(st, slugs, collections))
			}
			return err
		}); err != nil {
			return Published{}, err
		}
	}
	if !p.Purge.AfterPublish(ctx, r.StoreSlug, known) {
		return out, &PurgeError{out.Generation, out.Products}
	}
	return out, nil
}

func scopeFor(st *stores.Store, slugs, collections []string) *PurgeScope {
	seo := content.SEOFor(st)
	s := &PurgeScope{CollectionSlugs: collections}
	for _, slug := range slugs {
		s.ProductPaths = append(s.ProductPaths, seo.ProductPath(slug))
	}
	return s
}

// scoped builds a generation that takes every other product from current. It returns nil when the ids name nothing here.
func (p *Publisher) scoped(ctx context.Context, st *stores.Store, r *Request, current *reusable, now string) (*generation, *PurgeScope, error) {
	var g *generation
	var scope *PurgeScope
	err := p.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		ids, slugs, collections, err := affected(ctx, tx, r)
		if err != nil || len(ids) == 0 {
			return err
		}
		fresh, err := build(ctx, tx, st, now, ids)
		if err != nil {
			return err
		}
		for _, e := range current.v2 { // the slug a renamed product had
			if slices.Contains(ids, e.id) && !slices.Contains(slugs, e.slug) {
				slugs = append(slugs, e.slug)
			}
		}
		stale := func(e listed) bool { return slices.Contains(slugs, e.slug) }
		kept1, kept2 := slices.DeleteFunc(slices.Clone(current.v1), stale), slices.DeleteFunc(slices.Clone(current.v2), stale)
		g = &generation{from: current}
		for _, e := range kept1 {
			g.reuse = append(g.reuse, e.slug)
		}
		scope = scopeFor(st, slugs, collections)
		return g.fill(now, merge(kept1, fresh.v1), merge(kept2, fresh.v2), fresh)
	})
	return g, scope, err
}
