package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// notHidden leaves out an empty collection, such as a gallery, inside one that is not published. One with products is a
// page of the shop wherever it stands.
const notHidden = `(collection.rules is not null or exists (select 1 from collection_product cp where cp.collection_id = collection.id) or not exists (
	with recursive above as (select c.id, c.parent_id, c.published from collection c where c.id = collection.parent_id
		union select c.id, c.parent_id, c.published from above join collection c on c.id = above.parent_id) select 1 from above where not published))`

// Collections is GET /v1/shop/catalog/collections. products counts stored memberships only, as in the source.
func (s *Service) Collections(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	type item struct {
		Slug     string `json:"slug"`
		Name     string `json:"name"`
		Products int64  `json:"products"`
	}
	out := struct {
		Items []item `json:"items"`
	}{[]item{}}
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, `select slug, name, (select count(*) from collection_product cp join product on product.id = cp.product_id
			where cp.collection_id = collection.id and `+active+`) from collection where published = true and `+notHidden+` order by name, id limit 500`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var i item
			if err := rows.Scan(&i.Slug, &i.Name, &i.Products); err != nil {
				return err
			}
			out.Items = append(out.Items, i)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

type collectionProduct struct {
	Slug           string          `json:"slug"`
	Name           string          `json:"name"`
	MinPrice       *int64          `json:"minPrice"`
	PricingVariant json.RawMessage `json:"pricingVariant"`
	InStock        bool            `json:"inStock"`
	Image          *string         `json:"image"`
}

type collectionPage struct {
	Slug           string              `json:"slug"`
	Name           string              `json:"name"`
	Description    *string             `json:"description"`
	SEOTitle       *string             `json:"seoTitle"`
	SEODescription *string             `json:"seoDescription"`
	Products       []collectionProduct `json:"products"`
	Total          int64               `json:"total"`
	Page           int64               `json:"page"`
	PageSize       int64               `json:"pageSize"`
}

// Collection is GET /v1/shop/collections/{slug}: a page of a published collection, stored or rule-based.
func (s *Service) Collection(w http.ResponseWriter, r *http.Request) error {
	q, c := shopreq.ReadQuery(r), &shopreq.Checker{}
	page := c.IntegerOr(q, "page", 1, 1, shopreq.NoLimit)
	size := c.IntegerOr(q, "pageSize", 24, 1, 100)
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
	out := collectionPage{Products: []collectionProduct{}, Page: page, PageSize: size}
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		var id string
		var published bool
		var rules *string
		err := tx.QueryRow(ctx, `select id::text, slug, name, description, seo_title, seo_description, published and `+notHidden+`, rules::text from collection where slug = $1 limit 1`, slug).
			Scan(&id, &out.Slug, &out.Name, &out.Description, &out.SEOTitle, &out.SEODescription, &published, &rules)
		if tenancy.NoRows(err) || err == nil && !published {
			return errCollection
		}
		if err != nil {
			return err
		}
		var raw json.RawMessage
		if rules != nil {
			raw = json.RawMessage(*rules)
		}
		from, where, order := "product", "", "product.name, product.id"
		args := []any{string(money.VariantPriceRuleFromConfig(st.Config))}
		matched, err := compileRules(raw, &args)
		if err != nil {
			return err
		}
		if matched != "" {
			where = active + " and " + matched
		} else {
			args = append(args, id)
			from, order = "collection_product cp join product on product.id = cp.product_id", "cp.position, "+order
			where = "cp.collection_id = $2 and " + active
		}
		if err := tx.QueryRow(ctx, "select count(*) from "+from+" where $1::text is not null and "+where, args...).Scan(&out.Total); err != nil {
			return err
		}
		n := len(args)
		rows, err := tx.Query(ctx, fmt.Sprintf(`select product.slug, product.name, %s, %s, %s, (select a.path from asset a where a.id = product.featured_asset_id)
			from %s where %s order by %s limit $%d offset $%d`, minimumPrice, listingVariant, inStock, from, where, order, n+1, n+2), append(args, size, (page-1)*size)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p collectionProduct
			var variant *string
			if err := rows.Scan(&p.Slug, &p.Name, &p.MinPrice, &variant, &p.InStock, &p.Image); err != nil {
				return err
			}
			p.PricingVariant = rawOrNull(variant)
			out.Products = append(out.Products, p)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

var errRule = errors.New("collection rule cannot be read")

// compileRules turns a smart collection's rules into a condition over product and appends its parameters to args. "" means
// the collection is not rule-based. A combination that makes no sense, such as a price that contains text, matches nothing,
// never everything.
func compileRules(raw json.RawMessage, args *[]any) (string, error) {
	rules := jsval.Parse(raw)
	match, _ := jsval.Text(jsval.Get(rules, "match"))
	conditions, _ := jsval.Get(rules, "conditions").([]any)
	if match != "all" && match != "any" || len(conditions) == 0 {
		return "", nil
	}
	bind := func(v string) string {
		*args = append(*args, v)
		return "$" + strconv.Itoa(len(*args))
	}
	parts := make([]string, len(conditions))
	for i, c := range conditions {
		if c == nil {
			return "", errRule
		}
		part, err := compileCondition(c, bind)
		if err != nil {
			return "", err
		}
		parts[i] = part
	}
	if match == "all" {
		return "(" + strings.Join(parts, " and ") + ")", nil
	}
	return "(" + strings.Join(parts, " or ") + ")", nil
}

func compileCondition(c any, bind func(string) string) (string, error) {
	field, _ := jsval.Text(jsval.Get(c, "field"))
	op, _ := jsval.Text(jsval.Get(c, "op"))
	value := jsval.Get(c, "value")
	if field == "price" {
		sign := map[string]string{"gt": ">", "lt": "<", "equals": "="}[op]
		target, ok := priceTarget(value)
		if !ok || sign == "" {
			return "false", nil
		}
		// Bound as text, so that the server reads it as an integer or refuses it: 19.99 is an invalid amount of cents.
		return "(select min(pv.price) from product_variant pv where pv.product_id = product.id and pv.deleted_at is null) " + sign + " " + bind(jsval.Number(target)), nil
	}
	text, ok := jsval.Text(value)
	if !ok {
		return "", errRule
	}
	text = trimLower(text)
	like := map[string]string{"contains": "%" + escapeLike(text) + "%", "starts_with": escapeLike(text) + "%"}
	compare := func(column string) string {
		if op == "equals" {
			return "lower(trim(" + column + ")) = " + bind(text)
		}
		if pattern, ok := like[op]; ok {
			return "lower(trim(" + column + ")) like " + bind(pattern)
		}
		return "false"
	}
	switch field {
	case "tag":
		return "exists (select 1 from unnest(coalesce(product.tags, array[]::text[])) t where " + compare("t") + ")", nil
	case "title":
		return compare("product.name"), nil
	case "vendor":
		return compare("coalesce(product.vendor, '')"), nil
	case "productType":
		return compare("coalesce(product.product_type, '')"), nil
	}
	return "", errRule
}

// priceTarget is Number(value) for what a rule can hold; ok is false for NaN.
func priceTarget(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case string:
		return jsnum.Number(x)
	}
	return 0, false
}

// SlugsForProducts lists the published collection pages that can show any of the products, sorted: those that store them,
// and every rule-based one, because an edit may have moved a product into or out of it.
func SlugsForProducts(ctx context.Context, tx *tenancy.Tx, productIDs []string) ([]string, error) {
	if len(productIDs) == 0 {
		return nil, nil
	}
	return paths(ctx, tx, `select slug from (select c.slug from collection_product cp join collection c on c.id = cp.collection_id
			where cp.store_id = $1 and cp.product_id = any($2::text[]::uuid[]) and c.store_id = $1 and c.published = true
		union select slug from collection where store_id = $1 and rules is not null and published = true) s order by slug collate "C"`, tx.StoreID(), productIDs)
}
