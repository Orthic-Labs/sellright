package marketing

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const noDiscount = "discount not found"

// used is how often a discount counts as used: a cancelled order gives its use back. promotion.used_count itself only grows.
const used = `greatest(0, p.used_count - (select count(*) from promotion_usage u join "order" o on o.id = u.order_id where u.promotion_id = p.id and o.state = 'Cancelled'))::int`

type discount struct {
	id, kind               string
	code, group, affiliate *string
	value, used, priority  int64
	freeShipping, enabled  bool
	limit, perCustomer     *int64
	conditions             *string
	starts, ends           *time.Time
}

func (d *discount) fields() []any {
	return []any{&d.id, &d.code, &d.kind, &d.value, &d.freeShipping, &d.enabled, &d.used, &d.limit, &d.perCustomer, &d.starts, &d.ends, &d.priority, &d.group, &d.affiliate, &d.conditions}
}

const readDiscounts = "select p.id::text, p.code, p.type::text, p.value, p.free_shipping, p.enabled, " + used + `, p.usage_limit, p.per_customer_usage_limit, p.starts_at, p.ends_at,
	p.priority, p.exclusion_group, p.affiliate_email, p.conditions::text from promotion p`

// Discounts is GET /v1/admin/discounts.
func (s *Service) Discounts() adminreq.Handler {
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		var rows []discount
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			rows, err = adminreq.Scan(ctx, tx, (*discount).fields, readDiscounts+" order by p.enabled desc, p.code, p.id")
			return err
		}); err != nil {
			return err
		}
		items := make([]obj, len(rows))
		for i, d := range rows {
			items[i] = obj{kv("id", d.id), kv("code", d.code), kv("type", d.kind), kv("value", d.value), kv("freeShipping", d.freeShipping), kv("enabled", d.enabled), kv("usedCount", d.used),
				kv("usageLimit", d.limit), kv("perCustomerUsageLimit", d.perCustomer), kv("startsAt", jsval.ISOOrNil(d.starts)), kv("endsAt", jsval.ISOOrNil(d.ends))}
		}
		return c.OK(obj{kv("items", items)})
	})
}

func discountFields() []reqin.Field {
	null := reqin.Nullish
	return []reqin.Field{field("code", null(adminreq.Text(1, 100))), field("type", reqin.Enum("percentage", "fixed", "free_shipping")), field("value", whole()), field("freeShipping", reqin.Bool()),
		field("conditions", null(reqin.Array(reqin.Any(), reqin.Max(100)))), field("usageLimit", null(whole())), field("perCustomerUsageLimit", null(whole())), field("priority", reqin.Optional(whole())),
		field("exclusionGroup", null(reqin.String(reqin.Max(100)))), field("startsAt", null(reqin.String(reqin.Max(64)))), field("endsAt", null(reqin.String(reqin.Max(64)))),
		field("enabled", reqin.Bool()), field("affiliateEmail", null(reqin.String(reqin.Email(), reqin.Max(320))))}
}

// A percentage above 100 would take more off an order than it costs.
func percent(kind string, value int64) bool {
	return kind != "percentage" || value >= 0 && value <= 100
}

func discountColumns() []adminreq.Column {
	return []adminreq.Column{{Field: "code", Name: "code"}, {Field: "type", Name: "type", Cast: "::text::promotion_type"}, {Field: "value", Name: "value"}, {Field: "freeShipping", Name: "free_shipping"},
		{Field: "conditions", Name: "conditions", Cast: adminreq.JSONB}, {Field: "usageLimit", Name: "usage_limit"}, {Field: "perCustomerUsageLimit", Name: "per_customer_usage_limit"},
		{Field: "priority", Name: "priority"}, {Field: "exclusionGroup", Name: "exclusion_group"}, {Field: "enabled", Name: "enabled"}, {Field: "affiliateEmail", Name: "affiliate_email"}}
}

func writing(param string, body reqin.Type) adminreq.Input {
	return adminreq.Input{Param: param, Body: body, May: []adminreq.May{adminreq.Write}}
}

// CreateDiscount is POST /v1/admin/discounts. Without a code the discount applies by itself.
func (s *Service) CreateDiscount() adminreq.Handler {
	fields := discountFields()
	for i, f := range fields {
		switch f.Name {
		case "value":
			fields[i].Type = reqin.Default(f.Type, int64(0))
		case "freeShipping":
			fields[i].Type = reqin.Default(f.Type, false)
		case "enabled":
			fields[i].Type = reqin.Default(f.Type, true)
		}
	}
	body := reqin.Shape(fields...).With(reqin.Refine(func(v any) bool {
		o, _ := v.(*reqin.Object)
		return percent(o.Text("type"), o.Int("value"))
	}, "percentage promotion value must be between 0 and 100", "value"))
	return s.desk.Route(writing("", body), func(c *call) error {
		b := c.Body
		starts, err := day(b, "startsAt")
		if err != nil {
			return err
		}
		ends, err := day(b, "endsAt")
		if err != nil {
			return err
		}
		conditions, err := adminreq.JSONOrNil(b.Value("conditions"))
		if err != nil {
			return err
		}
		var id string
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			if code := b.Text("code"); code != "" {
				taken, err := adminreq.Exists(ctx, tx, "select 1 from promotion where code = $1 limit 1", code)
				if err != nil {
					return err
				}
				if taken {
					return refuse(http.StatusConflict, "discount code already exists: "+code)
				}
			}
			if err := tx.QueryRow(ctx, `insert into promotion (store_id, code, type, value, free_shipping, conditions, usage_limit, per_customer_usage_limit, priority, exclusion_group, starts_at, ends_at,
				enabled, affiliate_email) values ($1, $2, $3::text::promotion_type, $4, $5, $6::text::jsonb, $7, $8, $9, $10, $11, $12, $13, $14) returning id::text`, tx.StoreID(), b.Ptr("code"),
				b.Text("type"), b.Int("value"), b.Flag("freeShipping"), conditions, b.Value("usageLimit"), b.Value("perCustomerUsageLimit"), b.Int("priority"), b.Ptr("exclusionGroup"), starts, ends,
				b.Flag("enabled"), b.Ptr("affiliateEmail")).Scan(&id); err != nil {
				return err
			}
			audit := obj{}
			if b.Has("code") {
				audit.Add("code", b.Value("code"))
			}
			if err := c.Audit(ctx, tx, "promotion", id, "create", audit); err != nil {
				return err
			}
			_, err := s.Affiliates.SyncPromotion(ctx, tx, id, c.Admin.Email)
			return err
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("id", id)})
	})
}

// Discount is GET /v1/admin/discounts/{id}: every field the editor sends back, and the last orders that used it.
func (s *Service) Discount() adminreq.Handler {
	type use struct {
		OrderCode string  `json:"orderCode"`
		Email     *string `json:"email"`
		At        string  `json:"at"`
		at        time.Time
	}
	return s.desk.Route(adminreq.Input{Param: "id"}, func(c *call) error {
		var d discount
		var uses []use
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			err := tx.QueryRow(ctx, readDiscounts+" where p.id = $1", c.ID).Scan(d.fields()...)
			if err != nil {
				return found(err, noDiscount)
			}
			uses, err = adminreq.Scan(ctx, tx, func(u *use) []any { return []any{&u.OrderCode, &u.Email, &u.at} }, `select o.code, k.email, u.created_at from promotion_usage u join "order" o on o.id = u.order_id
				left join customer k on k.id = u.customer_id where u.promotion_id = $1 order by u.created_at desc, u.id desc limit 50`, c.ID)
			return err
		}); err != nil {
			return err
		}
		for i := range uses {
			uses[i].At = jsval.ISO(uses[i].at)
		}
		conditions, err := jsval.Canonical(d.conditions)
		if err != nil {
			return err
		}
		return c.OK(obj{kv("id", d.id), kv("code", d.code), kv("type", d.kind), kv("value", d.value), kv("freeShipping", d.freeShipping), kv("conditions", conditions), kv("enabled", d.enabled),
			kv("usedCount", d.used), kv("usageLimit", d.limit), kv("perCustomerUsageLimit", d.perCustomer), kv("priority", d.priority), kv("exclusionGroup", d.group), kv("affiliateEmail", d.affiliate),
			kv("startsAt", jsval.ISOOrNil(d.starts)), kv("endsAt", jsval.ISOOrNil(d.ends)), kv("usage", uses)})
	})
}

// EditDiscount is PATCH /v1/admin/discounts/{id}. Only sent fields change.
func (s *Service) EditDiscount() adminreq.Handler {
	return s.desk.Route(writing("id", reqin.Shape(discountFields()...).Partial()), func(c *call) error {
		b := c.Body
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			var kind string
			var value int64
			if err := tx.QueryRow(ctx, "select type::text, value from promotion where id = $1 for update", c.ID).Scan(&kind, &value); err != nil {
				return found(err, noDiscount)
			}
			if b.Has("type") {
				kind = b.Text("type")
			}
			if b.Has("value") {
				value = b.Int("value")
			}
			if !percent(kind, value) {
				return refuse(http.StatusBadRequest, "percentage discount value must be between 0 and 100")
			}
			sets, args, err := adminreq.Changes(b, discountColumns(), []any{c.ID})
			if err != nil {
				return err
			}
			for name, column := range map[string]string{"startsAt": "starts_at", "endsAt": "ends_at"} {
				if !b.Has(name) {
					continue
				}
				at, err := day(b, name)
				if err != nil {
					return err
				}
				args = append(args, at)
				sets = append(sets, column+" = $"+jsval.Number(float64(len(args))))
			}
			if len(sets) > 0 {
				if _, err := tx.Exec(ctx, "update promotion set "+strings.Join(sets, ", ")+" where id = $1", args...); err != nil {
					return err
				}
			}
			_, err = s.Affiliates.SyncPromotion(ctx, tx, c.ID, c.Admin.Email)
			return err
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("id", c.ID)})
	})
}

// DeleteDiscount is DELETE /v1/admin/discounts/{id}. One that was used, or that belongs to an affiliate or to account credit, is
// part of the books and can only be switched off.
func (s *Service) DeleteDiscount() adminreq.Handler {
	return s.desk.Route(writing("id", nil), func(c *call) error {
		kept := refuse(http.StatusConflict, "discount has been used — disable it instead of deleting")
		err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			var count int64
			if err := tx.QueryRow(ctx, "select used_count from promotion where id = $1 for update", c.ID).Scan(&count); err != nil {
				return found(err, noDiscount)
			}
			if count > 0 {
				return kept
			}
			_, err := tx.Exec(ctx, "delete from promotion where id = $1", c.ID)
			return err
		})
		if tenancy.SQLState(err) == "23503" { // foreign_key_violation
			return kept
		}
		if err != nil {
			return err
		}
		return c.OK(obj{kv("id", c.ID)})
	})
}
