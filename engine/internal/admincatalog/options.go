package admincatalog

import (
	"context"
	"net/http"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	noProduct = "product not found"
	noGroup   = "option group not found"
)

// Options is GET /v1/admin/products/{id}/options, in the order the merchant chose.
func (s *Service) Options() Handler {
	type option struct {
		ID       string `json:"id"`
		Value    string `json:"value"`
		Position int64  `json:"position"`

		group string
	}
	type group struct {
		ID       string   `json:"id"`
		Name     string   `json:"name"`
		Position int64    `json:"position"`
		Options  []option `json:"options"`
	}
	return s.route(input{param: "id"}, func(c *call) error {
		var groups []group
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			if err := inStore(ctx, tx, ownProducts, noProduct, c.id); err != nil {
				return err
			}
			if groups, err = scan(ctx, tx, func(g *group) []any { return []any{&g.ID, &g.Name, &g.Position} },
				"select id::text, name, position from product_option_group where product_id = $1 order by position, id", c.id); err != nil {
				return err
			}
			options, err := scan(ctx, tx, func(o *option) []any { return []any{&o.ID, &o.group, &o.Value, &o.Position} },
				`select id::text, group_id::text, value, position from product_option where group_id in (select id from product_option_group where product_id = $1) order by position, id`, c.id)
			for i := range groups {
				groups[i].Options = slices.DeleteFunc(slices.Clone(options), func(o option) bool { return o.group != groups[i].ID })
			}
			return err
		}); err != nil {
			return err
		}
		return c.ok(obj{kv("groups", groups)})
	})
}

// AddOptionGroup is POST /v1/admin/products/{id}/option-groups. New groups and values go last.
func (s *Service) AddOptionGroup() Handler {
	body := reqin.Shape(field("name", text(1, 255)), field("values", reqin.Optional(reqin.Array(text(1, 255), reqin.Max(200)))))
	return s.route(writing("id", body), func(c *call) error {
		var id string
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			if err := inStore(ctx, tx, ownProducts, noProduct, c.id); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `insert into product_option_group (store_id, product_id, name, position)
				values ($1, $2, $3, (select count(*) from product_option_group where product_id = $2)) returning id::text`, tx.StoreID(), c.id, c.body.Text("name")).Scan(&id); err != nil {
				return err
			}
			for i, v := range texts(c.body.List("values")) {
				if _, err := tx.Exec(ctx, "insert into product_option (store_id, group_id, value, position) values ($1, $2, $3, $4)", tx.StoreID(), id, v, i); err != nil {
					return err
				}
			}
			return s.productChanged(ctx, tx, c.id)
		}); err != nil {
			return err
		}
		return c.ok(obj{kv("id", id)})
	})
}

// groupChanged announces the product an option group belongs to.
func (s *Service) groupChanged(ctx context.Context, tx *tenancy.Tx, group string) error {
	var product string
	err := tx.QueryRow(ctx, "select product_id::text from product_option_group where id = $1", group).Scan(&product)
	if tenancy.NoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.productChanged(ctx, tx, product)
}

// AddOption is POST /v1/admin/option-groups/{groupId}/options.
func (s *Service) AddOption() Handler {
	return s.route(writing("groupId", reqin.Shape(field("value", text(1, 255)))), func(c *call) error {
		var id string
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			if err := inStore(ctx, tx, ownGroups, noGroup, c.id); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `insert into product_option (store_id, group_id, value, position)
				values ($1, $2, $3, (select count(*) from product_option where group_id = $2)) returning id::text`, tx.StoreID(), c.id, c.body.Text("value")).Scan(&id); err != nil {
				return err
			}
			return s.groupChanged(ctx, tx, c.id)
		}); err != nil {
			return err
		}
		return c.ok(obj{kv("id", id)})
	})
}

// reorder numbers the children of one parent. The list must name each of them once: an old list would lose a position, and a
// foreign id would enter this parent.
func (s *Service) reorder(param, own, missing, children, renumber, refusal string, changed func(ctx context.Context, tx *tenancy.Tx, id string) error) Handler {
	body := reqin.Shape(field("order", reqin.Array(reqin.String(reqin.Max(64)), reqin.Min(1), reqin.Max(500))))
	return s.route(writing(param, body), func(c *call) error {
		order := texts(c.body.List("order"))
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			if err := inStore(ctx, tx, own, missing, c.id); err != nil {
				return err
			}
			current, err := scan(ctx, tx, func(id *string) []any { return []any{id} }, children, c.id)
			if err != nil {
				return err
			}
			slices.Sort(current)
			if !slices.Equal(current, slices.Sorted(slices.Values(order))) {
				return refuse(http.StatusBadRequest, refusal)
			}
			for i, id := range order {
				if _, err := tx.Exec(ctx, renumber, id, i); err != nil {
					return err
				}
			}
			return changed(ctx, tx, c.id)
		}); err != nil {
			return err
		}
		return c.ok(done)
	})
}

// ReorderOptionGroups is PUT /v1/admin/products/{id}/option-groups/reorder.
func (s *Service) ReorderOptionGroups() Handler {
	return s.reorder("id", ownProducts, noProduct, "select id::text from product_option_group where product_id = $1", "update product_option_group set position = $2 where id = $1",
		"order must be a permutation of the product's current option groups", s.productChanged)
}

// ReorderOptions is PUT /v1/admin/option-groups/{groupId}/options/reorder.
func (s *Service) ReorderOptions() Handler {
	return s.reorder("groupId", ownGroups, noGroup, "select id::text from product_option where group_id = $1", "update product_option set position = $2 where id = $1",
		"order must be a permutation of the group's current option values", s.groupChanged)
}

// SetVariantOptions is PUT /v1/admin/variants/{id}/options. It replaces the whole set; with expectedOptionIds only while the variant
// still has those.
func (s *Service) SetVariantOptions() Handler {
	return s.route(writing("id", reqin.Shape(field("optionIds", reqin.Array(reqin.String(reqin.Max(64)), reqin.Max(200))),
		field("expectedOptionIds", reqin.Optional(reqin.Array(reqin.String(reqin.Max(64)), reqin.Max(200)))))), func(c *call) error {
		var options []string
		for _, id := range texts(c.body.List("optionIds")) {
			if !slices.Contains(options, id) {
				options = append(options, id)
			}
		}
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			if err := inStore(ctx, tx, ownVariants, noVariant, c.id); err != nil {
				return err
			}
			if err := inStore(ctx, tx, ownOptions, "option not found", options...); err != nil {
				return err
			}
			if c.body.Has("expectedOptionIds") {
				if err := unchangedOptions(ctx, tx, c.id, texts(c.body.List("expectedOptionIds"))); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, "delete from variant_option where variant_id = $1", c.id); err != nil {
				return err
			}
			for _, id := range options {
				if _, err := tx.Exec(ctx, "insert into variant_option (store_id, variant_id, option_id) values ($1, $2, $3)", tx.StoreID(), c.id, id); err != nil {
					return err
				}
			}
			return s.variantChanged(ctx, tx, c.id)
		}); err != nil {
			return err
		}
		return c.ok(obj{kv("id", c.id)})
	})
}

// unchangedOptions refuses a write over values somebody else chose meanwhile. The variant stays locked until the write is done.
func unchangedOptions(ctx context.Context, tx *tenancy.Tx, variant string, expected []string) error {
	if _, err := tx.Exec(ctx, "select 1 from product_variant where id = $1 for update", variant); err != nil {
		return err
	}
	has, err := scan(ctx, tx, func(id *string) []any { return []any{id} }, "select option_id::text from variant_option where variant_id = $1 order by 1", variant)
	if err != nil {
		return err
	}
	if want := slices.Compact(slices.Sorted(slices.Values(expected))); !slices.Equal(has, want) {
		return coded(http.StatusConflict, "OPTIONS_CHANGED", "expectedOptionIds", "the options of this variant were changed meanwhile; they are shown again as they are now")
	}
	return nil
}
