// Package fulfilment is what staff do with an order after it was placed: ship it, cancel it unpaid, take it by phone,
// trash or purge it, import its tracking numbers, print and export it.
//
// Every write to one order runs under that order's row lock, taken first, so two members of staff, an edit and a cancel
// on the same order run one after the other. Stock rows are then locked in ascending variant id, the order every writer of
// several stock rows keeps.
package fulfilment

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cart"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/fulfilment/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Stripe is what a cancelled or purged order needs from the payment side. *payments.Service is it.
type Stripe interface {
	// StripeDiscoverable is asked before a transaction: no I/O happens inside one.
	StripeDiscoverable(ctx context.Context, storeID string, config json.RawMessage) bool
	// CancelIntents is asked after the commit, and is best effort.
	CancelIntents(ctx context.Context, storeID, orderID, actor string) error
}

type Deps struct {
	DB           *tenancy.DB
	Locker       *locks.Locker
	Policies     *policy.Host
	Reservations *reservation.Service
	Settlement   *settlement.Service
	Loyalty      *loyalty.Service
	Stripe       Stripe
	Cart         *cart.Service
	Mail         *mail.Service
	Auth         *auth.Service
	StoreFor     func(*http.Request) (*stores.Store, error)
	Limiter      *ratelimit.Limiter
	ClientIP     func(*http.Request) string
	Log          *slog.Logger
	StockChanged func(storeSlug string) // called after the commit
	// DeliveredAfterDays is JOBS_AUTO_DELIVER_DAYS: how old a shipment is when it counts as delivered.
	DeliveredAfterDays float64
}

type Service struct{ Deps }

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Locker == nil || d.Policies == nil || d.Reservations == nil || d.Settlement == nil || d.Loyalty == nil || d.Stripe == nil || d.Cart == nil ||
		d.Mail == nil || d.Auth == nil || d.StoreFor == nil || d.Limiter == nil || d.ClientIP == nil || d.Log == nil || d.StockChanged == nil {
		return nil, errors.New("fulfilment: a dependency is missing")
	}
	if d.DeliveredAfterDays <= 0 {
		return nil, errors.New("fulfilment: DeliveredAfterDays must be positive")
	}
	return &Service{d}, nil
}

type handler = func(http.ResponseWriter, *http.Request) error

// Routes are the handlers by method and path. They expect the admin middleware in front of them.
func (s *Service) Routes() map[string]handler {
	return map[string]handler{
		"GET /v1/admin/orders":                      s.List,
		"GET /v1/admin/orders/tab-counts":           s.TabCounts,
		"GET /v1/admin/orders/{code}":               s.Show,
		"POST /v1/admin/orders/{code}/notes":        s.AddNote,
		"POST /v1/admin/orders/{code}/fulfill":      s.Fulfil,
		"POST /v1/admin/orders/{code}/fulfillments": s.FulfilLines,
		"POST /v1/admin/orders/bulk-fulfill":        s.FulfilMany,
		"POST /v1/admin/orders/{code}/cancel":       s.Cancel,
		"POST /v1/admin/orders/bulk-cancel":         s.CancelMany,
		"POST /v1/admin/orders/bulk-soft-delete":    s.Trash,
		"POST /v1/admin/orders/bulk-restore":        s.Restore,
		"POST /v1/admin/orders/bulk-purge":          s.Purge,
		"POST /v1/admin/draft-orders":               s.Draft,
		"PATCH /v1/admin/orders/{code}/lines":       s.EditLines,
		"GET /v1/admin/orders/{code}/invoice":       s.Invoice,
		"GET /v1/admin/orders/{code}/packing-slip":  s.PackingSlip,
		"GET /v1/admin/abandoned-carts":             s.AbandonedCarts,
		"POST /v1/admin/import-tracking/preview":    s.PreviewTracking,
		"POST /v1/admin/import-tracking":            s.ImportTracking,
		"GET /v1/admin/import-tracking/recent":      s.RecentImports,
		"GET /v1/admin/fulfillment/open-orders":     s.OpenOrders,
		"POST /v1/admin/jobs/auto-deliver":          s.DeliverNow,
		"GET /v1/admin/export/orders/columns":       s.ExportColumns,
		"GET /v1/admin/export/orders":               s.ExportCSV,
		"GET /v1/admin/export/orders.xlsx":          s.ExportXLSX,
		"GET /v1/admin/order-export/count":          s.CountExport,
		"GET /v1/admin/order-export":                s.ExportOrders,
		"POST /v1/shop/shipping-methods":            s.QuoteShipping,
	}
}

const isoTime = "2006-01-02T15:04:05.000Z"

func iso(t time.Time) string { return t.UTC().Format(isoTime) }

type access int

const (
	read access = iota
	write
	manage
)

// staff is who asks and for which store. permission "" asks for none.
func (s *Service) staff(r *http.Request, need access, permission string) (*auth.AdminPrincipal, *auth.StoreAccess, error) {
	admin, _, err := s.Auth.RequireAdmin(r)
	if err != nil {
		return nil, nil, err
	}
	st, err := auth.RequireStore(admin, r)
	if err != nil {
		return nil, nil, err
	}
	switch need {
	case write:
		err = auth.RequireWrite(st)
	case manage:
		err = auth.RequireManage(st)
	}
	if err == nil && permission != "" {
		err = auth.RequirePermission(st, permission)
	}
	return admin, st, err
}

// body checks a request before anybody is asked who they are, as the source does.
func body(r *http.Request, t reqin.Type) (*reqin.Object, error) {
	b, err := reqin.Body(r, t)
	return b, reqin.AdminError(err)
}

func fault(status int, message string) error { return httpx.NewError(status, "", message) }

// answer maps the refusals of the packages below to the admin API's envelope. Others pass.
func answer(w http.ResponseWriter, r *http.Request, err error) error {
	var short *stock.InsufficientOnHandError
	var unreconciled *reservation.ReconciliationRequiredError
	switch {
	case errors.As(err, &short):
		type detail struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			RequestID string `json:"requestId,omitempty"`
		}
		return httpx.WriteJSON(w, http.StatusConflict, struct {
			SKUs      []string `json:"skus"`
			OnHand    int64    `json:"onHand"`
			Requested int64    `json:"requested"`
			Error     detail   `json:"error"`
		}{[]string{short.SKU}, short.OnHand, short.Requested, detail{stock.InsufficientOnHandCode, short.Error(), httpx.RequestID(r.Context())}})
	case errors.As(err, &unreconciled):
		return httpx.NewError(http.StatusConflict, reservation.ReconciliationRequiredCode, unreconciled.Error())
	}
	return err
}

// order is a row of "order", as far as a member of staff's action needs it.
type order struct {
	id, code, currency string
	state              orderstate.State
	customerID         *string
	metadata, shipTo   json.RawMessage
	trashed            bool
}

func (o *order) shippable() bool { return o.state.InPaidLifecycle() }

// lockOrder reads the order for update, or returns nil when there is none. Take it before reading anything that decides
// the action.
func lockOrder(ctx context.Context, tx *tenancy.Tx, code string) (*order, error) {
	var o order
	err := tx.QueryRow(ctx, `SELECT id::text, code, currency, state::text, customer_id::text, metadata, shipping_address, deleted_at IS NOT NULL FROM "order"
		WHERE code = $1 AND store_id = $2 LIMIT 1 FOR UPDATE`, code, tx.StoreID()).
		Scan(&o.id, &o.code, &o.currency, &o.state, &o.customerID, &o.metadata, &o.shipTo, &o.trashed)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	return &o, err
}

// recipient is where the customer's mail goes: the address given at checkout, else the account's; "" = nowhere.
func (o *order) recipient(ctx context.Context, tx *tenancy.Tx) (string, error) {
	var m struct{ Contact struct{ Email any } }
	_ = json.Unmarshal(o.metadata, &m)
	to, _ := m.Contact.Email.(string)
	if to == "" && o.customerID != nil {
		if err := tx.QueryRow(ctx, "SELECT email FROM customer WHERE id = $1 AND store_id = $2", *o.customerID, tx.StoreID()).Scan(&to); err != nil && !tenancy.NoRows(err) {
			return "", err
		}
	}
	return auth.NormalizeEmail(to), nil
}

type line struct {
	id, sku, name                             string
	product, variantID                        *string
	quantity, fulfilled, cancelled, unitPrice int64
}

func (l *line) open() int64 { return l.quantity - l.fulfilled - l.cancelled }

// orderLines returns the lines as they lie in the table. Nothing a person sees may depend on it: see orders.InSavedOrder.
func orderLines(ctx context.Context, tx *tenancy.Tx, orderID string) ([]line, error) {
	rows, err := tx.Query(ctx, `SELECT id::text, variant_id::text, variant_sku, variant_name, product_name, quantity, fulfilled_qty, cancelled_qty, unit_price FROM order_line
		WHERE order_id = $1 AND store_id = $2`, orderID, tx.StoreID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []line
	for rows.Next() {
		var l line
		if err := rows.Scan(&l.id, &l.variantID, &l.sku, &l.name, &l.product, &l.quantity, &l.fulfilled, &l.cancelled, &l.unitPrice); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// lockStock locks the stock rows of the lines in the shared order. The rows are then changed line by line, in any order.
func lockStock(ctx context.Context, tx *tenancy.Tx, lines []line) error {
	var ids []string
	for _, l := range lines {
		if l.variantID != nil {
			ids = append(ids, *l.variantID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	_, err := locks.StockRowsInOrder(ctx, tx, ids)
	return err
}

type audit struct {
	actor, entity, id, action string
	row                       string // the entry's own id; "" = the database makes it
	from, to                  string // "" = NULL
	data                      any    // nil = NULL
}

func record(ctx context.Context, tx *tenancy.Tx, a audit) error {
	var data *string
	if a.data != nil {
		b, err := jsonx.Marshal(a.data)
		if err != nil {
			return err
		}
		s := string(b)
		data = &s
	}
	_, err := tx.Exec(ctx, `INSERT INTO audit_log (id, store_id, actor, entity, entity_id, action, from_state, to_state, data)
		VALUES (coalesce(nullif($9, '')::uuid, gen_random_uuid()), $1, $2, $3, $4, $5, nullif($6, ''), nullif($7, ''), $8::text::jsonb)`,
		tx.StoreID(), a.actor, a.entity, a.id, a.action, a.from, a.to, data, a.row)
	return err
}

func storeConfig(ctx context.Context, tx *tenancy.Tx) (config json.RawMessage, err error) {
	err = tx.QueryRow(ctx, "SELECT config FROM store WHERE id = $1 LIMIT 1", tx.StoreID()).Scan(&config)
	return config, err
}

// discoverable is settled before the transaction that needs it.
func (s *Service) discoverable(ctx context.Context, storeID string) (bool, error) {
	var config json.RawMessage
	err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		config, err = storeConfig(ctx, tx)
		return err
	})
	return err == nil && s.Stripe.StripeDiscoverable(ctx, storeID, config), err
}

// inOrderSet runs fn under the order's lock set. found is false when no order has the code. With pay it first takes the
// lock a payment of this order holds, so that a cancel waits for a payment under way.
func (s *Service) inOrderSet(ctx context.Context, storeID, code string, pay bool, fn func(context.Context, *tenancy.Tx, *locks.Held, *order) error) (found bool, err error) {
	id, found, err := locks.OrderIDByCode(ctx, s.DB, storeID, code)
	if err != nil || !found {
		return false, err
	}
	run := func(ctx context.Context) error {
		return s.Locker.WithLockedSet(ctx, storeID, []locks.Subject{locks.OrderSubject{OrderID: id}}, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) error {
			o, err := lockOrder(ctx, tx, code)
			if err != nil {
				return err
			}
			if found = o != nil; !found {
				return nil
			}
			return fn(ctx, tx, held, o)
		})
	}
	if pay {
		return found, s.DB.WithAdvisoryLocks(ctx, []string{"pay:" + storeID + ":" + code}, run)
	}
	err = run(ctx)
	return found, err
}

// result is one order of a bulk request.
type result struct {
	Code        string `json:"code"`
	OK          bool   `json:"ok"`
	Fulfillment string `json:"fulfillment,omitempty"`
	Error       string `json:"error,omitempty"`
	ErrorCode   string `json:"errorCode,omitempty"`
}

func writeResults(w http.ResponseWriter, list []result) error {
	out := struct {
		Results   []result `json:"results"`
		Succeeded int      `json:"succeeded"`
		Skipped   int      `json:"skipped"`
	}{Results: list}
	for _, r := range list {
		if r.OK {
			out.Succeeded++
		}
	}
	out.Skipped = len(list) - out.Succeeded
	return httpx.WriteJSON(w, http.StatusOK, out)
}

func unreconciled(code string) result {
	return result{Code: code, Error: (&reservation.ReconciliationRequiredError{}).Error(), ErrorCode: reservation.ReconciliationRequiredCode}
}

// distinct keeps the first of each value.
func distinct(list []any) []string {
	seen, out := map[string]bool{}, []string{}
	for _, v := range list {
		if s, _ := v.(string); !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func codes(limit int64) reqin.Type {
	return reqin.Array(reqin.String(reqin.Min(1)), reqin.Min(1), reqin.Max(limit))
}

func pathValue(r *http.Request, name string) string { return shopreq.Param(r, name) }

// newID is a random (version 4) row id.
func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand never fails
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func field(name string, t reqin.Type) reqin.Field { return reqin.Field{Name: name, Type: t} }
