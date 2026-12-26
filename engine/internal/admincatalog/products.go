package admincatalog

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// errMissing ends a transaction whose row is not there; each route words its own 404.
var errMissing = errors.New("row not found")

func found(err error, message string) error {
	if errors.Is(err, errMissing) {
		return refuse(http.StatusNotFound, message)
	}
	return err
}

type list struct {
	Items    any   `json:"items"`
	Total    int64 `json:"total"`
	Page     int64 `json:"page"`
	PageSize int64 `json:"pageSize"`
}

// sorts names the orders a list can be asked for; each but the first of a pair is the other one with a minus. The first is the default.
type sorts []struct{ name, by string }

func (o sorts) field() reqin.Field {
	names := make([]string, len(o))
	for i, x := range o {
		names[i] = x.name
	}
	return field("sort", reqin.Default(reqin.Enum(names...), names[0]))
}

// of is what follows ORDER BY for the asked order; tie makes the pages of equal rows stable.
func (o sorts) of(c *call, tie string) string {
	for _, x := range o {
		if x.name == c.query.Text("sort") {
			return x.by + ", " + tie
		}
	}
	return tie
}

func (c *call) list(items any, total int64) error {
	return c.ok(list{items, total, c.query.Int("page"), c.query.Int("pageSize")})
}

// scan collects rows; the result is never nil, so that it prints as [].
func scan[T any](ctx context.Context, tx *tenancy.Tx, into func(*T) []any, sql string, args ...any) ([]T, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		var v T
		if err := rows.Scan(into(&v)...); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Products is GET /v1/admin/products.
func (s *Service) Products() Handler {
	type row struct {
		ID        string  `json:"id"`
		Slug      string  `json:"slug"`
		Name      string  `json:"name"`
		Status    string  `json:"status"`
		AssetPath *string `json:"assetPath"`
		Variants  int64   `json:"variants"`
		MinPrice  *int64  `json:"minPrice"`
		Stock     int64   `json:"stock"`
	}
	orders := sorts{{"name", "product.name"}, {"-name", "product.name desc"}, {"price", "min_price nulls last"}, {"-price", "min_price desc nulls last"}, {"stock", "in_stock"}, {"-stock", "in_stock desc"},
		{"variants", "variants"}, {"-variants", "variants desc"}, {"status", "product.status, product.name"}, {"-status", "product.status desc, product.name"}}
	return s.route(input{query: page(25, field("q", anyText), field("status", anyText), orders.field())}, func(c *call) error {
		var rows []row
		var total int64
		err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			where, args := "product.deleted_at is null", []any{}
			if q := c.query.Text("q"); q != "" {
				args = append(args, "%"+q+"%")
				where += " and product.name ilike $1"
			}
			if status := c.query.Text("status"); status != "" {
				args = append(args, status)
				where += " and product.status = $" + quantity(len(args)) + "::product_status"
			}
			limit, offset := c.window()
			n := len(args)
			if rows, err = scan(ctx, tx, func(r *row) []any {
				return []any{&r.ID, &r.Slug, &r.Name, &r.Status, &r.AssetPath, &r.Variants, &r.MinPrice, &r.Stock}
			}, `select product.id::text, product.slug, product.name, product.status::text, asset.path,
				(select count(*) from product_variant pv where pv.product_id = product.id and pv.deleted_at is null)::int as variants,
				(select min(coalesce(pv.sale_price, pv.price)) from product_variant pv where pv.product_id = product.id and pv.deleted_at is null)::int as min_price,
				coalesce((select sum(st.on_hand + st.incoming - st.allocated) from product_variant pv join stock st on st.variant_id = pv.id where pv.product_id = product.id and pv.deleted_at is null), 0)::int as in_stock
				from product left join asset on asset.id = product.featured_asset_id where `+where+` order by `+orders.of(c, "product.id")+` limit $`+quantity(n+1)+` offset $`+quantity(n+2),
				append(args[:n:n], limit, offset)...); err != nil {
				return err
			}
			return tx.QueryRow(ctx, "select count(*)::int from product where "+where, args...).Scan(&total)
		})
		if err != nil {
			return err
		}
		return c.list(rows, total)
	})
}

type image struct {
	AssetID  string `json:"assetId"`
	Path     string `json:"path"`
	URL      string `json:"url"`
	Position int64  `json:"position"`
}

type variant struct {
	ID                  string   `json:"id"`
	SKU                 string   `json:"sku"`
	Name                string   `json:"name"`
	Price               int64    `json:"price"`
	SalePrice           *int64   `json:"salePrice"`
	IsPreOrder          bool     `json:"isPreOrder"`
	PreOrderPrice       *int64   `json:"preOrderPrice"`
	ShipDate            *string  `json:"shipDate"`
	ShipDateLabel       *string  `json:"shipDateLabel"`
	Enabled             bool     `json:"enabled"`
	FulfillmentType     string   `json:"fulfillmentType"`
	AppKey              *string  `json:"appKey"`
	ArtifactKey         *string  `json:"artifactKey"`
	LicenseSeats        int64    `json:"licenseSeats"`
	LicenseDurationDays *int64   `json:"licenseDurationDays"`
	UpdatesDurationDays *int64   `json:"updatesDurationDays"`
	UpdatedAt           string   `json:"updatedAt"`
	OnHand              int64    `json:"onHand"`
	Incoming            int64    `json:"incoming"`
	Allocated           int64    `json:"allocated"`
	BackorderLabel      *string  `json:"backorderLabel"`
	Available           int64    `json:"available"`
	ShipsNow            int64    `json:"shipsNow"`
	OptionIDs           []string `json:"optionIds"`

	shipDate  *time.Time
	updatedAt time.Time
}

// Product is GET /v1/admin/products/{id}. It shows deleted products too, as the source does.
func (s *Service) Product() Handler {
	return s.route(input{param: "id"}, func(c *call) error {
		var p struct {
			ID              string    `json:"id"`
			Slug            string    `json:"slug"`
			Name            string    `json:"name"`
			Description     *string   `json:"description"`
			Status          string    `json:"status"`
			AssetPath       *string   `json:"assetPath"`
			FeaturedAssetID *string   `json:"featuredAssetId"`
			UpdatedAt       string    `json:"updatedAt"`
			SEOTitle        *string   `json:"seoTitle"`
			SEODescription  *string   `json:"seoDescription"`
			Images          []image   `json:"images"`
			Variants        []variant `json:"variants"`
		}
		err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			var updated time.Time
			err := tx.QueryRow(ctx, `select p.id::text, p.slug, p.name, p.description, p.status::text, a.path, p.featured_asset_id::text, p.updated_at, p.seo_title, p.seo_description
				from product p left join asset a on a.id = p.featured_asset_id where p.id = $1`, c.id).
				Scan(&p.ID, &p.Slug, &p.Name, &p.Description, &p.Status, &p.AssetPath, &p.FeaturedAssetID, &updated, &p.SEOTitle, &p.SEODescription)
			if tenancy.NoRows(err) {
				return errMissing
			}
			if err != nil {
				return err
			}
			p.UpdatedAt = jsval.ISO(updated)
			if p.Variants, err = scan(ctx, tx, func(v *variant) []any {
				return []any{&v.ID, &v.SKU, &v.Name, &v.Price, &v.SalePrice, &v.IsPreOrder, &v.PreOrderPrice, &v.shipDate, &v.ShipDateLabel, &v.Enabled, &v.FulfillmentType, &v.AppKey, &v.ArtifactKey,
					&v.LicenseSeats, &v.LicenseDurationDays, &v.UpdatesDurationDays, &v.updatedAt, &v.OnHand, &v.Incoming, &v.Allocated, &v.BackorderLabel, &v.OptionIDs}
			}, `select v.id::text, v.sku, v.name, v.price, v.sale_price, v.is_pre_order, v.pre_order_price, v.ship_date,
				case when jsonb_typeof(v.metafields->'shipDateLabel') = 'string' then nullif(v.metafields->>'shipDateLabel', '') end,
				v.enabled, v.fulfillment_type::text, v.app_key, v.artifact_key, v.license_seats, v.license_duration_days, v.updates_duration_days, v.updated_at,
				coalesce(k.on_hand, 0), coalesce(k.incoming, 0), coalesce(k.allocated, 0), v.backorder_label,
				array(select vo.option_id::text from variant_option vo where vo.variant_id = v.id order by vo.option_id)
				from product_variant v left join stock k on k.variant_id = v.id where v.product_id = $1 and v.deleted_at is null order by v.name, v.id`, c.id); err != nil {
				return err
			}
			for i := range p.Variants {
				v := &p.Variants[i]
				q := stock.Quantities{OnHand: v.OnHand, Incoming: v.Incoming, Allocated: v.Allocated}
				v.UpdatedAt, v.ShipDate, v.Available, v.ShipsNow = jsval.ISO(v.updatedAt), jsval.ISOOrNil(v.shipDate), q.SellableRaw(), q.ShipsNow()
			}
			p.Images, err = scan(ctx, tx, func(i *image) []any { return []any{&i.AssetID, &i.Path, &i.URL, &i.Position} },
				`select pa.asset_id::text, a.path, '/assets/' || a.path, pa.position from product_asset pa join asset a on a.id = pa.asset_id where pa.product_id = $1 order by pa.position, pa.asset_id`, c.id)
			return err
		})
		if err != nil {
			return found(err, "product not found")
		}
		return c.ok(p)
	})
}

// CreateProduct is POST /v1/admin/products.
func (s *Service) CreateProduct() Handler {
	body := reqin.Shape(field("name", text(1, 255)), field("slug", reqin.Optional(reqin.String(reqin.Max(255)))),
		field("description", reqin.Optional(reqin.String(reqin.Max(50000)))), field("status", reqin.Default(reqin.Enum("draft", "active"), "draft")))
	return s.route(writing("", body), func(c *call) error {
		var id, slug string
		err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			if slug, err = newSlug(ctx, tx, "select 1 from product where slug = $1 limit 1", c.body); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `insert into product (store_id, name, slug, description, status) values ($1, $2, $3, $4, $5::text::product_status) returning id::text`,
				tx.StoreID(), c.body.Text("name"), slug, c.body.Ptr("description"), c.body.Text("status")).Scan(&id); err != nil {
				return err
			}
			if err := c.audit(ctx, tx, "product", id, "create", obj{kv("name", c.body.Text("name")), kv("slug", slug)}); err != nil {
				return err
			}
			return s.productChanged(ctx, tx, id)
		})
		if err != nil {
			return err
		}
		return c.ok(obj{kv("id", id), kv("slug", slug)})
	})
}

var productColumns = []column{{"name", "name", ""}, {"description", "description", ""}, {"status", "status", "::text::product_status"}, {"vendor", "vendor", ""},
	{"productType", "product_type", ""}, {"tags", "tags", ""}, {"seoTitle", "seo_title", ""}, {"seoDescription", "seo_description", ""},
	{"metafields", "metafields", "::text::jsonb"}, {"featuredAssetId", "featured_asset_id", ""}}

// stale reports whether the row was saved after the time the editor loaded. The database keeps microseconds and the editor
// milliseconds, so the comparison is in milliseconds.
func (c *call) stale(saved time.Time) (bool, error) {
	expected, err := c.instant("expectedUpdatedAt")
	return expected != nil && saved.Truncate(time.Millisecond).After(*expected), err
}

// UpdateProduct is PATCH /v1/admin/products/{id}. A product somebody else saved in the meantime is a 409 (#406).
func (s *Service) UpdateProduct() Handler {
	body := reqin.Shape(field("name", reqin.Optional(text(1, 300))), field("description", reqin.Nullish(reqin.String(reqin.Max(100000)))),
		field("status", reqin.Optional(reqin.Enum("draft", "active"))), field("vendor", nullText), field("productType", nullText),
		field("tags", reqin.Nullish(reqin.Array(reqin.String(reqin.Max(100)), reqin.Max(100)))), field("seoTitle", nullText), field("seoDescription", nullText),
		field("metafields", free), field("featuredAssetId", reqin.Nullish(reqin.String(reqin.GUID()))), field("expectedUpdatedAt", reqin.Optional(dateTime)))
	return s.route(writing("id", body), func(c *call) error {
		var updated time.Time
		err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			var status string
			err := tx.QueryRow(ctx, "select status::text, updated_at from product where id = $1 for update", c.id).Scan(&status, &updated)
			if tenancy.NoRows(err) {
				return errMissing
			}
			if err != nil {
				return err
			}
			if old, err := c.stale(updated); err != nil || old {
				return orElse(err, refuse(http.StatusConflict, "Product changed since you opened it"))
			}
			if asset := c.body.Ptr("featuredAssetId"); asset != nil {
				if err := inStore(ctx, tx, ownAssets, "asset not found", *asset); err != nil {
					return err
				}
			}
			if c.body.Has("featuredAssetId") {
				if err := s.clearGalleries(ctx, tx, c.id); err != nil {
					return err
				}
			}
			sets, args, err := changes(c.body, productColumns, []any{c.id})
			if err != nil {
				return err
			}
			// The answer is the stored time (a trigger writes the start of the transaction), never a clock read here: a save
			// that began inside this transaction must not look older than the editor's token (#483).
			if err := tx.QueryRow(ctx, "update product set "+strings.Join(append(sets, "updated_at = now()"), ", ")+" where id = $1 returning updated_at", args...).Scan(&updated); err != nil {
				return err
			}
			to := c.body.Text("status")
			if to == "" {
				to = status
			}
			if err := c.audit(ctx, tx, "product", c.id, "update", without(c.body, "expectedUpdatedAt"), status, to); err != nil {
				return err
			}
			return s.productChanged(ctx, tx, c.id)
		})
		if err != nil {
			return found(err, "product not found")
		}
		return c.ok(obj{kv("id", c.id), kv("updatedAt", jsval.ISO(updated))})
	})
}

func orElse(err, other error) error {
	if err != nil {
		return err
	}
	return other
}

const liveProduct = "select 1 from product where id = $1 and deleted_at is null limit 1"

func requireRow(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) error {
	ok, err := exists(ctx, tx, sql, args...)
	if err == nil && !ok {
		return errMissing
	}
	return err
}

// AttachImage is POST /v1/admin/products/{id}/assets.
func (s *Service) AttachImage() Handler {
	body := reqin.Shape(field("assetId", reqin.String(reqin.GUID())), field("position", reqin.Optional(reqin.Int(reqin.AtLeast(0)))))
	return s.route(writing("id", body), func(c *call) error {
		err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			if err := requireRow(ctx, tx, liveProduct, c.id); err != nil {
				return err
			}
			if err := requireRow(ctx, tx, "select 1 from asset where id = $1 limit 1", c.body.Text("assetId")); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "insert into product_asset (store_id, product_id, asset_id, position) values ($1, $2, $3, $4) on conflict do nothing",
				tx.StoreID(), c.id, c.body.Text("assetId"), c.body.Int("position")); err != nil {
				return err
			}
			return s.productChanged(ctx, tx, c.id)
		})
		if err != nil {
			return found(err, "product or asset not found")
		}
		return c.ok(done)
	})
}

// DetachImage is DELETE /v1/admin/products/{id}/assets/{assetId}.
func (s *Service) DetachImage() Handler {
	return s.route(writing("id", nil), func(c *call) error {
		asset, err := reqin.Param(c.Request, "assetId", reqin.String())
		if err != nil {
			return err
		}
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			if err := inStore(ctx, tx, ownProducts, "product or asset not found", c.id); err != nil {
				return err
			}
			if err := inStore(ctx, tx, ownAssets, "product or asset not found", asset); err != nil {
				return err
			}
			if err := s.clearGalleries(ctx, tx, c.id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "delete from product_asset where product_id = $1 and asset_id = $2", c.id, asset); err != nil {
				return err
			}
			return s.productChanged(ctx, tx, c.id)
		}); err != nil {
			return err
		}
		return c.ok(done)
	})
}

// DeleteProduct is DELETE /v1/admin/products/{id}. It hides the product and its variants; past orders keep their snapshots.
func (s *Service) DeleteProduct() Handler {
	return s.route(writing("id", nil), func(c *call) error {
		err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			if err := requireRow(ctx, tx, liveProduct, c.id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "update product set deleted_at = $2, status = 'draft' where id = $1", c.id, s.nowMS()); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "update product_variant set deleted_at = $2, enabled = false where product_id = $1", c.id, s.nowMS()); err != nil {
				return err
			}
			if err := c.audit(ctx, tx, "product", c.id, "delete", nil); err != nil {
				return err
			}
			return s.productChanged(ctx, tx, c.id)
		})
		if err != nil {
			return found(err, "product not found")
		}
		return c.ok(obj{kv("id", c.id)})
	})
}
