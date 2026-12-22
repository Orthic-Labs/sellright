package warehouse

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/fulfilment"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type Deps struct {
	DB *tenancy.DB
	// StoreBySlug must read the store's row, not a cached copy.
	StoreBySlug  func(ctx context.Context, slug string) (*stores.Store, error)
	Auth         *auth.Service
	HTTP         Doer
	Shipments    *fulfilment.Service
	Log          *slog.Logger
	StockChanged func(storeSlug string) // called after the commit
	// ProductChanged publishes a product whose stock the warehouse changed, after the commit.
	ProductChanged func(events.ProductChange)
	// Timeout of one call to the warehouse; 0 is 30 seconds.
	Timeout time.Duration
}

// Service runs the three passes. It keeps no state: what is known about an order is on the order, so a restart loses
// nothing.
type Service struct {
	Deps
	cfg *Config // nil: the link is not set up
}

func New(cfg *Config, d Deps) (*Service, error) {
	if d.DB == nil || d.StoreBySlug == nil || d.Auth == nil || d.HTTP == nil || d.Shipments == nil || d.Log == nil || d.StockChanged == nil || d.ProductChanged == nil {
		return nil, errors.New("warehouse: a dependency is missing")
	}
	return &Service{Deps: d, cfg: cfg}, nil
}

func (s *Service) client() *client { return &client{Config: *s.cfg, http: s.HTTP, timeout: s.Timeout} }

// store is nil when the link is off or its store does not exist.
func (s *Service) store(ctx context.Context) (*stores.Store, error) {
	if s.cfg == nil {
		return nil, nil
	}
	st, err := s.StoreBySlug(ctx, s.cfg.StoreSlug)
	if err == nil && st == nil {
		s.Log.Error("warehouse sync: store not found", "slug", s.cfg.StoreSlug)
	}
	return st, err
}

const (
	maxTries     = 8
	maxBackoff   = 6 * time.Hour
	sentStatus   = "sent"     // the warehouse holds the order
	asking       = "unknown"  // a send had no clear answer, or has not ended
	refusedState = "rejected" // the warehouse refused it, or it could not be built: a person must act
	failedState  = "failed"   // still unknown after maxTries: a person must act
)

func backoff(tries int) time.Duration {
	return min(time.Duration(5*math.Pow(2, float64(max(0, tries-1))))*time.Minute, maxBackoff)
}

// sending is an order's state at the warehouse, kept in its metadata under "veracore".
type sending struct {
	Status  string  `json:"status"`
	Tries   int     `json:"tries"`
	At      string  `json:"at"`
	NextAt  string  `json:"nextAt,omitempty"`
	OrderID *string `json:"orderId,omitempty"`
	Detail  string  `json:"detail,omitempty"`
}

func iso(t time.Time) string { return jsval.ISO(t) }

func unanswered(tries int, now time.Time, detail string) sending {
	if tries >= maxTries {
		return sending{Status: failedState, Tries: tries, At: iso(now), Detail: detail}
	}
	return sending{Status: asking, Tries: tries, At: iso(now), NextAt: iso(now.Add(backoff(tries))), Detail: detail}
}

// notHeld skips the orders a person has put on hold.
const notHeld = `coalesce(o.metadata->>'warehouseHold', 'false') <> 'true'`

// due: paid with real money and none of it test money, placed since $2, not a pre-order, not held or mapped to an order
// already at the warehouse, nothing shipped yet and something left, and never sent or due for another look at $3.
const due = `o.store_id = $1 AND o.state IN ('Paid', 'PartiallyRefunded') AND o.deleted_at IS NULL AND NOT o.is_demo AND NOT o.is_pre_order
	AND o.placed_at IS NOT NULL AND o.placed_at >= $2 AND ` + notHeld + ` AND nullif(btrim(o.metadata->>'warehouseOrderId'), '') IS NULL
	AND EXISTS (SELECT 1 FROM payment_attempt pa WHERE pa.order_id = o.id AND pa.status = 'settled' AND pa.mode = 'live')
	AND NOT EXISTS (SELECT 1 FROM payment_attempt pa WHERE pa.order_id = o.id AND pa.status = 'settled' AND pa.mode = 'test')
	AND NOT EXISTS (SELECT 1 FROM fulfillment f WHERE f.order_id = o.id)
	AND EXISTS (SELECT 1 FROM order_line l WHERE l.order_id = o.id AND l.quantity - l.cancelled_qty - l.fulfilled_qty > 0)
	AND (o.metadata->'veracore' IS NULL OR (o.metadata->'veracore'->>'status' = 'unknown' AND (o.metadata->'veracore'->>'nextAt')::timestamptz <= $3))`

// Sent is the outcome of a pass of SendOrders.
type Sent struct {
	Sent      int `json:"sent"`
	Unknown   int `json:"unknown"`
	Rejected  int `json:"rejected"`
	WouldSend int `json:"wouldSend"`
}

type dueOrder struct {
	id, code, before string
	tries            int
}

// SendOrders sends the orders that are due, at most 25.
func (s *Service) SendOrders(ctx context.Context, now time.Time) (out Sent, err error) {
	st, err := s.store(ctx)
	if err != nil || st == nil || s.cfg.OrdersSince == nil {
		return out, err
	}
	var list []dueOrder
	if err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, `SELECT o.id::text, o.code, coalesce((o.metadata->'veracore'->>'tries')::int, 0), coalesce(o.metadata->'veracore'->>'status', '') FROM "order" o
			WHERE `+due+` ORDER BY o.placed_at LIMIT 25`, tx.StoreID(), *s.cfg.OrdersSince, now)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var o dueOrder
			if err := rows.Scan(&o.id, &o.code, &o.tries, &o.before); err != nil {
				return err
			}
			list = append(list, o)
		}
		return rows.Err()
	}); err != nil {
		return out, err
	}
	c := s.client()
	if !s.cfg.OrdersApply {
		found := map[presence][]string{}
		for _, o := range list {
			p, _, _ := c.look(ctx, o.code)
			found[p] = append(found[p], o.code)
		}
		if out.WouldSend = len(found[missing]); len(list) > 0 {
			s.Log.Info("warehouse orders: dry run, set VERACORE_ORDERS_APPLY=1 to send", "store", st.Slug, "wouldSend", found[missing], "alreadyThere", found[held], "couldNotCheck", found[unclear])
		}
		return out, nil
	}
	for _, o := range list {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		state, err := s.sendOne(ctx, c, st.ID, o, now)
		if err != nil {
			return out, err
		}
		if state == nil {
			continue
		}
		switch state.Status {
		case sentStatus:
			out.Sent++
		case asking:
			out.Unknown++
		default:
			out.Rejected++
		}
		s.Log.Info("warehouse order", "store", st.Slug, "order", o.code, "status", state.Status, "detail", state.Detail)
	}
	return out, nil
}

// sendOne returns nil when the order stopped being due since the list was read.
func (s *Service) sendOne(ctx context.Context, c *client, storeID string, o dueOrder, now time.Time) (*sending, error) {
	tries := o.tries + 1
	f, err := s.claim(ctx, storeID, o, unanswered(min(tries, maxTries-1), now, "the send did not finish"), now)
	if err != nil || f == nil {
		return nil, err
	}
	state := sending{Status: sentStatus, Tries: tries, At: iso(now)}
	switch p, _, _ := c.look(ctx, f.code); p {
	case held:
		state.OrderID, state.Detail = &f.code, "already in VeraCore, not sent again"
		if o.before == asking {
			state.Detail = "found in VeraCore after an unanswered send"
		}
	case unclear:
		state = unanswered(tries, now, "could not confirm whether VeraCore holds this order")
	case missing:
		request, refusal := c.addOrder(f)
		if refusal != "" {
			state.Status, state.Detail = refusedState, refusal
			break
		}
		result, id, detail := c.send(ctx, request)
		switch result {
		case accepted:
			if id == "" {
				id = f.code
			}
			state.OrderID = &id
		case rejected:
			state.Status, state.Detail = refusedState, detail
		default:
			state = unanswered(tries, now, detail)
		}
	}
	// The request may have been made: record what became of it even when the process is asked to stop.
	return &state, s.save(context.WithoutCancel(ctx), storeID, o.id, "veracore", state)
}

// claim marks a due order as being sent and reads it, or returns nil when it is not due any more: held, shipped or
// cancelled meanwhile, or claimed by another process. The mark is committed before the warehouse hears of the order, so a
// crash leaves an order that is looked up before it could be sent again.
func (s *Service) claim(ctx context.Context, storeID string, o dueOrder, mark sending, now time.Time) (f *facts, err error) {
	b, err := jsonx.Marshal(mark)
	if err != nil {
		return nil, err
	}
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		n, err := tx.Exec(ctx, `UPDATE "order" o SET metadata = jsonb_set(coalesce(o.metadata, '{}'::jsonb), '{veracore}', $4::text::jsonb) WHERE o.id = $5 AND `+due,
			tx.StoreID(), *s.cfg.OrdersSince, now, string(b), o.id)
		if err != nil || n == 0 {
			return err
		}
		f, err = loadFacts(ctx, tx, o.id)
		return err
	})
	return f, err
}

func loadFacts(ctx context.Context, tx *tenancy.Tx, orderID string) (*facts, error) {
	var f facts
	var metadata, address json.RawMessage
	var account, methodCode, methodName *string
	if err := tx.QueryRow(ctx, `SELECT o.code, o.metadata, o.shipping_address, o.shipping_method_code, o.shipping_method_name, o.shipping_total, c.email
		FROM "order" o LEFT JOIN customer c ON c.id = o.customer_id WHERE o.id = $1 AND o.store_id = $2`, orderID, tx.StoreID()).
		Scan(&f.code, &metadata, &address, &methodCode, &methodName, &f.shipping, &account); err != nil {
		return nil, err
	}
	f.address, _ = jsval.Parse(address).(map[string]any)
	f.methodCode, f.methodName = text(methodCode), text(methodName)
	var given bool
	if f.email, given = jsval.Text(jsval.Get(jsval.Parse(metadata), "contact", "email")); !given {
		f.email = text(account)
	}
	rows, err := tx.Query(ctx, `SELECT variant_sku, quantity - cancelled_qty - fulfilled_qty, quantity - edit_removed_qty, line_total FROM order_line WHERE order_id = $1 AND store_id = $2 ORDER BY id`, orderID, tx.StoreID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var l parcelLine
		var sku *string
		var billed, total int64
		if err := rows.Scan(&sku, &l.quantity, &billed, &total); err != nil {
			return nil, err
		}
		if l.sku = text(sku); billed > 0 {
			l.unitPrice = float64(total) / float64(billed)
		}
		f.lines = append(f.lines, l)
	}
	return &f, rows.Err()
}

func text(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// save writes one key of an order's metadata and leaves the others.
func (s *Service) save(ctx context.Context, storeID, orderID, key string, v any) error {
	b, err := jsonx.Marshal(v)
	if err != nil {
		return err
	}
	return s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE "order" SET metadata = jsonb_set(coalesce(metadata, '{}'::jsonb), ARRAY[$3::text], $4::text::jsonb) WHERE id = $1 AND store_id = $2`, orderID, tx.StoreID(), key, string(b))
		return err
	})
}

// warehouseID is the order to read there: the one a person mapped, for an order the warehouse holds under another id.
func warehouseID(code string, mapped *string) string {
	if m := jsnum.Trim(text(mapped)); m != "" {
		return m
	}
	return code
}
