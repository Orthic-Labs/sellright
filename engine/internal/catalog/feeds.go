package catalog

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const maxFeedBuilds = 2

// feedGate bounds feed builds, whose cost grows with the catalogue: one per store and maxFeedBuilds in the process. A
// request over the limit is told to retry. No build is shared between requests: each answer carries its own stock read.
type feedGate struct {
	mu       sync.Mutex
	building map[string]bool
}

// admit returns the function that ends the build, or nil when the limit is reached.
func (g *feedGate) admit(storeID string) (release func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.building[storeID] || len(g.building) >= maxFeedBuilds {
		return nil
	}
	g.building[storeID] = true
	return sync.OnceFunc(func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		delete(g.building, storeID)
	})
}

// Feed is GET /v1/shop/feeds/{channel}, with or without ".csv": one row per enabled variant of an active product, from the
// live tables.
func (s *Service) Feed(w http.ResponseWriter, r *http.Request) error {
	channel := shopreq.Param(r, "channel")
	if channel == "" {
		return shopreq.NoRoute(w)
	}
	if n := len(channel) - len(".csv"); n >= 0 && trimLower(channel[n:]) == ".csv" {
		channel = channel[:n]
	}
	c := &shopreq.Checker{}
	c.Choice(shopreq.Query{"channel": {channel}}, "channel", "google", "facebook", "pinterest")
	if err := c.Err(); err != nil {
		return shopreq.Answer(w, err)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	config, err := feedConfigFor(st, s.StorefrontURL)
	if err != nil {
		return err
	}
	release := s.feeds.admit(st.ID)
	if release == nil {
		return &httpx.Error{Status: http.StatusServiceUnavailable, Code: "FEED_BUSY", Message: "feed busy", RetryAfter: 30 * time.Second}
	}
	defer release()
	rows, err := s.feedRows(r.Context(), st)
	if err != nil {
		return err
	}
	csv, err := renderFeed(channel, rows, &config)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Cache-Control", httpx.NoStore)
	_, err = w.Write([]byte(csv))
	return err
}

func (s *Service) feedRows(ctx context.Context, st *Store) ([]feedRow, error) {
	var out []feedRow
	err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, `select pv.id::text, pv.sku, pv.name, pv.price, pv.sale_price, pv.is_pre_order, pv.pre_order_price, pv.fulfillment_type::text, pv.barcode,
			product.id::text, product.slug, product.name, product.description, product.vendor, product.product_type, product.metafields::text, asset.path,
			coalesce(stk.on_hand, 0), coalesce(stk.incoming, 0), coalesce(stk.allocated, 0)
			from product_variant pv join product on product.id = pv.product_id
			left join asset on asset.id = product.featured_asset_id
			left join stock stk on stk.variant_id = pv.id
			where pv.store_id = $1 and `+active+` and pv.enabled = true and pv.deleted_at is null
			order by product.name, pv.sku`, st.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		var variantIDs, productIDs []string
		seen := map[string]bool{}
		for rows.Next() {
			r := feedRow{options: map[string]string{}}
			var metafields *string
			if err := rows.Scan(&r.variantID, &r.sku, &r.variantName, &r.prices.Price, &r.prices.SalePrice, &r.prices.IsPreOrder, &r.prices.PreOrderPrice, &r.fulfillment, &r.barcode,
				&r.productID, &r.productSlug, &r.productName, &r.description, &r.vendor, &r.productType, &metafields, &r.image,
				&r.stock.OnHand, &r.stock.Incoming, &r.stock.Allocated); err != nil {
				return err
			}
			r.feedTitle = feedTitle(metafields)
			out = append(out, r)
			variantIDs = append(variantIDs, r.variantID)
			if !seen[r.productID] {
				seen[r.productID] = true
				productIDs = append(productIDs, r.productID)
			}
		}
		if err := rows.Err(); err != nil || len(out) == 0 {
			return err
		}
		// A variant should have one value per group. If it has two the last in the merchant's
		// order counts.
		options := map[string]map[string]string{}
		if rows, err = tx.Query(ctx, `select vo.variant_id::text, g.name, o.value from variant_option vo join product_option o on o.id = vo.option_id
			join product_option_group g on g.id = o.group_id where vo.variant_id = any($1::text[]::uuid[]) and vo.store_id = $2
			order by g.position, g.id, o.position, o.id`, variantIDs, st.ID); err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, name, v string
			if err := rows.Scan(&id, &name, &v); err != nil {
				return err
			}
			if options[id] == nil {
				options[id] = map[string]string{}
			}
			options[id][trimLower(name)] = v
		}
		if err := rows.Err(); err != nil {
			return err
		}
		gallery, err := grouped(ctx, tx, `select product_asset.product_id::text, asset.path from product_asset join asset on asset.id = product_asset.asset_id
			where product_asset.product_id = any($1::text[]::uuid[]) and product_asset.store_id = $2 order by product_asset.position, product_asset.asset_id`, productIDs, st.ID)
		if err != nil {
			return err
		}
		own, err := grouped(ctx, tx, `select variant_asset.variant_id::text, asset.path from variant_asset join asset on asset.id = variant_asset.asset_id
			where variant_asset.variant_id = any($1::text[]::uuid[]) and variant_asset.store_id = $2 order by variant_asset.position`, variantIDs, st.ID)
		if err != nil {
			return err
		}
		for i := range out {
			r := &out[i]
			if o := options[r.variantID]; o != nil {
				r.options = o
			}
			// A variant's own images come first; then the product's featured image, then its gallery.
			mine, shared := own[r.variantID], gallery[r.productID]
			switch {
			case len(mine) > 0:
				r.image = &mine[0]
			case r.image == nil && len(shared) > 0:
				r.image = &shared[0]
			}
			rest := shared
			if len(mine) > 1 {
				rest = mine
			}
			for _, p := range rest {
				if p != "" && (r.image == nil || p != *r.image) {
					r.moreImages = append(r.moreImages, p)
				}
			}
		}
		return nil
	})
	return out, err
}

// grouped reads (key, value) rows into lists, in row order.
func grouped(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) (map[string][]string, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = append(out[k], v)
	}
	return out, rows.Err()
}
