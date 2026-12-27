package catalog

import (
	"context"
	"net/http"
	"regexp"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type picture struct {
	Path   string  `json:"path"`
	Width  *int64  `json:"width"`
	Height *int64  `json:"height"`
	Alt    *string `json:"alt"`

	Product *galleryLink `json:"product,omitempty"` // what the shop sells this picture as
}

// galleryTile stands for a gallery in a list. pictures counts those of the galleries inside it too, and without a cover of its
// own it shows the first of them.
type galleryTile struct {
	Slug     string  `json:"slug"`
	Name     string  `json:"name"`
	Pictures int64   `json:"pictures"`
	Cover    picture `json:"cover"`
}

type galleryLink struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
}

type galleryPage struct {
	Slug           string        `json:"slug"`
	Name           string        `json:"name"`
	Description    *string       `json:"description"`
	SEOTitle       *string       `json:"seoTitle"`
	SEODescription *string       `json:"seoDescription"`
	Parent         *galleryLink  `json:"parent"`
	Children       []galleryTile `json:"children"`
	Pictures       []picture     `json:"pictures"`
	Total          int64         `json:"total"`
	Page           int64         `json:"page"`
	PageSize       int64         `json:"pageSize"`
}

// tiles lists the published galleries directly under parent, or at the top for nil, that have a picture anywhere inside. An
// unpublished gallery hides what is inside it. union drops rows already seen, so a stored loop of parents ends.
// The laterals read each gallery by index, and shown makes the cover a column: under row security PostgreSQL uses no index for a
// coalesce, and would read every picture of the store. Galleries without a position come last, by name.
func tiles(ctx context.Context, tx *tenancy.Tx, parent *string) ([]galleryTile, error) {
	rows, err := tx.Query(ctx, `with recursive tree as (
			select id as root, id from collection where store_id = $1 and published and parent_id is not distinct from $2::text::uuid
			union select tree.root, c.id from tree join collection c on c.parent_id = tree.id where c.store_id = $1 and c.published),
		held as (select tree.root, first.asset_id, (sum(all_of.n) over (partition by tree.root))::bigint as total,
			row_number() over (partition by tree.root order by tree.id <> tree.root, c.position, c.name, c.id) as at
			from tree join collection c on c.id = tree.id
			cross join lateral (select asset_id from collection_asset where collection_id = tree.id and store_id = $1 order by position, asset_id limit 1) first
			cross join lateral (select count(*) as n from collection_asset where collection_id = tree.id and store_id = $1) all_of),
		shown as materialized (select r.id, r.slug, r.name, r.position, held.total, coalesce(r.image_asset_id, held.asset_id) as cover from held join collection r on r.id = held.root where held.at = 1)
		select shown.slug, shown.name, shown.total, a.path, a.width, a.height, a.alt from shown join asset a on a.id = shown.cover order by shown.position, shown.name, shown.id limit 500`, tx.StoreID(), parent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []galleryTile{}
	for rows.Next() {
		var t galleryTile
		if err := rows.Scan(&t.Slug, &t.Name, &t.Pictures, &t.Cover.Path, &t.Cover.Width, &t.Cover.Height, &t.Cover.Alt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Galleries is GET /v1/shop/galleries: the collections at the top that hold pictures.
func (s *Service) Galleries(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	var out struct {
		Items []galleryTile `json:"items"`
	}
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		out.Items, err = tiles(ctx, tx, nil)
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

// Gallery is GET /v1/shop/galleries/{slug}: a page of a collection's pictures and the galleries inside it.
func (s *Service) Gallery(w http.ResponseWriter, r *http.Request) error {
	page, size, err := galleryQuery(r)
	if err != nil {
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
	out := galleryPage{Pictures: []picture{}, Page: page, PageSize: size}
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		var id string
		var up galleryLink
		var upSlug, upName *string
		var hidden bool
		err := tx.QueryRow(ctx, `with recursive up as (select id, parent_id, published from collection where store_id = $1 and slug = $2
				union select c.id, c.parent_id, c.published from up join collection c on c.id = up.parent_id where c.store_id = $1)
			select g.id::text, g.slug, g.name, g.description, g.seo_title, g.seo_description, p.slug, p.name, exists (select 1 from up where not published)
			from collection g left join collection p on p.id = g.parent_id and p.store_id = $1 where g.store_id = $1 and g.slug = $2`, tx.StoreID(), slug).
			Scan(&id, &out.Slug, &out.Name, &out.Description, &out.SEOTitle, &out.SEODescription, &upSlug, &upName, &hidden)
		if tenancy.NoRows(err) || err == nil && hidden {
			return errCollection
		}
		if err != nil {
			return err
		}
		if upSlug != nil && upName != nil {
			up = galleryLink{*upSlug, *upName}
			out.Parent = &up
		}
		if out.Children, err = tiles(ctx, tx, &id); err != nil {
			return err
		}
		return hang(ctx, tx, &out, id)
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

// hang puts the pictures of the gallery that belong on out's page into it, and their number.
func hang(ctx context.Context, tx *tenancy.Tx, out *galleryPage, id string) error {
	if err := tx.QueryRow(ctx, "select count(*) from collection_asset where store_id = $1 and collection_id = $2", tx.StoreID(), id).Scan(&out.Total); err != nil {
		return err
	}
	// A picture is for sale when an active product with something to buy has it among its own; the oldest such product stands for it.
	rows, err := tx.Query(ctx, `with shown as (select ca.asset_id, ca.position from collection_asset ca where ca.store_id = $1 and ca.collection_id = $2 order by ca.position, ca.asset_id limit $3 offset $4),
		uses as (select product.featured_asset_id as asset_id, product.id from product where product.store_id = $1 and product.featured_asset_id in (select asset_id from shown)
			union select asset_id, product_id from product_asset where store_id = $1 and asset_id in (select asset_id from shown)),
		sold as (select distinct on (uses.asset_id) uses.asset_id, product.slug, product.name from uses join product on product.id = uses.id
			where product.store_id = $1 and `+active+` and exists (select 1 from product_variant pv where pv.product_id = product.id and pv.enabled = true and pv.deleted_at is null)
				and exists (select 1 from store where id = $1 and config->'selling' is distinct from 'false')
			order by uses.asset_id, product.created_at, product.id)
		select a.path, a.width, a.height, a.alt, sold.slug, sold.name from shown join asset a on a.id = shown.asset_id left join sold on sold.asset_id = shown.asset_id
		order by shown.position, shown.asset_id`, tx.StoreID(), id, out.PageSize, (out.Page-1)*out.PageSize)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p picture
		var product, name *string
		if err := rows.Scan(&p.Path, &p.Width, &p.Height, &p.Alt, &product, &name); err != nil {
			return err
		}
		if product != nil && name != nil {
			p.Product = &galleryLink{*product, *name}
		}
		out.Pictures = append(out.Pictures, p)
	}
	return rows.Err()
}

var shareKey = regexp.MustCompile("^[0-9a-f]{32}$")

// SharedGallery is GET /v1/shop/shared-galleries/{key}: a page of the gallery a private link leads to, on the site or not. It
// names no other gallery: those inside it have links of their own.
func (s *Service) SharedGallery(w http.ResponseWriter, r *http.Request) error {
	page, size, err := galleryQuery(r)
	if err != nil {
		return shopreq.Answer(w, err)
	}
	key := shopreq.Param(r, "key")
	if !shareKey.MatchString(key) {
		return errCollection
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	out := galleryPage{Children: []galleryTile{}, Pictures: []picture{}, Page: page, PageSize: size}
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		var id string
		err := tx.QueryRow(ctx, "select id::text, slug, name, description from collection where store_id = $1 and share_key = $2", tx.StoreID(), key).Scan(&id, &out.Slug, &out.Name, &out.Description)
		if tenancy.NoRows(err) {
			return errCollection
		}
		if err != nil {
			return err
		}
		return hang(ctx, tx, &out, id)
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

func galleryQuery(r *http.Request) (page, size int64, err error) {
	q, c := shopreq.ReadQuery(r), &shopreq.Checker{}
	page = c.IntegerOr(q, "page", 1, 1, 100000)
	size = c.IntegerOr(q, "pageSize", 60, 1, 100)
	return page, size, c.Err()
}
