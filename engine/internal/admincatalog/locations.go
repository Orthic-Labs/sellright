package admincatalog

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Locations is GET /v1/admin/locations.
func (s *Service) Locations() Handler {
	type row struct {
		id, store, name, code string
		address               *string
		isDefault, enabled    bool
		created               time.Time
	}
	return s.route(input{}, func(c *call) error {
		var rows []row
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			rows, err = scan(ctx, tx, func(r *row) []any {
				return []any{&r.id, &r.store, &r.name, &r.code, &r.address, &r.isDefault, &r.enabled, &r.created}
			}, "select id::text, store_id::text, name, code, address::text, is_default, enabled, created_at from location order by is_default desc, name, id")
			return err
		}); err != nil {
			return err
		}
		items := make([]obj, len(rows))
		for i, r := range rows {
			address, err := jsval.Canonical(r.address)
			if err != nil {
				return err
			}
			items[i] = obj{kv("id", r.id), kv("storeId", r.store), kv("name", r.name), kv("code", r.code), kv("address", address), kv("isDefault", r.isDefault),
				kv("enabled", r.enabled), kv("createdAt", jsval.ISO(r.created))}
		}
		return c.ok(obj{kv("items", items)})
	})
}

// CreateLocation is POST /v1/admin/locations.
func (s *Service) CreateLocation() Handler {
	body := reqin.Shape(field("name", text(1, 255)), field("code", text(1, 64)), field("isDefault", reqin.Default(reqin.Bool(), false)),
		field("address", reqin.Optional(reqin.Record(reqin.String(), reqin.Any()))))
	return s.route(writing("", body), func(c *call) error {
		address, err := jsonOrNil(c.body.Value("address"))
		if err != nil {
			return err
		}
		var id string
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			if c.body.Flag("isDefault") {
				if _, err := tx.Exec(ctx, "update location set is_default = false where is_default = true"); err != nil {
					return err
				}
			}
			return tx.QueryRow(ctx, "insert into location (store_id, name, code, is_default, address) values ($1, $2, $3, $4, $5::text::jsonb) returning id::text",
				tx.StoreID(), c.body.Text("name"), c.body.Text("code"), c.body.Flag("isDefault"), address).Scan(&id)
		}); err != nil {
			return err
		}
		return c.ok(obj{kv("id", id)})
	})
}

// VariantLocations is GET /v1/admin/variants/{id}/stock/locations.
func (s *Service) VariantLocations() Handler {
	type row struct {
		LocationID string `json:"locationId"`
		Name       string `json:"name"`
		Code       string `json:"code"`
		OnHand     int64  `json:"onHand"`
	}
	return s.route(input{param: "id"}, func(c *call) error {
		var items []row
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			if err := inStore(ctx, tx, ownVariants, noVariant, c.id); err != nil {
				return err
			}
			items, err = scan(ctx, tx, func(r *row) []any { return []any{&r.LocationID, &r.Name, &r.Code, &r.OnHand} },
				"select l.id::text, l.name, l.code, k.on_hand from stock_location k join location l on l.id = k.location_id where k.variant_id = $1 order by l.name, l.id", c.id)
			return err
		}); err != nil {
			return err
		}
		return c.ok(obj{kv("items", items)})
	})
}

func places(ctx context.Context, tx *tenancy.Tx, variant string, locations ...string) error {
	if err := inStore(ctx, tx, ownVariants, noVariant, variant); err != nil {
		return err
	}
	return inStore(ctx, tx, ownLocations, "location not found", locations...)
}

// locationDelta applies a new count at one location to the stock for sale. Sales lower the total but no location, so the total
// is never the sum of the locations: only the difference counts, and it cannot take the total below what orders hold.
func locationDelta(before, after, onHand, allocated int64) int64 {
	target := onHand + after - before
	if after >= before {
		return target
	}
	return max(target, min(max(0, allocated), onHand))
}

// SetLocationStock is PATCH /v1/admin/variants/{id}/location-stock.
func (s *Service) SetLocationStock() Handler {
	body := reqin.Shape(field("locationId", reqin.String(reqin.Max(64))), field("onHand", reqin.Int(reqin.AtLeast(0), reqin.AtMost(stockMax))))
	return s.route(writing("id", body), func(c *call) error {
		place, count := c.body.Text("locationId"), c.body.Int("onHand")
		out := level{ID: c.id}
		err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			if err := places(ctx, tx, c.id, place); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "insert into stock (store_id, variant_id, on_hand, allocated) values ($1, $2, 0, 0) on conflict do nothing", tx.StoreID(), c.id); err != nil {
				return err
			}
			cur, err := lockStock(ctx, tx, c.id) // before the location rows, like every other writer
			if err != nil {
				return err
			}
			if cur == nil {
				return errMissing
			}
			var before int64
			if err := tx.QueryRow(ctx, "select on_hand from stock_location where variant_id = $1 and location_id = $2 and store_id = $3 for update", c.id, place, tx.StoreID()).Scan(&before); err != nil && !tenancy.NoRows(err) {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into stock_location (store_id, variant_id, location_id, on_hand) values ($1, $2, $3, $4)
				on conflict (variant_id, location_id) do update set on_hand = excluded.on_hand`, tx.StoreID(), c.id, place, count); err != nil {
				return err
			}
			if out.OnHand = locationDelta(before, count, cur.OnHand, cur.Allocated); out.OnHand != cur.OnHand {
				if _, err := c.setOnHand(ctx, tx, c.id, out.OnHand, cur, "admin_adjust"); err != nil {
					return err
				}
			}
			out.Warning = warning(out.OnHand, cur)
			return s.variantChanged(ctx, tx, c.id)
		})
		if err != nil {
			return found(err, noVariant)
		}
		s.Publish.StockChanged(c.st.Slug)
		return c.ok(out)
	})
}

// TransferStock is POST /v1/admin/variants/{id}/transfer. The number for sale does not change.
func (s *Service) TransferStock() Handler {
	place := reqin.String(reqin.Max(64))
	body := reqin.Shape(field("fromLocationId", place), field("toLocationId", place), field("quantity", reqin.Int(reqin.AtLeast(1), reqin.AtMost(stockMax))))
	return s.route(writing("id", body), func(c *call) error {
		from, to, n := c.body.Text("fromLocationId"), c.body.Text("toLocationId"), c.body.Int("quantity")
		if from == to {
			return refuse(http.StatusBadRequest, "source and destination locations must differ")
		}
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			if err := places(ctx, tx, c.id, from, to); err != nil {
				return err
			}
			for _, id := range slices.Sorted(slices.Values([]string{from, to})) {
				if _, err := tx.Exec(ctx, "select 1 from stock_location where variant_id = $1 and location_id = $2 and store_id = $3 for update", c.id, id, tx.StoreID()); err != nil {
					return err
				}
			}
			moved, err := tx.Exec(ctx, "update stock_location set on_hand = on_hand - $3 where variant_id = $1 and location_id = $2 and on_hand >= $3", c.id, from, n)
			if err != nil {
				return err
			}
			if moved == 0 {
				return refuse(http.StatusConflict, "insufficient stock at the source location")
			}
			_, err = tx.Exec(ctx, `insert into stock_location (store_id, variant_id, location_id, on_hand) values ($1, $2, $3, $4)
				on conflict (variant_id, location_id) do update set on_hand = stock_location.on_hand + excluded.on_hand`, tx.StoreID(), c.id, to, n)
			return err
		}); err != nil {
			return err
		}
		return c.ok(obj{kv("id", c.id)})
	})
}
