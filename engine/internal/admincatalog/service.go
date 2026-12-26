// Package admincatalog is the admin side of the catalogue: products, variants, stock, options, collections, images, blog,
// SEO settings, reviews, the dashboard and reports.
//
// Whatever happens outside the database starts only after the change has committed: a rolled back change must not publish
// a stock level that never existed. Every absolute stock write locks its row first and compares it with what the editor saw.
//
// Lists end their order with a unique column, or a page could repeat or miss a row.
package admincatalog

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/bucket"
	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/content"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/manifest"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Publisher is told about committed changes. *manifest.Trigger implements it.
type Publisher interface {
	StockChanged(storeSlug string, variantIDs ...string)
	ContentChanged(storeSlug string, productIDs []string, pages *manifest.PurgeScope)
}

// Deps is everything the routes need. Warehouse may be nil: then the dashboard says no warehouse is connected.
type Deps struct {
	DB       *tenancy.DB
	Auth     *auth.Service
	Publish  Publisher
	Cache    *cache.Service
	Loyalty  *loyalty.Service
	Mail     effects.Config
	Images   ImageCodec
	AssetDir string // ASSET_DIR
	// Bucket opens the private bucket for the originals of a store, or returns nil without one. May be nil.
	Bucket   func(ctx context.Context, storeID string) (*bucket.Bucket, error)
	Limiter  *ratelimit.Limiter
	ClientIP func(*http.Request) string
	// StoreChanged drops the store from this process's cache. Other processes are told through the database.
	StoreChanged    func(slug string)
	CacheAdminToken secrets.Secret // CACHE_ADMIN_TOKEN; "" refuses every purge request
	IndexNow        func(*http.Request) (*http.Response, error)
	Warehouse       func(ctx context.Context, storeID, slug string) (*int64, error)
	Log             *slog.Logger
}

// Service answers the routes.
type Service struct {
	Deps
	now    func() time.Time
	upload chan struct{} // one image is decoded at a time; the others are refused, not queued
}

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Auth == nil || d.Publish == nil || d.Cache == nil || d.Loyalty == nil || d.Images == nil || d.AssetDir == "" || d.Limiter == nil ||
		d.ClientIP == nil || d.StoreChanged == nil || d.IndexNow == nil || d.Log == nil {
		return nil, errors.New("admincatalog: a dependency is missing")
	}
	return &Service{Deps: d, now: time.Now, upload: make(chan struct{}, 1)}, nil
}

// Handler answers one route or returns the error for the server to map.
type Handler = func(http.ResponseWriter, *http.Request) error

func (s *Service) nowMS() time.Time { return s.now().UTC().Truncate(time.Millisecond) }

func refuse(status int, message string) error { return httpx.NewError(status, "", message) }

func coded(status int, code, param, message string) error {
	return &httpx.Error{Status: status, Code: code, Param: param, Message: message}
}

// call is a request past its checks: the input is valid and the admin may do this in the store.
type call struct {
	*http.Request
	w           http.ResponseWriter
	actor       string
	st          *auth.StoreAccess
	id          string // {id} or {groupId}
	query, body *reqin.Object
}

type input struct {
	query, body reqin.Type
	id          reqin.Type // nil accepts any text: a malformed id names no row
	param       string     // the path parameter that becomes call.id; "" for none
	may         []func(*auth.StoreAccess) error
}

// writing is the input of a route that needs a role allowed to change things. param and body may be empty.
func writing(param string, body reqin.Type) input {
	return input{param: param, body: body, may: []func(*auth.StoreAccess) error{auth.RequireWrite}}
}

// route checks the input before the credentials, as the TypeScript engine does; clients see which error comes first.
func (s *Service) route(in input, handle func(c *call) error) Handler {
	if in.id == nil {
		in.id = reqin.String()
	}
	return func(w http.ResponseWriter, r *http.Request) error {
		c := &call{Request: r, w: w}
		var err error
		if in.query != nil {
			if c.query, err = reqin.Query(r, in.query); err != nil {
				return reqin.AdminError(err)
			}
		}
		if in.param != "" {
			if c.id, err = reqin.Param(r, in.param, in.id); err != nil {
				return reqin.AdminError(err)
			}
		}
		if in.body != nil {
			if c.body, err = reqin.Body(r, in.body); err != nil {
				return reqin.AdminError(err)
			}
		}
		admin, _, err := s.Auth.RequireAdmin(r)
		if err != nil {
			return err
		}
		c.actor = admin.Email
		if c.st, err = auth.RequireStore(admin, r); err != nil {
			return err
		}
		for _, may := range in.may {
			if err := may(c.st); err != nil {
				return err
			}
		}
		return handle(c)
	}
}

func (s *Service) tx(c *call, fn func(ctx context.Context, tx *tenancy.Tx) error) error {
	return s.DB.WithStore(c.Context(), c.st.StoreID, fn)
}

func (c *call) ok(v any) error { return httpx.WriteJSON(c.w, http.StatusOK, v) }

type obj = jsval.Fields

func kv(key string, value any) jsval.Field { return jsval.Field{Key: key, Value: value} }

var done = obj{kv("ok", true)}

// without copies the sent fields of o except names.
func without(o *reqin.Object, names ...string) obj {
	out := obj{}
	for _, k := range o.Keys() {
		if !slices.Contains(names, k) {
			out.Add(k, o.Value(k))
		}
	}
	return out
}

// audit writes one audit row. A nil data or an empty state stays NULL.
func (c *call) audit(ctx context.Context, tx *tenancy.Tx, entity, id, action string, data any, states ...string) error {
	var raw, from, to *string
	if data != nil {
		b, err := jsonx.Marshal(data)
		if err != nil {
			return err
		}
		text := string(b)
		raw = &text
	}
	if len(states) == 2 {
		from, to = &states[0], &states[1]
	}
	_, err := tx.Exec(ctx, `INSERT INTO audit_log (store_id, actor, entity, entity_id, action, from_state, to_state, data) VALUES ($1, $2, $3, $4, $5, $6, $7, $8::text::jsonb)`,
		tx.StoreID(), c.actor, entity, id, action, from, to, raw)
	return err
}

func (s *Service) contentChanged(p events.ProductChange) { Announce(s.Publish, p) }

// Announce publishes a product whose change has committed, with the pages that show it.
func Announce(to Publisher, p events.ProductChange) {
	seo := content.SEOFor(&stores.Store{Name: p.StoreName, Config: p.StoreConfig})
	to.ContentChanged(p.StoreSlug, []string{p.ProductID}, &manifest.PurgeScope{ProductPaths: []string{seo.ProductPath(p.Slug)}, CollectionSlugs: p.CollectionSlugs})
}

func (s *Service) productChanged(ctx context.Context, tx *tenancy.Tx, id string) error {
	if err := s.clearGalleries(ctx, tx, id); err != nil {
		return err
	}
	return events.ProductChanged(ctx, tx, id, s.contentChanged)
}

// clearGalleries clears the gallery pages that show a picture of the product, because they link to it (#584). An edit that takes a
// picture off the product calls it before as well as after.
func (s *Service) clearGalleries(ctx context.Context, tx *tenancy.Tx, product string) error {
	galleries, err := scan(ctx, tx, func(slug *string) []any { return []any{slug} }, `select distinct c.slug from collection_asset ca join collection c on c.id = ca.collection_id
		where ca.asset_id in (select asset_id from product_asset where product_id = $1 union select featured_asset_id from product where id = $1)`, product)
	if err != nil || len(galleries) == 0 {
		return err
	}
	var shop string
	if err := tx.QueryRow(ctx, "select slug from store where id = $1", tx.StoreID()).Scan(&shop); err != nil {
		return err
	}
	s.Cache.QueueGalleries(ctx, tx, shop, galleries...)
	return nil
}

// variantOffered is variantChanged for an edit that can put the product on sale or take it off; a change of stock cannot.
func (s *Service) variantOffered(ctx context.Context, tx *tenancy.Tx, id string) error {
	var product string
	if err := tx.QueryRow(ctx, "select product_id::text from product_variant where id = $1", id).Scan(&product); err != nil {
		return err
	}
	return s.productChanged(ctx, tx, product)
}

func (s *Service) variantChanged(ctx context.Context, tx *tenancy.Tx, id string) error {
	return events.VariantProductChanged(ctx, tx, id, s.contentChanged)
}

// column is one database column a sent field may change. cast is empty for a plain value.
type column struct{ field, name, cast string }

// changes builds "SET a = $n, ..." from the sent fields; a JSON value is bound as text.
func changes(o *reqin.Object, columns []column, args []any) ([]string, []any, error) {
	var sets []string
	for _, c := range columns {
		if !o.Has(c.field) {
			continue
		}
		v := o.Value(c.field)
		if c.cast == "::text::jsonb" && v != nil {
			b, err := jsonx.Marshal(v)
			if err != nil {
				return nil, nil, err
			}
			v = string(b)
		}
		if list, ok := v.([]any); ok {
			v = texts(list)
		}
		args = append(args, v)
		sets = append(sets, c.name+" = $"+strconv.Itoa(len(args))+c.cast)
	}
	return sets, args, nil
}

func texts(list []any) []string {
	out := make([]string, len(list))
	for i, v := range list {
		out[i], _ = v.(string)
	}
	return out
}

func jsonOrNil(v any) (*string, error) {
	if v == nil {
		return nil, nil
	}
	b, err := jsonx.Marshal(v)
	text := string(b)
	return &text, err
}

func exists(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) (bool, error) {
	var one int
	err := tx.QueryRow(ctx, sql, args...).Scan(&one)
	if tenancy.NoRows(err) {
		return false, nil
	}
	return err == nil, err
}

// The rows of the store with these ids. A foreign key accepts a row of any store, so every id a request names is looked up.
const (
	ownProducts    = "select id::text from product where store_id = $1 and id = any($2::text[]::uuid[])"
	ownVariants    = "select id::text from product_variant where store_id = $1 and id = any($2::text[]::uuid[])"
	ownAssets      = "select id::text from asset where store_id = $1 and id = any($2::text[]::uuid[])"
	ownCollections = "select id::text from collection where store_id = $1 and id = any($2::text[]::uuid[])"
	ownLocations   = "select id::text from location where store_id = $1 and id = any($2::text[]::uuid[])"
	ownGroups      = "select id::text from product_option_group where store_id = $1 and id = any($2::text[]::uuid[])"
	ownOptions     = "select id::text from product_option where store_id = $1 and id = any($2::text[]::uuid[])"
)

// inStore answers 404 with message unless own finds every id.
func inStore(ctx context.Context, tx *tenancy.Tx, own, message string, ids ...string) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := scan(ctx, tx, func(id *string) []any { return []any{id} }, own, tx.StoreID(), ids)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !slices.Contains(rows, strings.ToLower(id)) {
			return refuse(http.StatusNotFound, message)
		}
	}
	return nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var notSlug = regexp.MustCompile(`[^a-z0-9]+`)

func dashed(s string, limit int) string {
	s = strings.Trim(notSlug.ReplaceAllString(jsnum.Trim(jsnum.Lower(s)), "-"), "-")
	return s[:min(len(s), limit)] // only ASCII is left
}

// slugify keeps the source's quirks: the cut at 80 may leave a hyphen at the end, and no usable character gives "item".
func slugify(s string) string {
	if s = dashed(s, 80); s == "" {
		return "item"
	}
	return s
}

// uniqueSlug returns base, or base with a random suffix when the store uses it already. taker selects the row that has slug $1.
func uniqueSlug(ctx context.Context, tx *tenancy.Tx, taker, base string) (string, error) {
	slug := base
	for range 5 {
		taken, err := exists(ctx, tx, taker, slug)
		if err != nil || !taken {
			return slug, err
		}
		slug = base + "-" + randomHex(2)
	}
	return base + "-" + randomHex(4), nil
}

func newSlug(ctx context.Context, tx *tenancy.Tx, taker string, b *reqin.Object) (string, error) {
	base := b.Text("slug")
	if base == "" {
		base = b.Text("name")
	}
	return uniqueSlug(ctx, tx, taker, slugify(base))
}

// page is the common paging of list routes.
func page(size int64, more ...reqin.Field) reqin.Type {
	return reqin.Shape(append(more,
		reqin.Field{Name: "page", Type: counted(1, 1, 0)},
		reqin.Field{Name: "pageSize", Type: counted(size, 1, 100)})...)
}

// counted is an integer query value with a default; high 0 sets no upper bound.
func counted(def, low, high int64) reqin.Type {
	bounds := []reqin.Bound{reqin.AtLeast(low)}
	if high > 0 {
		bounds = append(bounds, reqin.AtMost(high))
	}
	return reqin.Default(reqin.Coerced(reqin.Int(bounds...)), def)
}

func (c *call) window() (limit, offset string) {
	size := c.query.Int("pageSize")
	return strconv.FormatInt(size, 10), jsval.Number(float64(c.query.Int("page")-1) * float64(size)) // as the source multiplies: a huge page is refused by the database
}

func field(name string, t reqin.Type) reqin.Field { return reqin.Field{Name: name, Type: t} }

var (
	anyText  = reqin.Optional(reqin.String())
	nullText = reqin.Nullish(reqin.String())
	free     = reqin.Nullish(reqin.Record(reqin.String(), reqin.Any()))
	amount   = reqin.Int()
	dateTime = datetime(`Z`)
	zoned    = datetime(`(?:Z|(?:[+-](?:[01]\d|2[0-3]):[0-5]\d))`)
)

func text(low, high int64) reqin.Type { return reqin.String(reqin.Min(low), reqin.Max(high)) }

func datetime(zone string) reqin.Type {
	const date = `(?:(?:\d\d[2468][048]|\d\d[13579][26]|\d\d0[48]|[02468][048]00|[13579][26]00)-02-29|\d{4}-(?:(?:0[13578]|1[02])-(?:0[1-9]|[12]\d|3[01])|(?:0[469]|11)-(?:0[1-9]|[12]\d|30)|(?:02)-(?:0[1-9]|1\d|2[0-8])))`
	return reqin.String(reqin.Pattern(`^` + date + `T(?:(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?` + zone + `)$`))
}

// instant is new Date(s) for a text one of the types above accepted.
func instant(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	return t.UTC().Truncate(time.Millisecond), err
}

func (c *call) instant(field string) (*time.Time, error) {
	p := c.body.Ptr(field)
	if p == nil || *p == "" {
		return nil, nil
	}
	t, err := instant(*p)
	return &t, err
}
