package admincatalog

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// maxPictures bounds one gallery, so that its whole order fits one request.
const maxPictures = 2000

var pictureIDs = reqin.Shape(field("assetIds", reqin.Array(reqin.String(reqin.GUID()), reqin.Min(1), reqin.Max(maxPictures))))

func (c *call) pictures() []string {
	ids := texts(c.body.List("assetIds"))
	for i := range ids {
		ids[i] = strings.ToLower(ids[i])
	}
	return ids
}

// changeGallery is changeCollection for one editor at a time, so that two uploads cannot take the same place.
func (s *Service) changeGallery(c *call, edit func(ctx context.Context, tx *tenancy.Tx) error) error {
	return found(s.changeCollection(c, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := tx.Exec(ctx, "update collection set updated_at = now() where id = $1", c.id); err != nil { // locks it, and dates the sitemap
			return err
		}
		return edit(ctx, tx)
	}), noCollection)
}

// Pictures is GET /v1/admin/collections/{id}/assets: the gallery of a collection, in its order. coverAssetId is null until one is chosen.
func (s *Service) Pictures() Handler {
	type picture struct {
		image
		Width  *int64  `json:"width"`
		Height *int64  `json:"height"`
		Alt    *string `json:"alt"`

		Original bool    `json:"original"`  // the caller may download it
		Product  *string `json:"productId"` // the product that has this picture, draft or not
	}
	return s.route(input{param: "id", query: page(100)}, func(c *call) error {
		var items []picture
		var total int64
		var cover *string
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			err = tx.QueryRow(ctx, "select image_asset_id::text from collection where id = $1", c.id).Scan(&cover)
			if tenancy.NoRows(err) {
				return errMissing
			}
			if err != nil {
				return err
			}
			limit, offset := c.window()
			if items, err = scan(ctx, tx, func(p *picture) []any {
				return []any{&p.AssetID, &p.Path, &p.URL, &p.Position, &p.Width, &p.Height, &p.Alt, &p.Original, &p.Product}
			},
				`select a.id::text, a.path, '/assets/' || a.path, ca.position, a.width, a.height, a.alt, $4 and exists (select from asset_original o where o.asset_id = a.id),
				(select p.id::text from product p where p.deleted_at is null and (p.featured_asset_id = a.id or exists (select from product_asset pa where pa.product_id = p.id and pa.asset_id = a.id)) order by p.status = 'active' desc, p.created_at, p.id limit 1)
				from collection_asset ca join asset a on a.id = ca.asset_id
				where ca.collection_id = $1 order by ca.position, ca.asset_id limit $2 offset $3`, c.id, limit, offset, auth.RequireOwner(c.st) == nil); err != nil {
				return err
			}
			return tx.QueryRow(ctx, "select count(*) from collection_asset where collection_id = $1", c.id).Scan(&total)
		}); err != nil {
			return found(err, noCollection)
		}
		return c.ok(obj{kv("items", items), kv("total", total), kv("coverAssetId", cover)})
	})
}

// AddPictures is POST /v1/admin/collections/{id}/assets. New pictures go to the end in the order given; one already there stays.
func (s *Service) AddPictures() Handler {
	return s.route(writing("id", pictureIDs), func(c *call) error {
		ids := c.pictures()
		if err := s.changeGallery(c, func(ctx context.Context, tx *tenancy.Tx) error {
			if err := inStore(ctx, tx, ownAssets, "asset not found", ids...); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into collection_asset (store_id, collection_id, asset_id, position)
				select $1::uuid, $2::uuid, n.id, n.at + (select coalesce(max(position) + 1, 0) from collection_asset where collection_id = $2)
				from (select id, row_number() over (order by min(at)) - 1 as at from unnest($3::text[]::uuid[]) with ordinality u(id, at)
					where id not in (select asset_id from collection_asset where collection_id = $2) group by id) n`, tx.StoreID(), c.id, ids); err != nil {
				return err
			}
			var total int64
			if err := tx.QueryRow(ctx, "select count(*) from collection_asset where collection_id = $1", c.id).Scan(&total); err != nil {
				return err
			}
			if total > maxPictures {
				return refuse(http.StatusBadRequest, "a gallery holds up to 2000 pictures")
			}
			return c.audit(ctx, tx, "collection", c.id, "add_pictures", obj{kv("pictures", len(ids))})
		}); err != nil {
			return err
		}
		return c.ok(done)
	})
}

// OrderPictures is PUT /v1/admin/collections/{id}/assets/reorder. As with options, the list must name each picture once.
func (s *Service) OrderPictures() Handler {
	return s.route(writing("id", pictureIDs), func(c *call) error {
		order := c.pictures()
		if err := s.changeGallery(c, func(ctx context.Context, tx *tenancy.Tx) error {
			current, err := scan(ctx, tx, func(id *string) []any { return []any{id} }, "select asset_id::text from collection_asset where collection_id = $1", c.id)
			if err != nil {
				return err
			}
			slices.Sort(current)
			if !slices.Equal(current, slices.Sorted(slices.Values(order))) {
				return refuse(http.StatusBadRequest, "assetIds must be a permutation of the gallery's current pictures")
			}
			_, err = tx.Exec(ctx, `update collection_asset ca set position = u.at - 1 from unnest($2::text[]::uuid[]) with ordinality u(id, at)
				where ca.collection_id = $1 and ca.asset_id = u.id`, c.id, order)
			return err
		}); err != nil {
			return err
		}
		return c.ok(done)
	})
}

// RemovePicture is DELETE /v1/admin/collections/{id}/assets/{assetId}. The picture stays in the store.
func (s *Service) RemovePicture() Handler {
	return s.route(writing("id", nil), func(c *call) error {
		asset, err := reqin.Param(c.Request, "assetId", reqin.String())
		if err != nil {
			return err
		}
		if err := s.changeGallery(c, func(ctx context.Context, tx *tenancy.Tx) error {
			if err := inStore(ctx, tx, ownAssets, "asset not found", asset); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "delete from collection_asset where collection_id = $1 and asset_id = $2", c.id, asset); err != nil {
				return err
			}
			return c.audit(ctx, tx, "collection", c.id, "remove_picture", obj{kv("assetId", asset)})
		}); err != nil {
			return err
		}
		return c.ok(done)
	})
}

// ShareGallery is POST /v1/admin/collections/{id}/link: a new private link for the gallery. One it had before stops working.
func (s *Service) ShareGallery() Handler {
	return s.route(writing("id", nil), func(c *call) error {
		key := randomHex(16)
		if err := s.setLink(c, &key, "share"); err != nil {
			return err
		}
		return c.ok(obj{kv("shareKey", key)})
	})
}

// UnshareGallery is DELETE /v1/admin/collections/{id}/link.
func (s *Service) UnshareGallery() Handler {
	return s.route(writing("id", nil), func(c *call) error {
		if err := s.setLink(c, nil, "unshare"); err != nil {
			return err
		}
		return c.ok(done)
	})
}

// setLink leaves the cache alone: no page of the site shows the link or changes with it.
func (s *Service) setLink(c *call, key *string, action string) error {
	return found(s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
		if err := requireRow(ctx, tx, "select 1 from collection where id = $1", c.id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "update collection set share_key = $2 where id = $1", c.id, key); err != nil {
			return err
		}
		return c.audit(ctx, tx, "collection", c.id, action, obj{}) // never the key: more people read the log
	}), noCollection)
}
