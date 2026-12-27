// Package catalog serves the shopper-facing product reads: list, detail, stock, reviews, search, collections, currencies and
// the merchant feeds. Stock is read from its table in the request that shows it and is kept nowhere: the package has no
// stock cache, TTL or debounce, and a variant without a stock row is not available.
package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type Store = stores.Store

// Deps is everything the catalog reads need. All fields are required.
type Deps struct {
	DB       *tenancy.DB
	StoreFor func(*http.Request) (*Store, error)
	Limiter  *ratelimit.Limiter
	ClientIP func(*http.Request) string
	// StorefrontURL is the deployment's STOREFRONT_URL, used in feeds by a store that has no storefrontUrl of its own.
	StorefrontURL string
}

// Service answers the routes. Its only state is the set of feeds being built.
type Service struct {
	Deps
	feeds feedGate
}

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.StoreFor == nil || d.Limiter == nil || d.ClientIP == nil || d.StorefrontURL == "" {
		return nil, errors.New("catalog: a dependency is missing")
	}
	return &Service{Deps: d, feeds: feedGate{building: map[string]bool{}}}, nil
}

// Handlers of this package return an error for httpx.Fail to map. Path parameters are "slug" and, for feeds, "channel".

var (
	errProduct       = httpx.NewError(http.StatusNotFound, "PRODUCT_NOT_FOUND", "not found")
	errReviewProduct = httpx.NewError(http.StatusNotFound, "PRODUCT_NOT_FOUND", "product not found")
	errCollection    = httpx.NewError(http.StatusNotFound, "COLLECTION_NOT_FOUND", "collection not found")
)

// The price a listing shows follows the rule checkout charges by. $1 is the store's rule in every statement using these.
const (
	effectivePrice = `case when $1::text = 'preorder' and pv.is_pre_order then
		case when pv.pre_order_price > 0 then pv.pre_order_price else pv.price end
		when pv.sale_price > 0 then pv.sale_price else pv.price end`

	minimumPrice = `(select min(` + effectivePrice + `) from product_variant pv where pv.product_id = product.id
		and pv.deleted_at is null and pv.enabled = true)`

	// The label is display copy: only a JSON string counts, and an empty one is none.
	shipLabel = `case when jsonb_typeof(pv.metafields->'shipDateLabel') = 'string' then nullif(pv.metafields->>'shipDateLabel', '') else null end`

	// The variant that supplies the minimum price, not just any variant.
	listingVariant = `(select jsonb_build_object('sku', pv.sku, 'price', pv.price, 'salePrice', pv.sale_price,
		'preOrderPrice', pv.pre_order_price, 'isPreOrder', pv.is_pre_order, 'shipDate', pv.ship_date, 'shipDateLabel', ` + shipLabel + `)
		from product_variant pv where pv.product_id = product.id and pv.deleted_at is null and pv.enabled = true
		order by ` + effectivePrice + `, pv.sku limit 1)::text`

	// A missing stock row makes the comparison null, so the variant does not count.
	sellableVariant = `from product_variant pv left join stock stk on stk.variant_id = pv.id
		where pv.product_id = product.id and pv.deleted_at is null and pv.enabled = true
		and (pv.fulfillment_type <> 'physical' or pv.is_pre_order or (stk.on_hand + stk.incoming - stk.allocated) > 0)`

	inStock = `exists (select 1 ` + sellableVariant + `)` // for a WHERE clause

	// For a select list. There PostgreSQL may plan an exists as a hash of every variant and stock row in the store; a
	// scalar subquery runs once for each row returned.
	inStockColumn = `coalesce((select true ` + sellableVariant + ` limit 1), false)`

	active       = `product.status = 'active' and product.deleted_at is null`
	inCollection = `exists (select 1 from collection_product cp join collection c2 on c2.id = cp.collection_id
		where cp.product_id = product.id and c2.slug = $2 and c2.published = true)`
)

type listItem struct {
	Slug           string          `json:"slug"`
	Name           string          `json:"name"`
	Status         string          `json:"status"`
	InStock        bool            `json:"inStock"`
	Tags           []*string       `json:"tags"`
	MinPrice       *int64          `json:"minPrice"`
	PricingVariant json.RawMessage `json:"pricingVariant"`
	Image          *string         `json:"image"`
}

type listing struct {
	Items []listItem `json:"items"`
	Total int64      `json:"total"`
}

// list runs one page of a product listing. where holds the conditions over product; args start at $2.
func (s *Service) list(ctx context.Context, st *Store, where string, limit, offset int64, args ...any) (listing, error) {
	out := listing{Items: []listItem{}}
	all := append([]any{string(money.VariantPriceRuleFromConfig(st.Config))}, args...)
	err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		n := len(all)
		// The page is chosen first: the stock and price of a product that is only skipped over are not worked out.
		rows, err := tx.Query(ctx, `select product.slug, product.name, product.status::text, `+inStockColumn+`, product.tags, `+minimumPrice+`, `+listingVariant+`, asset.path
			from (select * from product where `+where+` order by product.name, product.id limit $`+jsval.Number(float64(n+1))+` offset $`+jsval.Number(float64(n+2))+`) product
			left join asset on asset.id = product.featured_asset_id order by product.name, product.id`, append(all, limit, offset)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var i listItem
			var variant *string
			if err := rows.Scan(&i.Slug, &i.Name, &i.Status, &i.InStock, &i.Tags, &i.MinPrice, &variant, &i.Image); err != nil {
				return err
			}
			i.PricingVariant = rawOrNull(variant)
			out.Items = append(out.Items, i)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		// $1 is not used by the count; naming it keeps the parameter numbers of the shared conditions.
		return tx.QueryRow(ctx, `select count(*) from product where $1::text is not null and `+where, all...).Scan(&out.Total)
	})
	return out, err
}

func rawOrNull(s *string) json.RawMessage {
	if s == nil {
		return json.RawMessage("null")
	}
	return json.RawMessage(*s)
}

// Products is GET /v1/shop/catalog/products.
func (s *Service) Products(w http.ResponseWriter, r *http.Request) error {
	q, c := shopreq.ReadQuery(r), &shopreq.Checker{}
	limit := c.IntegerOr(q, "limit", 24, 1, 100)
	offset := c.IntegerOr(q, "offset", 0, 0, 10000)
	collection := c.OptionalText(q, "collectionSlug", shopreq.NoLimit, 200)
	if err := c.Err(); err != nil {
		return shopreq.Answer(w, err)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	where, args := active, []any(nil)
	if collection != nil && *collection != "" {
		where, args = active+" and "+inCollection, []any{*collection}
	}
	out, err := s.list(r.Context(), st, where, limit, offset, args...)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

const searchesPerMinute = 60

// Search is GET /v1/shop/catalog/search: name, description or variant name contains the term. % and _ in the term are
// wildcards, as in the source.
func (s *Service) Search(w http.ResponseWriter, r *http.Request) error {
	q, c := shopreq.ReadQuery(r), &shopreq.Checker{}
	term := c.Text(q, "term", 2, 120, nil) // one letter would scan the whole catalogue
	collection := c.OptionalText(q, "collectionSlug", shopreq.NoLimit, 200)
	take := c.IntegerOr(q, "take", 24, 1, 100)
	skip := c.IntegerOr(q, "skip", 0, 0, 10000)
	onlyInStock := c.Choice(q, "inStock", "true", "false") == "true"
	if err := c.Err(); err != nil {
		return shopreq.Answer(w, err)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	retry, err := s.consume(r, st, "shop-catalog-search", searchesPerMinute)
	if err != nil {
		return err
	}
	if retry > 0 {
		e := httpx.NewError(http.StatusTooManyRequests, "RATE_LIMITED", "too many searches — try again in "+jsval.Number(float64(retry))+"s")
		e.RetryAfter = time.Duration(retry) * time.Second
		return e
	}
	slug := ""
	if collection != nil {
		slug = *collection
	}
	where := active + ` and $2::text is not null and (product.name ilike $3 or product.description ilike $3 or exists (select 1 from product_variant pv
		where pv.product_id = product.id and pv.enabled and pv.deleted_at is null and pv.name ilike $3))`
	if slug != "" {
		where += " and " + inCollection
	}
	if onlyInStock {
		where += " and " + inStock
	}
	out, err := s.list(r.Context(), st, where, take, skip, slug, "%"+term+"%")
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) consume(r *http.Request, st *Store, bucket string, limit int) (int, error) {
	key, err := json.Marshal([]string{st.ID, ratelimit.IPKey(s.ClientIP(r))})
	if err != nil {
		return 0, err
	}
	return s.Limiter.Backend().Consume(r.Context(), bucket, string(key), time.Minute, limit)
}

type group struct {
	ID       string `json:"id"`
	Code     string `json:"code"`
	Name     string `json:"name"`
	Position int64  `json:"position"`
}

type option struct {
	ID       string `json:"id"`
	Code     string `json:"code"`
	Name     string `json:"name"`
	Position int64  `json:"position"`
	Group    group  `json:"group"`
}

type preview struct {
	Preview string `json:"preview"`
}

type variant struct {
	ID                string    `json:"id"`
	SKU               string    `json:"sku"`
	Name              string    `json:"name"`
	Price             int64     `json:"price"`
	SalePrice         *int64    `json:"salePrice"`
	PreOrderPrice     *int64    `json:"preOrderPrice"`
	ShipDate          *string   `json:"shipDate"`
	ShipDateLabel     *string   `json:"shipDateLabel"`
	CompareAtPrice    *int64    `json:"compareAtPrice"`
	IsPreOrder        bool      `json:"isPreOrder"`
	Enabled           bool      `json:"enabled"`
	FulfillmentType   string    `json:"fulfillmentType"`
	AppKey            *string   `json:"appKey"`
	Options           []option  `json:"options"`
	Assets            []preview `json:"assets"`
	InStock           bool      `json:"inStock"`
	AvailableQuantity *int64    `json:"availableQuantity"`
	BackorderLabel    *string   `json:"backorderLabel"`
}

type detail struct {
	ProductID      string    `json:"productId"`
	Slug           string    `json:"slug"`
	Name           string    `json:"name"`
	Description    *string   `json:"description"`
	Tags           []*string `json:"tags"`
	Status         string    `json:"status"`
	SEOTitle       *string   `json:"seoTitle"`
	SEODescription *string   `json:"seoDescription"`
	Currency       string    `json:"currency"`
	Images         []string  `json:"images"`
	Variants       []variant `json:"variants"`
}

// availability is what a shopper may be told about one variant, from stock read in the same request.
type availability struct {
	inStock  bool
	quantity *int64 // nil: not limited by stock (a pre-order, or nothing physical)
	shipsNow *int64
	backlog  bool
}

func availabilityOf(fulfillment string, preOrder bool, q stock.Quantities) availability {
	if fulfillment != "physical" || preOrder {
		return availability{inStock: true}
	}
	sellable, now := q.Sellable(), q.ShipsNow()
	return availability{sellable > 0, &sellable, &now, q.Backorder()}
}

// BackorderLabel is the label to show, or nil when it is blank.
func BackorderLabel(label *string) *string {
	if label == nil {
		return nil
	}
	if s := stock.NormalizeBackorderLabel(*label); s != "" {
		return &s
	}
	return nil
}

const rateScale = 10000 // a rate is units of the other currency for one base unit, times this

func convert(cents, rate int64) int64 {
	return int64(jsnum.Round(float64(cents) * float64(rate) / rateScale))
}

// Product is GET /v1/shop/catalog/products/{slug}. A currency converts what is shown; orders still charge in the base one.
func (s *Service) Product(w http.ResponseWriter, r *http.Request) error {
	q, c := shopreq.ReadQuery(r), &shopreq.Checker{}
	currency := c.OptionalText(q, "currency", shopreq.NoLimit, shopreq.NoLimit)
	if err := c.Err(); err != nil {
		return shopreq.Answer(w, err)
	}
	slug := shopreq.Param(r, "slug")
	if slug == "" {
		return shopreq.NoRoute(w)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	shown := st.Currency
	if currency != nil {
		shown = *currency
	}
	d := &detail{Currency: jsval.Upper(shown)}
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		err := tx.QueryRow(ctx, `select id::text, slug, name, description, tags, status::text, seo_title, seo_description from product
			where product.slug = $1 and `+active+` limit 1`, slug).Scan(&d.ProductID, &d.Slug, &d.Name, &d.Description, &d.Tags, &d.Status, &d.SEOTitle, &d.SEODescription)
		if tenancy.NoRows(err) {
			return errProduct
		}
		if err != nil {
			return err
		}
		rate := int64(rateScale)
		if d.Currency != jsval.Upper(st.Currency) {
			if rate, err = rateFor(ctx, tx, d.Currency); err != nil {
				return err
			}
		}
		if d.Variants, err = variants(ctx, tx, d.ProductID, rate); err != nil {
			return err
		}
		d.Images, err = paths(ctx, tx, `select asset.path from product_asset join asset on asset.id = product_asset.asset_id
			where product_asset.product_id = $1 order by product_asset.position`, d.ProductID)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, d)
}

// rateFor is 1.0 for a currency the store does not offer: the price is then shown unconverted.
func rateFor(ctx context.Context, tx *tenancy.Tx, currency string) (int64, error) {
	rates, err := currencyRates(ctx, tx)
	if err != nil {
		return 0, err
	}
	for _, x := range rates {
		if jsval.Upper(x.Currency) == currency {
			return x.Rate, nil
		}
	}
	return rateScale, nil
}

func paths(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func variants(ctx context.Context, tx *tenancy.Tx, productID string, rate int64) ([]variant, error) {
	options := map[string][]option{}
	rows, err := tx.Query(ctx, `select product_variant.sku, o.id::text, o.value, o.position, g.id::text, g.name, g.position from variant_option
		join product_variant on product_variant.id = variant_option.variant_id
		join product_option o on o.id = variant_option.option_id
		join product_option_group g on g.id = o.group_id
		where product_variant.product_id = $1
		order by g.position, g.id, o.position, o.id`, productID) // the merchant's order, never the alphabet's
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var sku string
		var o option
		if err := rows.Scan(&sku, &o.ID, &o.Name, &o.Position, &o.Group.ID, &o.Group.Name, &o.Group.Position); err != nil {
			return nil, err
		}
		o.Code, o.Group.Code = o.ID, o.Group.ID
		options[sku] = append(options[sku], o)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	assets := map[string][]preview{}
	if rows, err = tx.Query(ctx, `select variant_asset.variant_id::text, asset.path from variant_asset
		join asset on asset.id = variant_asset.asset_id
		join product_variant on product_variant.id = variant_asset.variant_id
		where product_variant.product_id = $1 order by variant_asset.position`, productID); err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var p preview
		if err := rows.Scan(&id, &p.Preview); err != nil {
			return nil, err
		}
		assets[id] = append(assets[id], p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// The cheapest comes first, because a storefront without options preselects the first variant and the listing shows the
	// lowest price.
	if rows, err = tx.Query(ctx, `select pv.id::text, pv.sku, pv.name, pv.price, pv.sale_price, pv.pre_order_price, pv.ship_date, `+shipLabel+`, pv.compare_at_price,
		pv.is_pre_order, pv.enabled, pv.fulfillment_type::text, pv.app_key, coalesce(stk.on_hand, 0), coalesce(stk.incoming, 0), coalesce(stk.allocated, 0), pv.backorder_label
		from product_variant pv left join stock stk on stk.variant_id = pv.id
		where pv.product_id = $1 and pv.enabled = true and pv.deleted_at is null
		order by case when pv.sale_price is not null and pv.sale_price > 0 then pv.sale_price else pv.price end, pv.sku`, productID); err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []variant{}
	for rows.Next() {
		var v variant
		var ship *time.Time
		var label *string
		var q stock.Quantities
		if err := rows.Scan(&v.ID, &v.SKU, &v.Name, &v.Price, &v.SalePrice, &v.PreOrderPrice, &ship, &v.ShipDateLabel, &v.CompareAtPrice,
			&v.IsPreOrder, &v.Enabled, &v.FulfillmentType, &v.AppKey, &q.OnHand, &q.Incoming, &q.Allocated, &label); err != nil {
			return nil, err
		}
		v.Price, v.ShipDate, v.BackorderLabel = convert(v.Price, rate), jsval.ISOOrNil(ship), BackorderLabel(label)
		for _, p := range []*int64{v.SalePrice, v.PreOrderPrice, v.CompareAtPrice} {
			if p != nil {
				*p = convert(*p, rate)
			}
		}
		if v.Options = options[v.SKU]; v.Options == nil {
			v.Options = []option{}
		}
		if v.Assets = assets[v.ID]; v.Assets == nil {
			v.Assets = []preview{}
		}
		a := availabilityOf(v.FulfillmentType, v.IsPreOrder, q)
		v.InStock, v.AvailableQuantity = a.inStock, a.quantity
		out = append(out, v)
	}
	return out, rows.Err()
}

type variantStock struct {
	SKU               string  `json:"sku"`
	InStock           bool    `json:"inStock"`
	AvailableQuantity *int64  `json:"availableQuantity"`
	ShipsNowQuantity  *int64  `json:"shipsNowQuantity"`
	Backorder         bool    `json:"backorder"`
	BackorderLabel    *string `json:"backorderLabel"`
}

// Stock is GET /v1/shop/catalog/products/{slug}/stock.
func (s *Service) Stock(w http.ResponseWriter, r *http.Request) error {
	slug := shopreq.Param(r, "slug")
	if slug == "" {
		return shopreq.NoRoute(w)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	out := struct {
		Variants []variantStock `json:"variants"`
	}{[]variantStock{}}
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		id, err := productID(ctx, tx, slug)
		if err != nil {
			return err
		}
		if id == "" {
			return errProduct
		}
		rows, err := tx.Query(ctx, `select pv.sku, pv.is_pre_order, pv.fulfillment_type::text, coalesce(stk.on_hand, 0), coalesce(stk.incoming, 0), coalesce(stk.allocated, 0), pv.backorder_label
			from product_variant pv left join stock stk on stk.variant_id = pv.id
			where pv.product_id = $1 and pv.enabled = true and pv.deleted_at is null order by pv.sku, pv.id`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v variantStock
			var preOrder bool
			var fulfillment string
			var label *string
			var q stock.Quantities
			if err := rows.Scan(&v.SKU, &preOrder, &fulfillment, &q.OnHand, &q.Incoming, &q.Allocated, &label); err != nil {
				return err
			}
			a := availabilityOf(fulfillment, preOrder, q)
			v.InStock, v.AvailableQuantity, v.ShipsNowQuantity, v.Backorder, v.BackorderLabel = a.inStock, a.quantity, a.shipsNow, a.backlog, BackorderLabel(label)
			out.Variants = append(out.Variants, v)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

// productID returns the id of a product shoppers can see, or "".
func productID(ctx context.Context, tx *tenancy.Tx, slug string) (id string, err error) {
	err = tx.QueryRow(ctx, `select id::text from product where product.slug = $1 and `+active+` limit 1`, slug).Scan(&id)
	if tenancy.NoRows(err) {
		return "", nil
	}
	return id, err
}

type rate struct {
	Currency string `json:"currency"`
	Rate     int64  `json:"rate"`
}

// currencyRates lists the enabled rates.
func currencyRates(ctx context.Context, tx *tenancy.Tx) ([]rate, error) {
	rows, err := tx.Query(ctx, "select currency, rate, enabled from currency_rate order by currency")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []rate{}
	for rows.Next() {
		var x rate
		var enabled bool
		if err := rows.Scan(&x.Currency, &x.Rate, &enabled); err != nil {
			return nil, err
		}
		if enabled {
			out = append(out, x)
		}
	}
	return out, rows.Err()
}

// Currencies is GET /v1/shop/currencies.
func (s *Service) Currencies(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	out := struct {
		Base       string `json:"base"`
		Currencies []rate `json:"currencies"`
	}{Base: st.Currency}
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		out.Currencies, err = currencyRates(ctx, tx)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

func trimLower(s string) string { return jsnum.Lower(jsnum.Trim(s)) }

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
