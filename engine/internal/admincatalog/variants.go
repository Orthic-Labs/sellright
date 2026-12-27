package admincatalog

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

func quantity(n int) string { return strconv.Itoa(n) }

const stockMax = 100_000_000

var (
	fulfilment  = reqin.Enum("physical", "digital_download", "license", "update_pass")
	seats       = reqin.Int(reqin.AtLeast(1), reqin.AtMost(100))
	optionalDay = reqin.Nullish(reqin.Int(reqin.Positive(), reqin.AtMost(36500)))
	label       = reqin.Nullish(reqin.String(reqin.Max(255)))
	nullAmount  = reqin.Nullish(amount)
	preOrder    = reqin.Nullish(reqin.Int(reqin.AtLeast(0)))

	errLabel       = coded(http.StatusBadRequest, "BACKORDER_LABEL_REQUIRED", "backorderLabel", "a non-empty backorderLabel is required when incoming is above zero")
	errUnsupported = coded(http.StatusBadRequest, "BACKORDER_UNSUPPORTED", "incoming", "only physical, non-pre-order variants can have incoming stock")
)

// backorderLabel is nil for a label that would show nothing.
func backorderLabel(raw *string) *string {
	if raw == nil {
		return nil
	}
	if s := stock.NormalizeBackorderLabel(*raw); s != "" {
		return &s
	}
	return nil
}

// CreateVariant is POST /v1/admin/products/{id}/variants. Only a physical variant gets a stock row.
func (s *Service) CreateVariant() Handler {
	count := reqin.Default(reqin.Int(reqin.AtLeast(0), reqin.AtMost(stockMax)), int64(0))
	body := reqin.Shape(field("sku", text(1, 100)), field("name", text(1, 255)), field("price", amount), field("salePrice", nullAmount), field("isPreOrder", reqin.Default(reqin.Bool(), false)),
		field("preOrderPrice", preOrder), field("shipDate", reqin.Nullish(zoned)), field("shipDateLabel", label), field("onHand", count), field("incoming", count), field("backorderLabel", label),
		field("fulfillmentType", reqin.Default(fulfilment, "physical")), field("appKey", label), field("artifactKey", reqin.Nullish(reqin.String(reqin.Max(1024)))),
		field("licenseSeats", reqin.Default(seats, int64(1))), field("licenseDurationDays", optionalDay), field("updatesDurationDays", optionalDay), field("metafields", free))
	return s.route(writing("id", body), func(c *call) error {
		b, shown := c.body, backorderLabel(c.body.Ptr("backorderLabel"))
		physical := b.Text("fulfillmentType") == "physical"
		if b.Int("incoming") > 0 && shown == nil {
			return errLabel
		}
		if b.Int("incoming") > 0 && (!physical || b.Flag("isPreOrder")) {
			return errUnsupported
		}
		shipDate, err := c.instant("shipDate")
		if err != nil {
			return err
		}
		var metafields any
		if b.Has("shipDateLabel") {
			metafields = append(without(b.Object("metafields"), "shipDateLabel"), kv("shipDateLabel", b.Value("shipDateLabel")))
		} else {
			metafields = b.Value("metafields")
		}
		meta, err := jsonOrNil(metafields)
		if err != nil {
			return err
		}
		var id string
		err = s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			if err := requireRow(ctx, tx, liveProduct, c.id); err != nil {
				return err
			}
			if taken, err := exists(ctx, tx, "select 1 from product_variant where sku = $1 limit 1", b.Text("sku")); err != nil || taken {
				return orElse(err, refuse(http.StatusConflict, "sku already exists: "+b.Text("sku")))
			}
			if err := tx.QueryRow(ctx, `insert into product_variant (store_id, product_id, sku, name, price, sale_price, is_pre_order, pre_order_price, ship_date, fulfillment_type, app_key, artifact_key,
				license_seats, license_duration_days, updates_duration_days, backorder_label, metafields)
				values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::text::fulfillment_type, $11, $12, $13, $14, $15, $16, $17::text::jsonb) returning id::text`,
				tx.StoreID(), c.id, b.Text("sku"), b.Text("name"), b.Int("price"), b.Value("salePrice"), b.Flag("isPreOrder"), b.Value("preOrderPrice"), shipDate, b.Text("fulfillmentType"),
				b.Ptr("appKey"), b.Ptr("artifactKey"), b.Int("licenseSeats"), b.Value("licenseDurationDays"), b.Value("updatesDurationDays"), shown, meta).Scan(&id); err != nil {
				return err
			}
			if physical {
				if _, err := tx.Exec(ctx, "insert into stock (variant_id, store_id, on_hand, incoming, allocated) values ($1, $2, $3, $4, 0)", id, tx.StoreID(), b.Int("onHand"), b.Int("incoming")); err != nil {
					return err
				}
				if b.Int("onHand") > 0 { // the row names no actor, as in the source
					if _, err := tx.Exec(ctx, "insert into stock_movement (store_id, variant_id, delta, reason) values ($1, $2, $3, 'admin_create')", tx.StoreID(), id, b.Int("onHand")); err != nil {
						return err
					}
				}
			}
			if err := c.audit(ctx, tx, "variant", id, "create", obj{kv("sku", b.Text("sku"))}); err != nil {
				return err
			}
			return s.productChanged(ctx, tx, c.id)
		})
		if err != nil {
			return found(err, "product not found")
		}
		if physical {
			s.Publish.StockChanged(c.st.Slug)
		}
		return c.ok(obj{kv("id", id)})
	})
}

var variantColumns = []column{{"price", "price", ""}, {"salePrice", "sale_price", ""}, {"isPreOrder", "is_pre_order", ""}, {"preOrderPrice", "pre_order_price", ""},
	{"compareAtPrice", "compare_at_price", ""}, {"cost", "cost", ""}, {"barcode", "barcode", ""}, {"weightG", "weight_g", ""}, {"dimensions", "dimensions", "::text::jsonb"},
	{"enabled", "enabled", ""}, {"fulfillmentType", "fulfillment_type", "::text::fulfillment_type"}, {"appKey", "app_key", ""}, {"artifactKey", "artifact_key", ""},
	{"licenseSeats", "license_seats", ""}, {"licenseDurationDays", "license_duration_days", ""}, {"updatesDurationDays", "updates_duration_days", ""}}

// reservePreOrders sets stock aside for what was sold as a pre-order and has not shipped. A pre-order reserves nothing, but
// from here on the variant sells from stock, and shipping or cancelling those units releases them like any others. It only
// ever raises the reservation. Imported orders never reserved here.
func reservePreOrders(ctx context.Context, tx *tenancy.Tx, variantID string) error {
	_, err := tx.Exec(ctx, `update stock set allocated = greatest(allocated, (select coalesce(sum(l.quantity - l.fulfilled_qty - l.cancelled_qty), 0)::int
			from order_line l join "order" o on o.id = l.order_id where l.variant_id = $1 and l.quantity > l.fulfilled_qty + l.cancelled_qty and o.deleted_at is null
			and o.state in ('PendingPayment', 'Paid', 'PartiallyRefunded') and o.metadata->'vendure' is null))
		where variant_id = $1 and store_id = $2`, variantID, tx.StoreID())
	return err
}

// UpdateVariant is PATCH /v1/admin/variants/{id}.
func (s *Service) UpdateVariant() Handler {
	body := reqin.Shape(field("price", reqin.Optional(amount)), field("salePrice", nullAmount), field("isPreOrder", reqin.Optional(reqin.Bool())), field("preOrderPrice", preOrder),
		field("shipDate", reqin.Nullish(zoned)), field("shipDateLabel", label), field("backorderLabel", label), field("compareAtPrice", nullAmount), field("cost", nullAmount),
		field("barcode", nullText), field("weightG", preOrder), field("dimensions", free), field("metafields", free), field("enabled", reqin.Optional(reqin.Bool())),
		field("fulfillmentType", reqin.Optional(fulfilment)), field("appKey", nullText), field("artifactKey", nullText), field("licenseSeats", reqin.Optional(seats)),
		field("licenseDurationDays", optionalDay), field("updatesDurationDays", optionalDay), field("expectedUpdatedAt", reqin.Optional(dateTime)))
	return s.route(writing("id", body), func(c *call) error {
		b := c.body
		relabel, shown := b.Has("backorderLabel"), backorderLabel(b.Ptr("backorderLabel"))
		var updated time.Time
		err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			// The stock row is locked before the variant, the order the incoming route takes, so that the two cannot deadlock.
			endsPreOrder := b.Has("isPreOrder") && !b.Flag("isPreOrder")
			if relabel || endsPreOrder {
				rows, err := locks.StockRowsInOrder(ctx, tx, []string{c.id})
				if err != nil {
					return err
				}
				if relabel && shown == nil && len(rows) > 0 && rows[0].Incoming > 0 {
					return coded(http.StatusBadRequest, "BACKORDER_LABEL_REQUIRED", "backorderLabel", "backorderLabel cannot be cleared while incoming stock is above zero")
				}
			}
			var wasPreOrder bool
			err := tx.QueryRow(ctx, "select updated_at, is_pre_order from product_variant where id = $1 for update", c.id).Scan(&updated, &wasPreOrder)
			if tenancy.NoRows(err) {
				return errMissing
			}
			if err != nil {
				return err
			}
			if old, err := c.stale(updated); err != nil || old {
				return orElse(err, refuse(http.StatusConflict, "Variant changed since you opened it"))
			}
			sets, args, err := changes(b, variantColumns, []any{c.id})
			if err != nil {
				return err
			}
			bind := func(name string, v any, cast string) {
				args = append(args, v)
				sets = append(sets, name+" = $"+quantity(len(args))+cast)
			}
			if b.Has("shipDate") {
				at, err := c.instant("shipDate")
				if err != nil {
					return err
				}
				bind("ship_date", at, "")
			}
			if relabel {
				bind("backorder_label", shown, "")
			}
			meta, err := jsonOrNil(b.Value("metafields"))
			if err != nil {
				return err
			}
			if b.Has("shipDateLabel") { // the label lives in metafields and is merged into those sent, or those stored
				base := "metafields"
				if b.Has("metafields") {
					if base = "'{}'::jsonb"; meta != nil {
						args = append(args, *meta)
						base = "$" + quantity(len(args)) + "::text::jsonb"
					}
				}
				raw, err := jsonx.Marshal(obj{kv("shipDateLabel", b.Value("shipDateLabel"))})
				if err != nil {
					return err
				}
				args = append(args, string(raw))
				sets = append(sets, "metafields = coalesce("+base+", '{}'::jsonb) || $"+quantity(len(args))+"::text::jsonb")
			} else if b.Has("metafields") {
				bind("metafields", meta, "::text::jsonb")
			}
			if err := tx.QueryRow(ctx, "update product_variant set "+strings.Join(append(sets, "updated_at = now()"), ", ")+" where id = $1 returning updated_at", args...).Scan(&updated); err != nil {
				return err
			}
			if endsPreOrder && wasPreOrder {
				if err := reservePreOrders(ctx, tx, c.id); err != nil {
					return err
				}
			}
			data := without(b, "expectedUpdatedAt", "backorderLabel")
			if relabel {
				data.Add("backorderLabel", shown)
			}
			if err := c.audit(ctx, tx, "variant", c.id, "update", data); err != nil {
				return err
			}
			return s.variantOffered(ctx, tx, c.id)
		})
		if err != nil {
			return found(err, "variant not found")
		}
		return c.ok(obj{kv("id", c.id), kv("updatedAt", jsval.ISO(updated))})
	})
}

// DeleteVariant is DELETE /v1/admin/variants/{id}.
func (s *Service) DeleteVariant() Handler {
	return s.route(writing("id", nil), func(c *call) error {
		err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			if err := requireRow(ctx, tx, "select 1 from product_variant where id = $1 and deleted_at is null limit 1", c.id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "update product_variant set deleted_at = $2, enabled = false where id = $1", c.id, s.nowMS()); err != nil {
				return err
			}
			if err := c.audit(ctx, tx, "variant", c.id, "delete", nil); err != nil {
				return err
			}
			return s.variantOffered(ctx, tx, c.id)
		})
		if err != nil {
			return found(err, "variant not found")
		}
		return c.ok(obj{kv("id", c.id)})
	})
}
