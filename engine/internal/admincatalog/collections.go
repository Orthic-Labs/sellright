package admincatalog

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	noCollection = "collection not found"
	noMember     = "collection or product not found"
)

// Collections is GET /v1/admin/collections. products counts stored memberships: a rule-based collection shows 0.
func (s *Service) Collections() Handler {
	type row struct {
		ID       string  `json:"id"`
		Slug     string  `json:"slug"`
		Name     string  `json:"name"`
		ParentID *string `json:"parentId"`
		Products int64   `json:"products"`
		Position *int64  `json:"position,omitempty"` // among those with the same parent; none: after them, by name
	}
	return s.route(input{}, func(c *call) error {
		var items []row
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			items, err = scan(ctx, tx, func(r *row) []any { return []any{&r.ID, &r.Slug, &r.Name, &r.ParentID, &r.Products, &r.Position} },
				"select id::text, slug, name, parent_id::text, (select count(*) from collection_product cp where cp.collection_id = collection.id)::int, position from collection order by name, id")
			return err
		}); err != nil {
			return err
		}
		return c.ok(obj{kv("items", items)})
	})
}

type member struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	Position int64  `json:"position"`
}

// Collection is GET /v1/admin/collections/{id}. The products of a rule-based one are those its rules match now.
func (s *Service) Collection() Handler {
	return s.route(input{param: "id"}, func(c *call) error {
		var out struct {
			slug, name                       string
			description, parent, title, meta *string
			rules                            *string
			published                        bool
			key                              *string
		}
		products, smart := []member{}, false
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			err := tx.QueryRow(ctx, "select id::text, slug, name, description, parent_id::text, rules::text, published, seo_title, seo_description, case when $2 then share_key end from collection where id = $1", c.id, auth.RequireWrite(c.st) == nil).
				Scan(&c.id, &out.slug, &out.name, &out.description, &out.parent, &out.rules, &out.published, &out.title, &out.meta, &out.key)
			if tenancy.NoRows(err) {
				return errMissing
			}
			if err != nil {
				return err
			}
			if out.rules != nil {
				rules := jsval.Parse([]byte(*out.rules))
				if smart = jsval.Truthy(rules); smart {
					products, err = matching(ctx, tx, rules)
					return err
				}
			}
			products, err = scan(ctx, tx, func(m *member) []any { return []any{&m.ID, &m.Name, &m.Status, &m.Position} }, `select p.id::text, p.name, p.status::text, cp.position
				from collection_product cp join product p on p.id = cp.product_id where cp.collection_id = $1 and p.deleted_at is null order by cp.position, p.name, p.id`, c.id)
			return err
		}); err != nil {
			return found(err, noCollection)
		}
		rules, err := jsval.Canonical(out.rules)
		if err != nil {
			return err
		}
		answer := obj{kv("id", c.id), kv("slug", out.slug), kv("name", out.name), kv("description", out.description), kv("parentId", out.parent), kv("rules", rules), kv("published", out.published),
			kv("seoTitle", out.title), kv("seoDescription", out.meta), kv("smart", smart), kv("products", products)}
		if out.key != nil { // never for who may only read
			answer = append(answer, kv("shareKey", *out.key))
		}
		return c.ok(answer)
	})
}

var errRule = errors.New("a collection rule cannot be read")

type candidate struct {
	member
	vendor, kind *string
	tags         []string
	price        *int64
}

// matching evaluates the rules here instead of in SQL, like the source: the shop's SQL form treats a few odd rules in its own
// way, and this page must keep answering what it answered.
func matching(ctx context.Context, tx *tenancy.Tx, rules any) ([]member, error) {
	match, _ := jsval.Text(jsval.Get(rules, "match"))
	conditions, _ := jsval.Get(rules, "conditions").([]any)
	if match != "all" && match != "any" || len(conditions) == 0 {
		return []member{}, nil
	}
	rows, err := scan(ctx, tx, func(p *candidate) []any {
		return []any{&p.ID, &p.Name, &p.Status, &p.vendor, &p.kind, &p.tags, &p.price}
	},
		`select id::text, name, status::text, vendor, product_type, tags, (select min(price) from product_variant pv where pv.product_id = product.id and pv.deleted_at is null) from product where deleted_at is null order by name, id`)
	if err != nil {
		return nil, err
	}
	out := []member{}
	for i := range rows {
		for n, condition := range conditions {
			ok, err := rows[i].matches(condition)
			if err != nil {
				return nil, err
			}
			if ok == (match == "any") || n == len(conditions)-1 { // the answer is settled
				if ok {
					out = append(out, rows[i].member)
				}
				break
			}
		}
	}
	return out, nil
}

func fold(s string) string { return jsnum.Lower(jsnum.Trim(s)) }

func (p *candidate) matches(condition any) (bool, error) {
	if condition == nil {
		return false, errRule
	}
	op, _ := jsval.Text(jsval.Get(condition, "op"))
	name, _ := jsval.Text(jsval.Get(condition, "field"))
	value := jsval.Get(condition, "value")
	raw, ok := jsval.Text(value)
	if !ok && value != nil {
		return false, errRule
	}
	want := fold(raw)
	if name == "price" {
		fields, _ := condition.(map[string]any)
		_, sent := fields["value"] // null counts as 0, a missing value matches nothing
		target, ok := jsnum.Number(raw)
		if !sent || !ok || p.price == nil {
			return false, nil
		}
		have := float64(*p.price)
		return op == "gt" && have > target || op == "lt" && have < target || op == "equals" && have == target, nil
	}
	holds := func(have string) bool {
		have = fold(have)
		switch op {
		case "equals":
			return have == want
		case "contains":
			return strings.Contains(have, want)
		case "starts_with":
			return strings.HasPrefix(have, want)
		}
		return false
	}
	have := p.kind
	switch name {
	case "tag":
		return slices.ContainsFunc(p.tags, holds), nil
	case "title":
		have = &p.Name
	case "vendor":
		have = p.vendor
	}
	if have == nil {
		return holds(""), nil
	}
	return holds(*have), nil
}

// CreateCollection is POST /v1/admin/collections.
func (s *Service) CreateCollection() Handler {
	body := reqin.Shape(field("name", reqin.String(reqin.Min(1))), field("slug", anyText), field("description", anyText), field("parentId", nullText), field("rules", reqin.Any()),
		field("published", reqin.Optional(reqin.Bool())), field("seoTitle", anyText), field("seoDescription", anyText))
	return s.route(writing("", body), func(c *call) error {
		rules, err := jsonOrNil(c.body.Value("rules"))
		if err != nil {
			return err
		}
		var id, slug string
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			if parent := c.body.Ptr("parentId"); parent != nil {
				if err := inStore(ctx, tx, ownCollections, noParent, *parent); err != nil {
					return err
				}
			}
			if slug, err = newSlug(ctx, tx, "select 1 from collection where slug = $1 limit 1", c.body); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `insert into collection (store_id, name, slug, description, parent_id, rules, published, seo_title, seo_description)
				values ($1, $2, $3, $4, $5, $6::text::jsonb, $7, $8, $9) returning id::text`, tx.StoreID(), c.body.Text("name"), slug, c.body.Ptr("description"), c.body.Ptr("parentId"), rules,
				!c.body.Has("published") || c.body.Flag("published"), c.body.Ptr("seoTitle"), c.body.Ptr("seoDescription")).Scan(&id); err != nil {
				return err
			}
			if err := c.audit(ctx, tx, "collection", id, "create", obj{kv("name", c.body.Text("name"))}); err != nil {
				return err
			}
			s.Cache.QueueCollections(ctx, tx, c.st.Slug, slug)
			return nil
		}); err != nil {
			return err
		}
		return c.ok(obj{kv("id", id), kv("slug", slug)})
	})
}

// changeCollection runs an edit of an existing collection and queues the purge of its page in the same transaction.
func (s *Service) changeCollection(c *call, edit func(ctx context.Context, tx *tenancy.Tx) error) error {
	return s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
		var slug string
		err := tx.QueryRow(ctx, "select slug from collection where id = $1", c.id).Scan(&slug)
		if tenancy.NoRows(err) {
			return errMissing
		}
		if err != nil {
			return err
		}
		before, err := galleryPages(ctx, tx, c.id)
		if err != nil {
			return err
		}
		if err := edit(ctx, tx); err != nil {
			return err
		}
		after, err := galleryPages(ctx, tx, c.id)
		if err != nil {
			return err
		}
		s.Cache.QueueCollections(ctx, tx, c.st.Slug, slug)
		s.Cache.QueueGalleries(ctx, tx, c.st.Slug, append(before, after...)...)
		return nil
	})
}

// galleryPages are the galleries whose page can show the collection: those around it, which show its cover and count, itself, and
// those inside it, which show its name and are hidden with it. None when there is no picture in it.
func galleryPages(ctx context.Context, tx *tenancy.Tx, id string) ([]string, error) {
	return scan(ctx, tx, func(s *string) []any { return []any{s} }, `with recursive up as (select id, slug, parent_id from collection where id = $1 and store_id = $2
			union select c.id, c.slug, c.parent_id from up join collection c on c.id = up.parent_id where c.store_id = $2),
		down as (select id, slug from collection where id = $1 and store_id = $2
			union select c.id, c.slug from down join collection c on c.parent_id = down.id where c.store_id = $2)
		select slug from (select slug from up union select slug from down) s where exists (select 1 from down join collection_asset ca on ca.collection_id = down.id) order by slug`, id, tx.StoreID())
}

var collectionColumns = []column{{"name", "name", ""}, {"description", "description", ""}, {"parentId", "parent_id", ""}, {"rules", "rules", "::text::jsonb"}, {"published", "published", ""},
	{"seoTitle", "seo_title", ""}, {"seoDescription", "seo_description", ""}, {"imageAssetId", "image_asset_id", ""}}

// maxOrdered bounds one request to order collections.
const maxOrdered = 2000

const noParent = "parent collection not found"

// newParent checks that a collection can move under another: it must be in the store and not inside the one that moves. Moves in
// one store wait for each other, because two at once could close a loop that neither sees.
func newParent(ctx context.Context, tx *tenancy.Tx, id, parent string) error {
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, 0))", "collection-parent:"+tx.StoreID()); err != nil {
		return err
	}
	if err := inStore(ctx, tx, ownCollections, noParent, parent); err != nil {
		return err
	}
	// union drops rows already seen, so a loop stored earlier ends the walk instead of running forever.
	inside, err := exists(ctx, tx, `with recursive up as (select id, parent_id from collection where id = $1 and store_id = $3
			union select c.id, c.parent_id from collection c join up on c.id = up.parent_id where c.store_id = $3)
		select 1 from up where id = $2 limit 1`, parent, id, tx.StoreID())
	if err != nil || !inside {
		return err
	}
	return refuse(http.StatusBadRequest, "a collection cannot be inside itself")
}

// collectionUnchanged compares what the editor loaded with the collection, and locks it until the save.
func collectionUnchanged(ctx context.Context, tx *tenancy.Tx, c *call) error {
	var name string
	var description, parent, title, meta *string
	var published bool
	if err := tx.QueryRow(ctx, "select name, description, parent_id::text, published, seo_title, seo_description from collection where id = $1 for update", c.id).
		Scan(&name, &description, &parent, &published, &title, &meta); err != nil {
		return err
	}
	return adminreq.Unchanged(c.body.Value("expected"), obj{kv("name", name), kv("description", description), kv("parentId", parent), kv("published", published), kv("seoTitle", title), kv("seoDescription", meta)})
}

// UpdateCollection is PATCH /v1/admin/collections/{id}. An empty update changes and purges nothing. The source writes no audit
// row.
func (s *Service) UpdateCollection() Handler {
	body := reqin.Shape(field("name", anyText), field("description", nullText), field("parentId", nullText), field("rules", reqin.Any()), field("published", reqin.Optional(reqin.Bool())),
		field("seoTitle", nullText), field("seoDescription", nullText), field("imageAssetId", nullText), field("expected", reqin.Any()))
	return s.route(writing("id", body), func(c *call) error {
		if len(without(c.body, "expected")) == 0 {
			if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
				return requireRow(ctx, tx, "select 1 from collection where id = $1", c.id)
			}); err != nil {
				return found(err, noCollection)
			}
			return c.ok(obj{kv("id", c.id)})
		}
		if err := s.changeCollection(c, func(ctx context.Context, tx *tenancy.Tx) error {
			if err := collectionUnchanged(ctx, tx, c); err != nil {
				return err
			}
			if parent := c.body.Ptr("parentId"); parent != nil {
				if err := newParent(ctx, tx, c.id, *parent); err != nil {
					return err
				}
			}
			if asset := c.body.Ptr("imageAssetId"); asset != nil {
				if err := inStore(ctx, tx, ownAssets, "asset not found", *asset); err != nil {
					return err
				}
			}
			sets, args, err := changes(c.body, collectionColumns, []any{c.id})
			if err != nil {
				return err
			}
			if c.body.Has("parentId") { // its place was among the others of the old parent
				args = append(args, c.body.Ptr("parentId"))
				sets = append(sets, "position = case when parent_id is not distinct from $"+strconv.Itoa(len(args))+"::text::uuid then position end")
			}
			_, err = tx.Exec(ctx, "update collection set "+strings.Join(sets, ", ")+" where id = $1", args...)
			return err
		}); err != nil {
			return found(err, noCollection)
		}
		return c.ok(obj{kv("id", c.id)})
	})
}

// OrderCollections is PUT /v1/admin/collections/reorder. The list must name each collection of one parent, or of the top, once.
func (s *Service) OrderCollections() Handler {
	body := reqin.Shape(field("collectionIds", reqin.Array(reqin.String(reqin.GUID()), reqin.Min(1), reqin.Max(maxOrdered))))
	return s.route(writing("", body), func(c *call) error {
		order := texts(c.body.List("collectionIds"))
		for i := range order {
			order[i] = strings.ToLower(order[i])
		}
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			// Locked, so that two orders sent at once do not mix.
			current, err := scan(ctx, tx, func(id *string) []any { return []any{id} }, `select id::text from collection where store_id = $2
				and parent_id is not distinct from (select parent_id from collection where id = $1 and store_id = $2) order by id for update`, order[0], tx.StoreID())
			if err != nil {
				return err
			}
			slices.Sort(current)
			if !slices.Equal(current, slices.Sorted(slices.Values(order))) {
				return refuse(http.StatusBadRequest, "collectionIds must name every collection of one parent once")
			}
			if _, err := tx.Exec(ctx, `update collection c set position = u.at - 1 from unnest($1::text[]::uuid[]) with ordinality u(id, at)
				where c.id = u.id and c.store_id = $2`, order, tx.StoreID()); err != nil {
				return err
			}
			// The pages around them show the order, and the first picture inside as their cover.
			around, err := scan(ctx, tx, func(s *string) []any { return []any{s} }, `with recursive up as (select id, slug, parent_id from collection where id = $1 and store_id = $2
				union select p.id, p.slug, p.parent_id from up join collection p on p.id = up.parent_id where p.store_id = $2) select slug from up order by slug`, order[0], tx.StoreID())
			if err != nil {
				return err
			}
			s.Cache.QueueGalleries(ctx, tx, c.st.Slug, around...)
			return nil
		}); err != nil {
			return err
		}
		return c.ok(done)
	})
}

// DeleteCollection is DELETE /v1/admin/collections/{id}.
func (s *Service) DeleteCollection() Handler {
	return s.route(writing("id", nil), func(c *call) error {
		if err := s.changeCollection(c, func(ctx context.Context, tx *tenancy.Tx) error {
			for _, sql := range []string{"delete from collection_product where collection_id = $1", "delete from collection where id = $1"} {
				if _, err := tx.Exec(ctx, sql, c.id); err != nil {
					return err
				}
			}
			return c.audit(ctx, tx, "collection", c.id, "delete", nil)
		}); err != nil {
			return found(err, noCollection)
		}
		return c.ok(obj{kv("id", c.id)})
	})
}

// AddToCollection is POST /v1/admin/collections/{id}/products.
func (s *Service) AddToCollection() Handler {
	return s.route(writing("id", reqin.Shape(field("productId", reqin.String()))), func(c *call) error {
		product := c.body.Text("productId")
		if err := s.changeCollection(c, func(ctx context.Context, tx *tenancy.Tx) error {
			if err := requireRow(ctx, tx, "select 1 from product where id = $1 limit 1", product); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "insert into collection_product (store_id, collection_id, product_id) values ($1, $2, $3) on conflict do nothing", tx.StoreID(), c.id, product)
			return err
		}); err != nil {
			if errors.Is(err, errMissing) && !idShape.MatchString(product) {
				return httpx.NewError(http.StatusNotFound, "NOT_FOUND", "not found") // what a malformed id gets everywhere
			}
			return found(err, noMember)
		}
		return c.ok(done)
	})
}

// idShape is what the database reads as a uuid, in the forms a client sends.
var idShape = regexp.MustCompile(`(?i)^[0-9a-f]{8}(-?[0-9a-f]{4}){3}-?[0-9a-f]{12}$`)

// RemoveFromCollection is DELETE /v1/admin/collections/{id}/products/{productId}.
func (s *Service) RemoveFromCollection() Handler {
	return s.route(writing("id", nil), func(c *call) error {
		product, err := reqin.Param(c.Request, "productId", reqin.String())
		if err != nil {
			return err
		}
		if err := s.changeCollection(c, func(ctx context.Context, tx *tenancy.Tx) error {
			if err := inStore(ctx, tx, ownProducts, noMember, product); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "delete from collection_product where collection_id = $1 and product_id = $2", c.id, product)
			return err
		}); err != nil {
			return found(err, noMember)
		}
		return c.ok(done)
	})
}
