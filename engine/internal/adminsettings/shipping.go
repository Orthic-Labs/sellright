package adminsettings

import (
	"context"
	"net/http"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type method struct {
	id, store, code, name, calculator string
	enabled                           bool
}

func (m *method) fields() []any {
	return []any{&m.id, &m.store, &m.code, &m.name, &m.calculator, &m.enabled}
}

const readMethods = "select id::text, store_id::text, code, name, calculator::text, enabled from shipping_method"

// ShippingMethods is GET /v1/admin/shipping-methods.
func (s *Service) ShippingMethods() adminreq.Handler {
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		var rows []method
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			rows, err = adminreq.Scan(ctx, tx, (*method).fields, readMethods+" order by name, id")
			return err
		}); err != nil {
			return err
		}
		items := make([]obj, len(rows))
		for i, m := range rows {
			calculator, err := jsval.Canonical(&m.calculator)
			if err != nil {
				return err
			}
			items[i] = obj{kv("id", m.id), kv("storeId", m.store), kv("code", m.code), kv("name", m.name), kv("calculator", calculator), kv("enabled", m.enabled)}
		}
		return c.OK(obj{kv("items", items)})
	})
}

func calculator() reqin.Type {
	cents := reqin.Int(reqin.AtLeast(0), reqin.AtMost(100_000_000))
	number := func(o *reqin.Object, k string) (float64, bool) {
		switch n := o.Value(k).(type) {
		case int64:
			return float64(n), true
		case float64:
			return n, true
		}
		return 0, false
	}
	return reqin.Shape(field("flat", cents), field("min", cents), field("max", cents), field("countries", reqin.Array(reqin.String(reqin.Trim(), reqin.Pattern(`^[A-Za-z]{2}$`)), reqin.Max(300))),
		field("exclude", reqin.Bool()), field("requireCountry", reqin.Bool()), field("subtotalBasis", reqin.Enum("pre_discount", "discounted_with_tax")),
		field("taxRate", reqin.Number()), field("taxInclusive", reqin.Bool())).Partial().With(reqin.Refine(func(v any) bool {
		o, _ := v.(*reqin.Object)
		rate, sent := number(o, "taxRate")
		return !sent || rate >= 0 && rate <= 100_000
	}, "taxRate must be between 0 and 100000", "taxRate"), reqin.Refine(func(v any) bool {
		o, _ := v.(*reqin.Object)
		low, okLow := number(o, "min")
		high, okHigh := number(o, "max")
		return !okLow || !okHigh || low <= high
	}, "minimum subtotal cannot exceed maximum"))
}

// sentCalculator is the checked calculator with the fields this engine does not know: an older admin page must not drop what a
// newer calculator needs.
func sentCalculator(c *call) any {
	if !c.Body.Has("calculator") {
		return obj{kv("flat", 0)}
	}
	known, raw := c.Body.Object("calculator"), c.Raw.Object("calculator")
	out := adminreq.Fields(known)
	for _, k := range raw.Keys() {
		if !known.Has(k) {
			out.Add(k, raw.Value(k))
		}
	}
	return out
}

// codeFree refuses a code that another method of the store has. The table has no unique constraint, so changes of codes wait for
// each other.
func codeFree(ctx context.Context, tx *tenancy.Tx, code, except string) error {
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended('shipping-codes:' || $1::text, 0))", tx.StoreID()); err != nil {
		return err
	}
	used, err := adminreq.Exists(ctx, tx, "select 1 from shipping_method where store_id = $1 and code = $2 and id::text <> $3 limit 1", tx.StoreID(), code, except)
	if err == nil && used {
		err = refuse(http.StatusConflict, "shipping method code '"+code+"' is already in use")
	}
	return err
}

// CreateShippingMethod is POST /v1/admin/shipping-methods.
func (s *Service) CreateShippingMethod() adminreq.Handler {
	in := managing("", reqin.Shape(field("code", adminreq.Trimmed(1, 64)), field("name", adminreq.Trimmed(1, 255)), field("calculator", reqin.Optional(calculator())),
		field("enabled", reqin.Default(reqin.Bool(), true))))
	in.Raw = true
	return s.desk.Route(in, func(c *call) error {
		rates, err := adminreq.Encoded(sentCalculator(c))
		if err != nil {
			return err
		}
		var id string
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			if err := codeFree(ctx, tx, c.Body.Text("code"), ""); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, "insert into shipping_method (store_id, code, name, calculator, enabled) values ($1, $2, $3, $4::text::jsonb, $5) returning id::text",
				tx.StoreID(), c.Body.Text("code"), c.Body.Text("name"), rates, c.Body.Flag("enabled")).Scan(&id); err != nil {
				return err
			}
			return c.Audit(ctx, tx, "shipping_method", id, "create", obj{kv("code", c.Body.Text("code")), kv("name", c.Body.Text("name"))})
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("id", id)})
	})
}

// EditShippingMethod is PATCH /v1/admin/shipping-methods/{id}.
func (s *Service) EditShippingMethod() adminreq.Handler {
	in := managing("id", reqin.Shape(field("name", adminreq.Trimmed(1, 255)), field("code", adminreq.Trimmed(1, 64)), field("calculator", calculator()), field("enabled", reqin.Bool())).Partial())
	in.Raw = true // for the calculator, and for expected
	return s.desk.Route(in, func(c *call) error {
		return changed(c, "shipping method not found", func(ctx context.Context, tx *tenancy.Tx) error {
			var m method
			if err := one(tx.QueryRow(ctx, readMethods+" where id = $1 for update", c.ID).Scan(m.fields()...)); err != nil {
				return err
			}
			calculator, err := jsval.Canonical(&m.calculator)
			if err != nil {
				return err
			}
			before := obj{kv("code", m.code), kv("name", m.name), kv("calculator", calculator), kv("enabled", m.enabled)}
			if err := c.Unchanged(before); err != nil {
				return err
			}
			if code := c.Body.Text("code"); code != "" && code != m.code {
				if err := codeFree(ctx, tx, code, m.id); err != nil {
					return err
				}
			}
			after := adminreq.Fields(c.Body)
			if c.Body.Has("calculator") {
				after = adminreq.Set(after, "calculator", sentCalculator(c))
			}
			if len(after) == 0 {
				return nil
			}
			rates := &m.calculator
			if c.Body.Has("calculator") {
				text, err := adminreq.Encoded(sentCalculator(c))
				if err != nil {
					return err
				}
				rates = &text
			}
			if _, err := tx.Exec(ctx, `update shipping_method set name = coalesce($2, name), code = coalesce($3, code), enabled = coalesce($4, enabled), calculator = $5::text::jsonb where id = $1`,
				c.ID, c.Body.Ptr("name"), c.Body.Ptr("code"), c.Body.Value("enabled"), rates); err != nil {
				return err
			}
			return c.Audit(ctx, tx, "shipping_method", c.ID, "update", obj{kv("before", before), kv("after", after)})
		})
	})
}

// DeleteShippingMethod is DELETE /v1/admin/shipping-methods/{id}. A method that is not there is deleted already.
func (s *Service) DeleteShippingMethod() adminreq.Handler {
	return s.desk.Route(managing("id", nil), func(c *call) error {
		return changed(c, "", func(ctx context.Context, tx *tenancy.Tx) error {
			var code, name string
			if err := one(tx.QueryRow(ctx, "delete from shipping_method where id = $1 returning code, name", c.ID).Scan(&code, &name)); err != nil {
				return err
			}
			return c.Audit(ctx, tx, "shipping_method", c.ID, "delete", obj{kv("code", code), kv("name", name)})
		})
	})
}

func one(err error) error {
	if tenancy.NoRows(err) {
		return adminreq.ErrMissing
	}
	return err
}

// changed runs work on the row the path names and answers with its id. missing is the 404's text; "" makes a missing row no
// error.
func changed(c *call, missing string, work func(ctx context.Context, tx *tenancy.Tx) error) error {
	err := c.Tx(work)
	if missing != "" {
		err = adminreq.Found(err, missing)
	} else if err == adminreq.ErrMissing {
		err = nil
	}
	if err != nil {
		return err
	}
	return c.OK(obj{kv("id", c.ID)})
}

type zone struct {
	id, store, name string
	countries       []string
	rate, priority  int64
	enabled         bool
}

func (z *zone) fields() []any {
	return []any{&z.id, &z.store, &z.name, &z.countries, &z.rate, &z.priority, &z.enabled}
}

const readZones = "select id::text, store_id::text, name, countries, rate, priority, enabled from tax_zone"

// TaxZones is GET /v1/admin/tax-zones, the zone that wins first.
func (s *Service) TaxZones() adminreq.Handler {
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		var rows []zone
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			rows, err = adminreq.Scan(ctx, tx, (*zone).fields, readZones+" order by priority desc, name, id")
			return err
		}); err != nil {
			return err
		}
		items := make([]obj, len(rows))
		for i, z := range rows {
			items[i] = obj{kv("id", z.id), kv("storeId", z.store), kv("name", z.name), kv("countries", z.countries), kv("rate", z.rate), kv("priority", z.priority), kv("enabled", z.enabled)}
		}
		return c.OK(obj{kv("items", items)})
	})
}

func zoneFields() (name, countries, rate reqin.Field, priority reqin.Type) {
	return field("name", adminreq.Trimmed(1, 255)), field("countries", reqin.Array(reqin.String(reqin.Trim(), reqin.Exactly(2)), reqin.Min(1), reqin.Max(300))),
		field("rate", reqin.Int(reqin.AtLeast(0), reqin.AtMost(10000))), reqin.Int(reqin.AtLeast(-maxInt4-1), reqin.AtMost(maxInt4))
}

func countries(c *call) []string {
	list := adminreq.Texts(c.Body.List("countries"))
	for i := range list {
		list[i] = jsval.Upper(list[i])
	}
	return list
}

// CreateTaxZone is POST /v1/admin/tax-zones.
func (s *Service) CreateTaxZone() adminreq.Handler {
	name, places, rate, priority := zoneFields()
	body := reqin.Shape(name, places, rate, field("priority", reqin.Default(priority, int64(0))), field("enabled", reqin.Default(reqin.Bool(), true)))
	return s.desk.Route(managing("", body), func(c *call) error {
		var id string
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			if err := tx.QueryRow(ctx, "insert into tax_zone (store_id, name, countries, rate, priority, enabled) values ($1, $2, $3, $4, $5, $6) returning id::text", tx.StoreID(), c.Body.Text("name"),
				countries(c), c.Body.Int("rate"), c.Body.Int("priority"), c.Body.Flag("enabled")).Scan(&id); err != nil {
				return err
			}
			return c.Audit(ctx, tx, "tax_zone", id, "create", obj{kv("name", c.Body.Text("name")), kv("rate", c.Body.Int("rate"))})
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("id", id)})
	})
}

// EditTaxZone is PATCH /v1/admin/tax-zones/{id}.
func (s *Service) EditTaxZone() adminreq.Handler {
	name, places, rate, priority := zoneFields()
	body := reqin.Shape(name, places, rate, field("priority", priority), field("enabled", reqin.Bool())).Partial()
	columns := []adminreq.Column{{Field: "name", Name: "name"}, {Field: "rate", Name: "rate"}, {Field: "priority", Name: "priority"}, {Field: "enabled", Name: "enabled"}}
	in := managing("id", body)
	in.Raw = true
	return s.desk.Route(in, func(c *call) error {
		return changed(c, "tax zone not found", func(ctx context.Context, tx *tenancy.Tx) error {
			var z zone
			if err := one(tx.QueryRow(ctx, readZones+" where id = $1 for update", c.ID).Scan(z.fields()...)); err != nil {
				return err
			}
			before := obj{kv("name", z.name), kv("countries", z.countries), kv("rate", z.rate), kv("priority", z.priority), kv("enabled", z.enabled)}
			if err := c.Unchanged(before); err != nil {
				return err
			}
			sets, args, err := adminreq.Changes(c.Body, columns, []any{c.ID})
			if err != nil {
				return err
			}
			after := adminreq.Fields(c.Body)
			if c.Body.Has("countries") {
				after = adminreq.Set(after, "countries", countries(c))
				args = append(args, countries(c))
				sets = append(sets, "countries = $"+itoa(int64(len(args))))
			}
			if len(sets) == 0 {
				return nil
			}
			if _, err := tx.Exec(ctx, "update tax_zone set "+strings.Join(sets, ", ")+" where id = $1", args...); err != nil {
				return err
			}
			return c.Audit(ctx, tx, "tax_zone", c.ID, "update", obj{kv("before", before), kv("after", after)})
		})
	})
}

// DeleteTaxZone is DELETE /v1/admin/tax-zones/{id}.
func (s *Service) DeleteTaxZone() adminreq.Handler {
	return s.desk.Route(managing("id", nil), func(c *call) error {
		return changed(c, "", func(ctx context.Context, tx *tenancy.Tx) error {
			var name string
			if err := one(tx.QueryRow(ctx, "delete from tax_zone where id = $1 returning name", c.ID).Scan(&name)); err != nil {
				return err
			}
			return c.Audit(ctx, tx, "tax_zone", c.ID, "delete", obj{kv("name", name)})
		})
	})
}
