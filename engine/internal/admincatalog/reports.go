package admincatalog

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// paid lists the states an order can only reach by being paid.
const paid = "array['Paid','PartiallyRefunded','Refunded']::order_state[]"

// unshipped counts the open orders that are paid and have shipped nothing. Each child table is aggregated once, because a
// status worked out per order row costs seconds on a store with many orders. It must agree with package orders.
var unshipped = `with ol as (
		select order_id, sum(fulfilled_qty) as shipped, sum(greatest(quantity - cancelled_qty, 0)) as ordered from order_line group by order_id),
	pay as (select p.order_id, sum(p.amount) filter (where ` + orderstate.UsableTenderSQL("p") + `) as settled from payment p group by p.order_id),
	ref as (select r.order_id, sum(r.amount) as edits from refund r where ` + orderstate.CountedEditRefundSQL("r") + ` group by r.order_id)
	select count(*)::int from "order" o join ol on ol.order_id = o.id left join pay on pay.order_id = o.id left join ref on ref.order_id = o.id
	where o.deleted_at is null and o.is_demo = false and o.status in ('open', 'completed') and ol.ordered > 0 and ol.shipped <= 0
		and (o.state = 'Paid' and (o.grand_total - coalesce(pay.settled, 0) + coalesce(ref.edits, 0) <= 0 or o.metadata #> '{vendure,financialReconciliationV1}'::text[] is not null)
			or o.state = 'Cancelled' and exists (select 1 from payment p where p.order_id = o.id and p.state = 'Settled'))`

func ratio(a, b int64) int64 {
	if b == 0 {
		return 0
	}
	return int64(jsnum.Round(float64(a) / float64(b)))
}

// Dashboard is GET /v1/admin/dashboard.
func (s *Service) Dashboard() Handler {
	type order struct {
		Code       string  `json:"code"`
		State      string  `json:"state"`
		GrandTotal int64   `json:"grandTotal"`
		Currency   string  `json:"currency"`
		PlacedAt   *string `json:"placedAt"`
		Email      *string `json:"email"`
		IsDemo     bool    `json:"isDemo"`

		placed *time.Time
	}
	return s.route(input{}, func(c *call) error {
		var config json.RawMessage
		var revenue, orders, open, customers, low int64
		var recent []order
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			if err := tx.QueryRow(ctx, "select config from store where id = $1", tx.StoreID()).Scan(&config); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `select coalesce(sum(grand_total), 0)::bigint, count(*)::int from "order" where state = any(`+paid+`) and deleted_at is null and not is_demo`).Scan(&revenue, &orders); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, unshipped).Scan(&open); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, "select (select count(*) from customer), (select count(*) from stock where on_hand - allocated <= 3)").Scan(&customers, &low); err != nil {
				return err
			}
			recent, err = scan(ctx, tx, func(o *order) []any {
				return []any{&o.Code, &o.State, &o.GrandTotal, &o.Currency, &o.placed, &o.Email, &o.IsDemo}
			},
				`select o.code, o.state::text, o.grand_total, o.currency, o.placed_at, coalesce(nullif(c.email, ''), nullif(o.metadata->'contact'->>'email', '')), o.is_demo
				from "order" o left join customer c on c.id = o.customer_id where o.deleted_at is null order by coalesce(o.placed_at, o.created_at) desc, o.id desc limit 8`)
			return err
		}); err != nil {
			return err
		}
		for i := range recent {
			recent[i].PlacedAt = jsval.ISOOrNil(recent[i].placed)
		}
		var issues *int64
		if s.Warehouse != nil {
			var err error
			if issues, err = s.Warehouse(c.Context(), c.st.StoreID, c.st.Slug); err != nil {
				return err
			}
		}
		published := jsval.Get(jsval.Parse(config), "published") != false
		return c.ok(obj{kv("store", obj{kv("slug", c.st.Slug), kv("name", c.st.Name), kv("currency", c.st.Currency), kv("published", published)}), kv("revenue", revenue), kv("orders", orders),
			kv("aov", ratio(revenue, orders)), kv("pendingFulfillment", open), kv("customers", customers), kv("lowStock", low), kv("recentOrders", recent), kv("warehouseIssues", issues)})
	})
}

func days() reqin.Type { return reqin.Shape(field("days", counted(30, 1, 365))) }

func (c *call) days() string { return strconv.FormatInt(c.query.Int("days"), 10) }

// recently selects paid orders of the last $1 days. o is the alias of "order".
const recently = `o.state = any(` + paid + `) and o.deleted_at is null and coalesce(o.placed_at, o.created_at) >= now() - ($1::text || ' days')::interval and o.is_demo = false`

// Sales is GET /v1/admin/reports/sales. A day is a UTC day, because the database session is.
func (s *Service) Sales() Handler {
	type day struct {
		Day     string `json:"day"`
		Orders  int64  `json:"orders"`
		Revenue int64  `json:"revenue"`
	}
	return s.route(input{query: days()}, func(c *call) error {
		var series []day
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			series, err = scan(ctx, tx, func(d *day) []any { return []any{&d.Day, &d.Orders, &d.Revenue} },
				`select to_char(date_trunc('day', coalesce(o.placed_at, o.created_at)), 'YYYY-MM-DD'), count(*)::int, coalesce(sum(o.grand_total), 0)::bigint from "order" o where `+recently+` group by 1 order by 1`, c.days())
			return err
		}); err != nil {
			return err
		}
		var revenue, orders int64
		for _, d := range series {
			revenue, orders = revenue+d.Revenue, orders+d.Orders
		}
		return c.ok(obj{kv("series", series), kv("totalRevenue", revenue), kv("totalOrders", orders)})
	})
}

// TopProducts is GET /v1/admin/reports/top-products.
func (s *Service) TopProducts() Handler {
	type row struct {
		Name    string `json:"name"`
		SKU     string `json:"sku"`
		Qty     int64  `json:"qty"`
		Revenue int64  `json:"revenue"`
	}
	return s.route(input{query: days()}, func(c *call) error {
		var items []row
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			items, err = scan(ctx, tx, func(r *row) []any { return []any{&r.Name, &r.SKU, &r.Qty, &r.Revenue} }, `select case when ol.product_name is null or ol.product_name = '' then ol.variant_name
				when lower(ol.variant_name) = lower(ol.product_name) then ol.product_name else ol.product_name || ' · ' || ol.variant_name end, ol.variant_sku,
				sum(ol.quantity - ol.edit_removed_qty)::int, sum(ol.line_total)::bigint as revenue from order_line ol join "order" o on o.id = ol.order_id where `+recently+` group by 1, 2 order by revenue desc, 2, 1 limit 15`, c.days())
			return err
		}); err != nil {
			return err
		}
		return c.ok(obj{kv("items", items)})
	})
}

// TopCustomers is GET /v1/admin/reports/top-customers.
func (s *Service) TopCustomers() Handler {
	type row struct {
		ID     string `json:"id"`
		Email  string `json:"email"`
		Spent  int64  `json:"spent"`
		Orders int64  `json:"orders"`
	}
	return s.route(input{query: days()}, func(c *call) error {
		var items []row
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			items, err = scan(ctx, tx, func(r *row) []any { return []any{&r.ID, &r.Email, &r.Spent, &r.Orders} }, `select cu.id::text, cu.email, sum(o.grand_total)::bigint as spent, count(*)::int
				from "order" o join customer cu on cu.id = o.customer_id where `+recently+` group by cu.id, cu.email order by spent desc, cu.id limit 15`, c.days())
			return err
		}); err != nil {
			return err
		}
		return c.ok(obj{kv("items", items)})
	})
}

// Metrics is GET /v1/admin/reports/metrics.
func (s *Service) Metrics() Handler {
	return s.route(input{query: days()}, func(c *call) error {
		var revenue, orders, customers, again int64
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			return tx.QueryRow(ctx, `with sold as (select o.customer_id, o.grand_total from "order" o where `+recently+`),
				buyers as (select count(*) as n from sold where customer_id is not null group by customer_id)
				select (select coalesce(sum(grand_total), 0) from sold)::bigint, (select count(*) from sold), (select count(*) from buyers), (select count(*) from buyers where n > 1)`, c.days()).
				Scan(&revenue, &orders, &customers, &again)
		}); err != nil {
			return err
		}
		rate := 0.0
		if customers > 0 {
			rate, _ = strconv.ParseFloat(strconv.FormatFloat(float64(again)/float64(customers), 'f', 4, 64), 64)
		}
		return c.ok(obj{kv("aov", ratio(revenue, orders)), kv("orders", orders), kv("revenue", revenue), kv("repeatRate", rate), kv("newCustomers", customers-again), kv("returningCustomers", again)})
	})
}

// Search is GET /v1/admin/search: up to six of each kind.
func (s *Service) Search() Handler {
	type order struct {
		Code  string  `json:"code"`
		State string  `json:"state"`
		Email *string `json:"email"`
	}
	type product struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Status string `json:"status"`
	}
	type customer struct {
		ID        string  `json:"id"`
		Email     string  `json:"email"`
		FirstName *string `json:"firstName"`
		LastName  *string `json:"lastName"`
	}
	return s.route(input{query: reqin.Shape(field("q", reqin.String(reqin.Min(1))))}, func(c *call) error {
		var out struct {
			Orders    []order    `json:"orders"`
			Products  []product  `json:"products"`
			Customers []customer `json:"customers"`
		}
		like := "%" + c.query.Text("q") + "%"
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			if out.Orders, err = scan(ctx, tx, func(o *order) []any { return []any{&o.Code, &o.State, &o.Email} },
				`select o.code, o.state::text, c.email from "order" o left join customer c on c.id = o.customer_id where o.code ilike $1 or c.email ilike $1 order by o.created_at desc, o.id limit 6`, like); err != nil {
				return err
			}
			if out.Products, err = scan(ctx, tx, func(p *product) []any { return []any{&p.ID, &p.Name, &p.Status} },
				"select id::text, name, status::text from product where name ilike $1 and deleted_at is null order by name, id limit 6", like); err != nil {
				return err
			}
			out.Customers, err = scan(ctx, tx, func(u *customer) []any { return []any{&u.ID, &u.Email, &u.FirstName, &u.LastName} },
				"select id::text, email, first_name, last_name from customer where email ilike $1 or first_name ilike $1 or last_name ilike $1 order by created_at desc, id limit 6", like)
			return err
		}); err != nil {
			return err
		}
		return c.ok(out)
	})
}

// Activity is GET /v1/admin/activity.
func (s *Service) Activity() Handler {
	type row struct {
		Actor     *string `json:"actor"`
		Entity    string  `json:"entity"`
		EntityID  *string `json:"entityId"`
		Action    string  `json:"action"`
		FromState *string `json:"fromState"`
		ToState   *string `json:"toState"`
		At        string  `json:"at"`

		at time.Time
	}
	return s.route(input{query: reqin.Shape(field("entity", anyText), field("limit", counted(100, 1, 200)))}, func(c *call) error {
		var items []row
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			items, err = scan(ctx, tx, func(r *row) []any {
				return []any{&r.Actor, &r.Entity, &r.EntityID, &r.Action, &r.FromState, &r.ToState, &r.at}
			},
				"select actor, entity, entity_id, action, from_state, to_state, at from audit_log where $1 = '' or entity = $1 order by at desc, id desc limit $2", c.query.Text("entity"), c.query.Int("limit"))
			return err
		}); err != nil {
			return err
		}
		for i := range items {
			items[i].At = jsval.ISO(items[i].at)
		}
		return c.ok(obj{kv("items", items)})
	})
}

// cell is one CSV value. A text that a spreadsheet would run as a formula gets an apostrophe.
func cell(s string, guard bool) string {
	if guard && s != "" && strings.IndexByte("=+-@\t\r", s[0]) >= 0 {
		s = "'" + s
	}
	if strings.ContainsAny(s, "\",\r\n") {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

func texted(p *string) string {
	if p == nil {
		return ""
	}
	return cell(*p, true)
}

func (c *call) csv(name string, lines []string) error {
	c.w.Header().Set("Content-Type", "text/csv")
	c.w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	_, err := c.w.Write([]byte(strings.Join(lines, "\n")))
	return err
}

// ExportProducts is GET /v1/admin/export/products.csv: a line per variant, and one for a product without any.
func (s *Service) ExportProducts() Handler {
	return s.route(input{}, func(c *call) error {
		lines := []string{"slug,name,status,sku,price,salePrice,barcode"}
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			rows, err := tx.Query(ctx, `select p.slug, p.name, p.status::text, v.sku, coalesce(v.price::text, ''), coalesce(v.sale_price::text, ''), v.barcode
				from product p left join product_variant v on v.product_id = p.id and v.deleted_at is null where p.deleted_at is null order by p.name, p.id, v.sku`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var slug, name, status, price, sale string
				var sku, barcode *string
				if err := rows.Scan(&slug, &name, &status, &sku, &price, &sale, &barcode); err != nil {
					return err
				}
				lines = append(lines, strings.Join([]string{cell(slug, true), cell(name, true), status, texted(sku), price, sale, texted(barcode)}, ","))
			}
			return rows.Err()
		}); err != nil {
			return err
		}
		return c.csv("products.csv", lines)
	})
}

// ExportCustomers is GET /v1/admin/export/customers.csv.
func (s *Service) ExportCustomers() Handler {
	return s.route(input{}, func(c *call) error {
		lines := []string{"email,firstName,lastName,phone,emailVerified,createdAt"}
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			rows, err := tx.Query(ctx, "select email, first_name, last_name, phone, email_verified, created_at from customer where deleted_at is null order by created_at desc, id desc")
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var email string
				var first, last, phone *string
				var verified bool
				var created time.Time
				if err := rows.Scan(&email, &first, &last, &phone, &verified, &created); err != nil {
					return err
				}
				lines = append(lines, strings.Join([]string{cell(email, true), texted(first), texted(last), texted(phone), strconv.FormatBool(verified), jsval.ISO(created)}, ","))
			}
			return rows.Err()
		}); err != nil {
			return err
		}
		return c.csv("customers.csv", lines)
	})
}

const noCustomer = "customer not found"

// Customers is GET /v1/admin/customers.
func (s *Service) Customers() Handler {
	type row struct {
		ID        string  `json:"id"`
		Email     string  `json:"email"`
		FirstName *string `json:"firstName"`
		LastName  *string `json:"lastName"`
		CreatedAt string  `json:"createdAt"`
		Orders    int64   `json:"orders"`
		Spent     int64   `json:"spent"`

		created time.Time
	}
	orders := sorts{{"-joined", "c.created_at desc"}, {"joined", "c.created_at"}, {"name", "lower(coalesce(nullif(concat_ws(' ', c.first_name, c.last_name), ''), c.email))"},
		{"-name", "lower(coalesce(nullif(concat_ws(' ', c.first_name, c.last_name), ''), c.email)) desc"}, {"email", "lower(c.email)"}, {"-email", "lower(c.email) desc"},
		{"orders", "their_orders"}, {"-orders", "their_orders desc"}, {"spent", "spent"}, {"-spent", "spent desc"}}
	return s.route(input{query: page(25, field("q", anyText), orders.field())}, func(c *call) error {
		var rows []row
		var total int64
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			const where = " where c.deleted_at is null and ($1 = '%%' or c.email ilike $1 or c.first_name ilike $1 or c.last_name ilike $1)"
			like := "%" + c.query.Text("q") + "%"
			const theirs = `from "order" o where o.customer_id = c.id and o.state = any(` + paid + `) and o.is_demo = false`
			limit, offset := c.window()
			if rows, err = scan(ctx, tx, func(r *row) []any {
				return []any{&r.ID, &r.Email, &r.FirstName, &r.LastName, &r.created, &r.Orders, &r.Spent}
			},
				`select c.id::text, c.email, c.first_name, c.last_name, c.created_at, (select count(*) `+theirs+`)::int as their_orders, coalesce((select sum(o.grand_total) `+theirs+`), 0)::bigint as spent
				from customer c`+where+` order by `+orders.of(c, "c.id desc")+` limit $2 offset $3`, like, limit, offset); err != nil {
				return err
			}
			return tx.QueryRow(ctx, "select count(*)::int from customer c"+where, like).Scan(&total)
		}); err != nil {
			return err
		}
		for i := range rows {
			rows[i].CreatedAt = jsval.ISO(rows[i].created)
		}
		return c.list(rows, total)
	})
}

// Customer is GET /v1/admin/customers/{id}. The totals cover every order, the list the newest fifty.
func (s *Service) Customer() Handler {
	type address struct {
		FullName   *string `json:"fullName"`
		Line1      string  `json:"line1"`
		Line2      *string `json:"line2"`
		City       string  `json:"city"`
		Province   *string `json:"province"`
		PostalCode *string `json:"postalCode"`
		Country    string  `json:"country"`
		Phone      *string `json:"phone"`
	}
	type order struct {
		Code       string  `json:"code"`
		State      string  `json:"state"`
		GrandTotal int64   `json:"grandTotal"`
		Currency   string  `json:"currency"`
		PlacedAt   *string `json:"placedAt"`
		CreatedAt  string  `json:"createdAt"`

		placed  *time.Time
		created time.Time
	}
	return s.route(input{param: "id"}, func(c *call) error {
		var out struct {
			ID            string    `json:"id"`
			Email         string    `json:"email"`
			FirstName     *string   `json:"firstName"`
			LastName      *string   `json:"lastName"`
			Phone         *string   `json:"phone"`
			Tags          []string  `json:"tags"`
			EmailVerified bool      `json:"emailVerified"`
			CreatedAt     string    `json:"createdAt"`
			OrderCount    int64     `json:"orderCount"`
			Spent         int64     `json:"spent"`
			Addresses     []address `json:"addresses"`
			Orders        []order   `json:"orders"`
		}
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			var created time.Time
			err := tx.QueryRow(ctx, "select id::text, email, first_name, last_name, phone, coalesce(tags, '{}'), email_verified, created_at from customer where id = $1", c.id).
				Scan(&out.ID, &out.Email, &out.FirstName, &out.LastName, &out.Phone, &out.Tags, &out.EmailVerified, &created)
			if tenancy.NoRows(err) {
				return errMissing
			}
			if err != nil {
				return err
			}
			out.CreatedAt = jsval.ISO(created)
			if out.Addresses, err = scan(ctx, tx, func(a *address) []any {
				return []any{&a.FullName, &a.Line1, &a.Line2, &a.City, &a.Province, &a.PostalCode, &a.Country, &a.Phone}
			}, "select full_name, line1, line2, city, province, postal_code, country, phone from address where customer_id = $1 order by id", c.id); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `select count(*)::int, coalesce(sum(grand_total), 0)::bigint from "order" where customer_id = $1 and state = any(`+paid+`) and not is_demo`, c.id).Scan(&out.OrderCount, &out.Spent); err != nil {
				return err
			}
			out.Orders, err = scan(ctx, tx, func(o *order) []any {
				return []any{&o.Code, &o.State, &o.GrandTotal, &o.Currency, &o.placed, &o.created}
			},
				`select code, state::text, grand_total, currency, placed_at, created_at from "order" where customer_id = $1 order by created_at desc, id desc limit 50`, c.id)
			for i := range out.Orders {
				o := &out.Orders[i]
				o.PlacedAt, o.CreatedAt = jsval.ISOOrNil(o.placed), jsval.ISO(o.created)
			}
			return err
		}); err != nil {
			return found(err, noCustomer)
		}
		return c.ok(out)
	})
}

// CreateCustomer is POST /v1/admin/customers.
func (s *Service) CreateCustomer() Handler {
	body := reqin.Shape(field("email", reqin.String(reqin.Email())), field("firstName", anyText), field("lastName", anyText), field("phone", anyText), field("tags", reqin.Optional(reqin.Array(reqin.String()))))
	return s.route(writing("", body), func(c *call) error {
		b, email := c.body, auth.NormalizeEmail(c.body.Text("email"))
		var tags []string
		if b.Has("tags") {
			tags = texts(b.List("tags"))
		}
		var id string
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			if taken, err := exists(ctx, tx, "select 1 from customer where email = $1 limit 1", email); err != nil || taken {
				return orElse(err, refuse(http.StatusConflict, "a customer with that email already exists"))
			}
			return tx.QueryRow(ctx, "insert into customer (store_id, email, first_name, last_name, phone, tags) values ($1, $2, $3, $4, $5, $6) returning id::text",
				tx.StoreID(), email, b.Ptr("firstName"), b.Ptr("lastName"), b.Ptr("phone"), tags).Scan(&id)
		}); err != nil {
			return err
		}
		return c.ok(obj{kv("id", id)})
	})
}

var customerColumns = []column{{"firstName", "first_name", ""}, {"lastName", "last_name", ""}, {"phone", "phone", ""}, {"tags", "tags", ""}}

// UpdateCustomer is PATCH /v1/admin/customers/{id}.
func (s *Service) UpdateCustomer() Handler {
	body := reqin.Shape(field("firstName", nullText), field("lastName", nullText), field("phone", nullText), field("tags", reqin.Nullish(reqin.Array(reqin.String()))))
	return s.route(writing("id", body), func(c *call) error {
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			sets, args, err := changes(c.body, customerColumns, []any{c.id})
			if err != nil {
				return err
			}
			n, err := tx.Exec(ctx, "update customer set "+strings.Join(append(sets, "updated_at = now()"), ", ")+" where id = $1", args...)
			if err == nil && n == 0 {
				return errMissing
			}
			return err
		}); err != nil {
			return found(err, noCustomer)
		}
		return c.ok(obj{kv("id", c.id)})
	})
}
