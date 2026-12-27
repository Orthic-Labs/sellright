package admincatalog

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// noVariant is the 404 of every stock route.
const noVariant = "variant not found"

const stockChanged = "Stock changed since you opened it"

var known = "select 1 from product_variant where id = $1 limit 1"

type level struct {
	ID      string `json:"id"`
	OnHand  int64  `json:"onHand"`
	Warning string `json:"warning,omitempty"`
}

func lockStock(ctx context.Context, tx *tenancy.Tx, id string) (*locks.StockRow, error) {
	rows, err := locks.StockRowsInOrder(ctx, tx, []string{id})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

func warning(onHand int64, r *locks.StockRow) string {
	return stock.Quantities{OnHand: onHand, Incoming: r.Incoming, Allocated: r.Allocated}.OversoldWarning()
}

func (c *call) moved(ctx context.Context, tx *tenancy.Tx, id string, delta int64, reason string) error {
	_, err := tx.Exec(ctx, "insert into stock_movement (store_id, variant_id, delta, reason, actor) values ($1, $2, $3, $4, $5)", tx.StoreID(), id, delta, reason, c.actor)
	return err
}

// setOnHand replaces on-hand stock, cur being the locked row or nil. An unchanged number leaves no movement, except for a
// variant that had no row.
func (c *call) setOnHand(ctx context.Context, tx *tenancy.Tx, id string, onHand int64, cur *locks.StockRow, reason string) (warned string, err error) {
	if cur == nil {
		if _, err := tx.Exec(ctx, "insert into stock (variant_id, store_id, on_hand, allocated) values ($1, $2, $3, 0)", id, tx.StoreID(), onHand); err != nil {
			return "", err
		}
		return "", c.moved(ctx, tx, id, onHand, reason)
	}
	if _, err := tx.Exec(ctx, "update stock set on_hand = $2 where variant_id = $1", id, onHand); err != nil {
		return "", err
	}
	if onHand != cur.OnHand {
		err = c.moved(ctx, tx, id, onHand-cur.OnHand, reason)
	}
	return warning(onHand, cur), err
}

// SetStock is PATCH /v1/admin/variants/{id}/stock. With expectedOnHand it writes only over the number the editor saw (#406).
func (s *Service) SetStock() Handler {
	body := reqin.Shape(field("onHand", reqin.Int(reqin.AtLeast(0))), field("expectedOnHand", reqin.Optional(reqin.Int(reqin.AtLeast(0)))))
	return s.route(writing("id", body), func(c *call) error {
		out := level{ID: c.id, OnHand: c.body.Int("onHand")}
		err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			cur, err := lockStock(ctx, tx, c.id)
			if err != nil {
				return err
			}
			had := int64(0)
			if cur != nil {
				had = cur.OnHand
			}
			if c.body.Has("expectedOnHand") && had != c.body.Int("expectedOnHand") {
				return refuse(http.StatusConflict, stockChanged)
			}
			if cur == nil {
				if err := requireRow(ctx, tx, known, c.id); err != nil {
					return err
				}
			}
			if out.Warning, err = c.setOnHand(ctx, tx, c.id, out.OnHand, cur, "admin_adjust"); err != nil {
				return err
			}
			if err := c.audit(ctx, tx, "variant", c.id, "stock", obj{kv("onHand", out.OnHand)}); err != nil {
				return err
			}
			return s.variantChanged(ctx, tx, c.id)
		})
		if err != nil {
			return found(err, noVariant)
		}
		s.Publish.StockChanged(c.st.Slug, c.id)
		return c.ok(out)
	})
}

// SetStocks is PATCH /v1/admin/variants/stock/bulk: all of it or nothing. The last entry of a repeated id counts. With
// expectedOnHand an entry is written only over the number the editor saw.
func (s *Service) SetStocks() Handler {
	item := reqin.Shape(field("id", reqin.String()), field("onHand", reqin.Int(reqin.AtLeast(0))), field("expectedOnHand", reqin.Optional(reqin.Int(reqin.AtLeast(0)))))
	body := reqin.Shape(field("items", reqin.Array(item, reqin.Min(1), reqin.Max(500))))
	return s.route(writing("", body), func(c *call) error {
		var ids []string
		want, saw := map[string]int64{}, map[string]*int64{}
		for _, v := range c.body.List("items") {
			i := v.(*reqin.Object)
			if _, seen := want[i.Text("id")]; !seen {
				ids = append(ids, i.Text("id"))
			}
			want[i.Text("id")], saw[i.Text("id")] = i.Int("onHand"), nil
			if i.Has("expectedOnHand") {
				n := i.Int("expectedOnHand")
				saw[i.Text("id")] = &n
			}
		}
		updated := make([]level, len(ids))
		err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			have, err := scan(ctx, tx, func(id *string) []any { return []any{id} }, "select id::text from product_variant where id = any($1::text[]::uuid[]) and deleted_at is null", ids)
			if err != nil {
				return err
			}
			if missing := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return slices.Contains(have, id) }); len(missing) > 0 {
				return refuse(http.StatusNotFound, "variant(s) not found: "+strings.Join(missing, ", "))
			}
			rows, err := locks.StockRowsInOrder(ctx, tx, ids)
			if err != nil {
				return err
			}
			order := slices.SortedFunc(slices.Values(ids), func(a, b string) int { return strings.Compare(jsnum.Lower(a), jsnum.Lower(b)) })
			row := func(id string) *locks.StockRow {
				if i := slices.IndexFunc(rows, func(r locks.StockRow) bool { return r.VariantID == id }); i >= 0 {
					return &rows[i]
				}
				return nil
			}
			var stale []string
			for _, id := range order {
				had := int64(0)
				if cur := row(id); cur != nil {
					had = cur.OnHand
				}
				if saw[id] != nil && *saw[id] != had {
					stale = append(stale, id)
				}
			}
			if len(stale) > 0 {
				skus, err := scan(ctx, tx, func(sku *string) []any { return []any{sku} }, "select sku from product_variant where id = any($1::text[]::uuid[]) order by sku limit 20", stale)
				if err != nil {
					return err
				}
				return refuse(http.StatusConflict, stockChanged+": "+strings.Join(skus, ", "))
			}
			for _, id := range order {
				cur := row(id)
				out := level{ID: id, OnHand: want[id]}
				if out.Warning, err = c.setOnHand(ctx, tx, id, out.OnHand, cur, "admin_bulk_adjust"); err != nil {
					return err
				}
				if err := c.audit(ctx, tx, "variant", id, "stock", obj{kv("onHand", out.OnHand), kv("bulk", true)}); err != nil {
					return err
				}
				if err := s.variantChanged(ctx, tx, id); err != nil {
					return err
				}
				updated[slices.Index(ids, id)] = out // the answer keeps the order of the request
			}
			return nil
		})
		if err != nil {
			return err
		}
		s.Publish.StockChanged(c.st.Slug, ids...)
		return c.ok(obj{kv("updated", updated)})
	})
}

// AdjustStock is POST /v1/admin/variants/{id}/stock/adjust: a signed change with the reason for it. Whoever
// repeats one after a lost answer sends the number it started from as expectedOnHand, so that it counts once.
func (s *Service) AdjustStock() Handler {
	nonZero := reqin.Union(reqin.Int(reqin.AtLeast(1)), reqin.Int(reqin.AtMost(-1)))
	body := reqin.Shape(field("delta", nonZero), field("reason", reqin.String(reqin.Trim(), reqin.Min(1), reqin.Max(500))), field("expectedOnHand", reqin.Optional(reqin.Int(reqin.AtLeast(0)))))
	return s.route(writing("id", body), func(c *call) error {
		delta, reason := c.body.Int("delta"), c.body.Text("reason")
		out := level{ID: c.id}
		err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			cur, err := lockStock(ctx, tx, c.id)
			if err != nil {
				return err
			}
			if cur == nil {
				if err := requireRow(ctx, tx, known, c.id); err != nil {
					return err
				}
				cur = &locks.StockRow{}
				if delta >= 0 {
					if _, err := tx.Exec(ctx, "insert into stock (variant_id, store_id, on_hand, allocated) values ($1, $2, 0, 0)", c.id, tx.StoreID()); err != nil {
						return err
					}
				}
			}
			if c.body.Has("expectedOnHand") && cur.OnHand != c.body.Int("expectedOnHand") {
				return refuse(http.StatusConflict, stockChanged)
			}
			if out.OnHand = cur.OnHand + delta; out.OnHand < 0 {
				return refuse(http.StatusConflict, "adjustment would take on-hand stock negative")
			}
			if _, err := tx.Exec(ctx, "update stock set on_hand = $2 where variant_id = $1", c.id, out.OnHand); err != nil {
				return err
			}
			if err := c.moved(ctx, tx, c.id, delta, reason); err != nil {
				return err
			}
			out.Warning = warning(out.OnHand, cur)
			return c.audit(ctx, tx, "variant", c.id, "stock_adjust", obj{kv("delta", delta), kv("reason", reason), kv("onHand", out.OnHand)})
		})
		if err != nil {
			return found(err, noVariant)
		}
		s.Publish.StockChanged(c.st.Slug, c.id)
		return c.ok(out)
	})
}

// writeExtra answers an error with a number beside it.
func writeExtra(c *call, status int, code, param, message, key string, n int64) error {
	return httpx.WriteErrorExtra(c.w, c.Request, &httpx.Error{Status: status, Code: code, Param: param, Message: message}, key, n)
}

// SetIncoming is PATCH /v1/admin/variants/{id}/incoming (#446): units that may be sold before they arrive. They need a label
// that says when they ship, and cannot fall below the number already sold.
func (s *Service) SetIncoming() Handler {
	body := reqin.Shape(field("incoming", reqin.Int(reqin.AtLeast(0), reqin.AtMost(stockMax))), field("backorderLabel", label), field("expectedIncoming", reqin.Optional(reqin.Int(reqin.AtLeast(0)))))
	return s.route(writing("id", body), func(c *call) error {
		incoming := c.body.Int("incoming")
		changed := coded(http.StatusConflict, "INCOMING_CHANGED", "", "Incoming stock changed since you opened it")
		var shown *string
		var floor int64
		var below bool
		err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			cur, err := lockStock(ctx, tx, c.id)
			if err != nil {
				return err
			}
			var kind string
			var preOrder bool
			err = tx.QueryRow(ctx, "select fulfillment_type::text, is_pre_order, backorder_label from product_variant where id = $1 for update", c.id).Scan(&kind, &preOrder, &shown)
			if tenancy.NoRows(err) {
				return errMissing
			}
			if err != nil {
				return err
			}
			if c.body.Has("backorderLabel") {
				shown = c.body.Ptr("backorderLabel")
			}
			if shown = backorderLabel(shown); incoming > 0 && shown == nil {
				return errLabel
			}
			if incoming > 0 && (kind != "physical" || preOrder) {
				return errUnsupported
			}
			var before int64
			if cur != nil {
				before, floor = cur.Incoming, stock.Quantities{OnHand: cur.OnHand, Allocated: cur.Allocated}.MinIncoming()
			}
			if incoming < floor {
				below = true
				return errMissing
			}
			if c.body.Has("expectedIncoming") && before != c.body.Int("expectedIncoming") {
				return changed
			}
			if cur != nil {
				_, err = tx.Exec(ctx, "update stock set incoming = $2 where variant_id = $1", c.id, incoming)
			} else {
				_, err = tx.Exec(ctx, "insert into stock (variant_id, store_id, on_hand, allocated, incoming) values ($1, $2, 0, 0, $3)", c.id, tx.StoreID(), incoming)
			}
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "update product_variant set backorder_label = $2, updated_at = now() where id = $1", c.id, shown); err != nil {
				return err
			}
			if err := c.audit(ctx, tx, "variant", c.id, "stock_incoming", obj{kv("incoming", incoming), kv("previousIncoming", before), kv("backorderLabel", shown)}); err != nil {
				return err
			}
			return s.variantChanged(ctx, tx, c.id)
		})
		if below {
			message := fmt.Sprintf("incoming cannot be below %d: that many units are already sold on backorder", floor)
			return writeExtra(c, http.StatusBadRequest, "INCOMING_BELOW_SOLD", "incoming", message, "minIncoming", floor)
		}
		if err != nil {
			return found(err, noVariant)
		}
		s.Publish.StockChanged(c.st.Slug, c.id)
		return c.ok(obj{kv("id", c.id), kv("incoming", incoming), kv("backorderLabel", shown), kv("minIncoming", floor)})
	})
}

// ReceiveStock is POST /v1/admin/variants/{id}/stock/receive: units that were incoming have arrived. One statement moves them,
// so the number for sale never changes.
func (s *Service) ReceiveStock() Handler {
	body := reqin.Shape(field("quantity", reqin.Int(reqin.AtLeast(1), reqin.AtMost(stockMax))), field("expectedIncoming", reqin.Optional(reqin.Int(reqin.AtLeast(0)))))
	return s.route(writing("id", body), func(c *call) error {
		n := c.body.Int("quantity")
		var onHand, incoming int64
		err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			cur, err := lockStock(ctx, tx, c.id)
			if err != nil {
				return err
			}
			if cur == nil {
				return errMissing
			}
			// A delivery received twice, because the first answer was lost, would put units on the shelf that are not there.
			if c.body.Has("expectedIncoming") && cur.Incoming != c.body.Int("expectedIncoming") {
				return coded(http.StatusConflict, "INCOMING_CHANGED", "expectedIncoming", "incoming stock changed since it was loaded")
			}
			if cur.Incoming < n {
				return coded(http.StatusConflict, "RECEIVE_EXCEEDS_INCOMING", "", fmt.Sprintf("cannot receive %d: fewer units are incoming", n))
			}
			if err := tx.QueryRow(ctx, "update stock set on_hand = on_hand + $2, incoming = incoming - $2 where variant_id = $1 returning on_hand, incoming", c.id, n).Scan(&onHand, &incoming); err != nil {
				return err
			}
			if err := c.moved(ctx, tx, c.id, n, "receive_incoming"); err != nil {
				return err
			}
			if err := c.audit(ctx, tx, "variant", c.id, "stock_receive", obj{kv("quantity", n), kv("onHand", onHand), kv("incoming", incoming)}); err != nil {
				return err
			}
			return s.variantChanged(ctx, tx, c.id)
		})
		if err != nil {
			return found(err, noVariant)
		}
		s.Publish.StockChanged(c.st.Slug, c.id)
		return c.ok(obj{kv("id", c.id), kv("onHand", onHand), kv("incoming", incoming)})
	})
}

// StockTree is GET /v1/admin/stock/tree: every product with its variants and stock, for the bulk editor.
func (s *Service) StockTree() Handler {
	const most = 2000
	type leaf struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		SKU       string `json:"sku"`
		Enabled   bool   `json:"enabled"`
		OnHand    int64  `json:"onHand"`
		Allocated int64  `json:"allocated"`
		Incoming  int64  `json:"incoming"`

		product string
	}
	type product struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Enabled  bool   `json:"enabled"`
		Variants []leaf `json:"variants"`
	}
	return s.route(input{}, func(c *call) error {
		var products []product
		truncated := false
		err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			if products, err = scan(ctx, tx, func(p *product) []any { return []any{&p.ID, &p.Name, &p.Enabled} },
				"select id::text, name, status = 'active' from product where deleted_at is null order by name, id limit $1", most+1); err != nil {
				return err
			}
			if truncated = len(products) > most; truncated {
				products = products[:most]
			}
			ids, at := make([]string, len(products)), map[string]int{}
			for i, p := range products {
				ids[i], at[p.ID] = p.ID, i
			}
			leaves, err := scan(ctx, tx, func(l *leaf) []any {
				return []any{&l.ID, &l.product, &l.Name, &l.SKU, &l.Enabled, &l.OnHand, &l.Allocated, &l.Incoming}
			}, `select v.id::text, v.product_id::text, v.name, v.sku, v.enabled, coalesce(k.on_hand, 0), coalesce(k.allocated, 0), coalesce(k.incoming, 0)
				from product_variant v left join stock k on k.variant_id = v.id where v.product_id = any($1::text[]::uuid[]) and v.deleted_at is null order by v.name, v.sku`, ids)
			for _, l := range leaves {
				p := &products[at[l.product]]
				p.Variants = append(p.Variants, l)
			}
			products = slices.DeleteFunc(products, func(p product) bool { return len(p.Variants) == 0 })
			return err
		})
		if err != nil {
			return err
		}
		return c.ok(obj{kv("items", products), kv("total", len(products)), kv("truncated", truncated)})
	})
}

type movement struct {
	ID         string  `json:"id,omitempty"`
	Delta      int64   `json:"delta"`
	Reason     string  `json:"reason"`
	Actor      *string `json:"actor"`
	RefOrderID *string `json:"refOrderId"`
	CreatedAt  string  `json:"createdAt"`

	at time.Time
}

func movements(ctx context.Context, tx *tenancy.Tx, id, limit, offset string) ([]movement, error) {
	if err := inStore(ctx, tx, ownVariants, noVariant, id); err != nil {
		return nil, err
	}
	rows, err := scan(ctx, tx, func(m *movement) []any { return []any{&m.ID, &m.Delta, &m.Reason, &m.Actor, &m.RefOrderID, &m.at} },
		"select id::text, delta, reason, actor, ref_order_id::text, created_at from stock_movement where variant_id = $1 order by created_at desc, id desc limit $2 offset $3", id, limit, offset)
	for i := range rows {
		rows[i].CreatedAt = jsval.ISO(rows[i].at)
	}
	return rows, err
}

// StockHistory is GET /v1/admin/variants/{id}/stock/history.
func (s *Service) StockHistory() Handler {
	return s.route(input{param: "id", query: page(25)}, func(c *call) error {
		var rows []movement
		var total int64
		err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			limit, offset := c.window()
			if rows, err = movements(ctx, tx, c.id, limit, offset); err != nil {
				return err
			}
			return tx.QueryRow(ctx, "select count(*)::int from stock_movement where variant_id = $1", c.id).Scan(&total)
		})
		if err != nil {
			return err
		}
		return c.list(rows, total)
	})
}

// Movements is GET /v1/admin/variants/{id}/movements: the last hundred, without ids or actors.
func (s *Service) Movements() Handler {
	return s.route(input{param: "id"}, func(c *call) error {
		var out []obj
		err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			rows, err := movements(ctx, tx, c.id, "100", "0")
			out = make([]obj, len(rows))
			for i, m := range rows {
				out[i] = obj{kv("delta", m.Delta), kv("reason", m.Reason), kv("refOrderId", m.RefOrderID), kv("createdAt", m.CreatedAt)}
			}
			return err
		})
		if err != nil {
			return err
		}
		return c.ok(obj{kv("items", out)})
	})
}

// Inventory is GET /v1/admin/inventory: stock per variant, least first. lowStock counts what the warehouse holds, not what is
// still to arrive.
func (s *Service) Inventory() Handler {
	type row struct {
		VariantID      string  `json:"variantId"`
		SKU            string  `json:"sku"`
		Name           string  `json:"name"`
		ProductName    string  `json:"productName"`
		OnHand         *int64  `json:"onHand"`
		Allocated      *int64  `json:"allocated"`
		Incoming       *int64  `json:"incoming"`
		BackorderLabel *string `json:"backorderLabel"`
		Available      int64   `json:"available"`
		ShipsNow       int64   `json:"shipsNow"`
	}
	low := reqin.Optional(reqin.Enum("true", "false", "1", "0"))
	return s.route(input{query: page(50, field("q", anyText), field("lowStock", low))}, func(c *call) error {
		var rows []row
		var total int64
		err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			where, args := "v.deleted_at is null", []any{}
			if q := c.query.Text("q"); q != "" {
				args = append(args, "%"+q+"%")
				where += " and (v.sku ilike $1 or v.name ilike $1)"
			}
			if v := c.query.Text("lowStock"); v == "true" || v == "1" {
				where += " and (k.on_hand - k.allocated) <= 3"
			}
			limit, offset := c.window()
			n := len(args)
			if rows, err = scan(ctx, tx, func(r *row) []any {
				return []any{&r.VariantID, &r.SKU, &r.Name, &r.ProductName, &r.OnHand, &r.Allocated, &r.Incoming, &r.BackorderLabel, &r.Available, &r.ShipsNow}
			}, `select v.id::text, v.sku, v.name, p.name, k.on_hand, k.allocated, k.incoming, v.backorder_label,
				coalesce(k.on_hand, 0) + coalesce(k.incoming, 0) - coalesce(k.allocated, 0), greatest(coalesce(k.on_hand, 0) - coalesce(k.allocated, 0), 0)
				from product_variant v left join stock k on k.variant_id = v.id join product p on p.id = v.product_id where `+where+`
				order by coalesce(k.on_hand, 0) - coalesce(k.allocated, 0), v.id limit $`+quantity(n+1)+` offset $`+quantity(n+2), append(args[:n:n], limit, offset)...); err != nil {
				return err
			}
			return tx.QueryRow(ctx, "select count(*) from product_variant v left join stock k on k.variant_id = v.id where "+where, args...).Scan(&total)
		})
		if err != nil {
			return err
		}
		return c.list(rows, total)
	})
}
