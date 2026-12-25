// Package fulfiltest holds the stories that hold the fulfilment and warehouse routes against the TypeScript engine, and
// puts those routes together for them. Only tests import it.
package fulfiltest

import (
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/accounttest"
	"github.com/Orthic-Labs/sellright/engine/internal/admincatalog"
	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	"github.com/Orthic-Labs/sellright/engine/internal/cart"
	"github.com/Orthic-Labs/sellright/engine/internal/checkout"
	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/fulfilment"
	"github.com/Orthic-Labs/sellright/engine/internal/fulfilment/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/nmi"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/manifest"
	"github.com/Orthic-Labs/sellright/engine/internal/orderedit"
	"github.com/Orthic-Labs/sellright/engine/internal/payments"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	refundmail "github.com/Orthic-Labs/sellright/engine/internal/refunds/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/warehouse"
)

// nothing stands in for what these routes only tell afterwards.
type nothing struct{}

func (nothing) StockChanged(string, ...string)                        {}
func (nothing) ContentChanged(string, []string, *manifest.PurgeScope) {}
func (nothing) Reencode(context.Context, io.Reader, admincatalog.Web) (w admincatalog.WebP, err error) {
	return w, errors.New("no images here")
}

// The mails of an order edit are queued without their text, which nothing renders yet.
func (nothing) OrderUpdated(ctx context.Context, tx *tenancy.Tx, m orderedit.UpdatedMail) (bool, error) {
	return effects.EnqueueEmail(ctx, tx, effects.Email{Kind: "order_updated", Recipient: m.To, DedupeKey: m.DedupeKey})
}

func (nothing) BalanceDue(ctx context.Context, tx *tenancy.Tx, m orderedit.BalanceDueMail) (bool, error) {
	return effects.EnqueueEmail(ctx, tx, effects.Email{Kind: "order_balance_due", Recipient: m.To, DedupeKey: m.DedupeKey})
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// Extra mounts the fulfilment and warehouse routes, with the stock, return and edit routes that the stories need.
func Extra(p accounttest.Parts) (map[string]accounttest.Route, map[string]accounttest.Job, error) {
	text := func(name string) string { v, _ := p.Setting(name); return v }
	key := must(secrets.ParseKey(text("SELLRIGHT_MASTER_KEY")))
	endpoint := gateway.TestEndpoint{Env: "test", BaseURL: "http://127.0.0.1:9"} // no story reaches a payment provider
	stripes, nmis := must(stripe.New(p.DB, key, stripe.CredsFromEnv(p.Setting), endpoint)), must(nmi.New(p.Log, endpoint))
	policies := must(policy.NewRegistry(policy.Default()))
	credits := credit.New(p.Locker, p.Log)
	holds := must(reservation.New(p.DB, p.Locker, credits.ReleaseCancelledOrder, p.Log, policies.Projections()...))
	host := must(policy.NewHost(policies, p.Locker, holds))
	points := loyalty.New(p.Locker, func(ctx context.Context, tx *tenancy.Tx, m loyalty.PointsMail) error {
		_, err := effects.EnqueueEmail(ctx, tx, effects.Email{Kind: "points_earned", Recipient: m.To, DedupeKey: m.DedupeKey})
		return err
	})
	quiet := func(string) {}
	edits := must(orderedit.New(orderedit.Deps{DB: p.DB, Locker: p.Locker, Policies: host, Credit: credits, Loyalty: points, Mail: nothing{}, Auth: p.Sessions, StockChanged: quiet, Log: p.Log}))
	settle := must(settlement.New(settlement.Deps{DB: p.DB, Locker: p.Locker, Reservations: holds, Policies: host, Effects: must(effects.New(p.Mail)), Credit: checkout.SettledCredit{Service: credits},
		Rewards: checkout.SettledRewards{Service: points}, Edits: edits, Log: p.Log, StrictLockOrder: true}))
	accounts := gateway.NewAccounts(p.DB, key, "")
	back := must(refunds.New(refunds.Deps{DB: p.DB, Locker: p.Locker, Accounts: accounts, Providers: must(gateway.NewRegistry(stripes, nmis)), Reservations: holds, Settlement: settle, Loyalty: points,
		Mail: refundmail.New(p.Mail), Edits: edits, Auth: p.Sessions, Log: p.Log, StockChanged: quiet}))
	pay := must(payments.New(payments.Deps{DB: p.DB, Locker: p.Locker, Policies: host, Reservations: holds, Settlement: settle, Refunds: back, Accounts: accounts, Stripe: stripes, Endpoint: endpoint, NMI: nmis,
		Mail: refundmail.New(p.Mail), Edits: edits, Auth: p.Sessions, Limiter: p.Limiter, ClientIP: p.ClientIP, StoreFor: p.StoreFor, Log: p.Log}))
	if err := edits.Link(orderedit.Links{Settlement: settle, Refunds: back, RetireIntents: pay.CancelIntents}); err != nil {
		return nil, nil, err
	}
	carts := must(cart.New(cart.Deps{DB: p.DB, StoreFor: p.StoreFor, Auth: p.Sessions, Limiter: p.Limiter, ClientIP: p.ClientIP, Lifecycle: cart.Lifecycle{TTLDays: 30}, Locker: p.Locker, Loyalty: points,
		Reservations: holds, Stripe: pay, StockChanged: quiet}))
	ships := must(fulfilment.New(fulfilment.Deps{DB: p.DB, Locker: p.Locker, Policies: host, Reservations: holds, Settlement: settle, Loyalty: points, Stripe: pay, Cart: carts, Mail: mail.New(p.Mail),
		Auth: p.Sessions, StoreFor: p.StoreFor, Limiter: p.Limiter, ClientIP: p.ClientIP, Log: p.Log, StockChanged: quiet, DeliveredAfterDays: 10}))
	goods := must(admincatalog.New(admincatalog.Deps{DB: p.DB, Auth: p.Sessions, Publish: nothing{}, Cache: &cache.Service{}, Loyalty: points, Mail: p.Mail, Images: nothing{}, AssetDir: os.TempDir(),
		Limiter: p.Limiter, ClientIP: p.ClientIP, StoreChanged: quiet, IndexNow: p.HTTP.Do, Log: p.Log}))
	link := warehouse.ConfigFromLookup(p.Setting)
	depot := func(c *warehouse.Config) *warehouse.Service {
		return must(warehouse.New(c, warehouse.Deps{DB: p.DB, StoreBySlug: func(ctx context.Context, slug string) (*stores.Store, error) { return p.DB.StoreBySlug(ctx, slug) }, Auth: p.Sessions, HTTP: p.HTTP,
			Shipments: ships, Log: p.Log, StockChanged: quiet, ProductChanged: func(events.ProductChange) {}, Timeout: 1500 * time.Millisecond}))
	}
	routes := map[string]accounttest.Route{
		"PATCH /v1/admin/variants/{id}/stock":        goods.SetStock(),
		"PATCH /v1/admin/variants/{id}/incoming":     goods.SetIncoming(),
		"POST /v1/admin/variants/{id}/stock/receive": goods.ReceiveStock(),
		"POST /v1/admin/orders/{code}/refund":        back.RefundOrder,
		"POST /v1/admin/orders/{code}/returns":       back.OpenReturn,
		"GET /v1/admin/returns":                      back.ListReturns,
		"POST /v1/admin/returns/{id}/approve":        back.ApproveReturn,
		"POST /v1/admin/returns/{id}/reject":         back.RejectReturn,
		"POST /v1/admin/orders/{code}/edit/commit":   edits.CommitEdit,
	}
	for pattern, h := range ships.Routes() {
		routes[pattern] = h
	}
	for pattern, h := range depot(link).Routes() {
		routes[pattern] = h
	}
	pass := func(run func(ctx context.Context, s *warehouse.Service, now time.Time) (any, error)) accounttest.Job {
		return func(ctx context.Context, q url.Values) (any, error) {
			c := *link
			apply := q.Get("apply") == "1"
			c.OrdersApply, c.TrackingApply, c.StockApply, c.SendPrices = apply, apply, apply, q.Get("prices") == "1"
			if q.Get("since") == "none" {
				c.OrdersSince = nil
			}
			now := time.Now()
			if v := q.Get("now"); v != "" {
				now = must(time.Parse(time.RFC3339, v))
			}
			return run(ctx, depot(&c), now)
		}
	}
	return routes, map[string]accounttest.Job{
		"/deliver": func(ctx context.Context, q url.Values) (any, error) {
			r, err := ships.Deliver(ctx, q.Get("store"), fulfilment.Delivery{Apply: q.Get("apply") == "1", Days: must(strconv.ParseFloat(q.Get("days"), 64))})
			if err != nil {
				return nil, err
			}
			return struct {
				Count  int                         `json:"count"`
				Sample []fulfilment.DeliveredOrder `json:"sample"`
			}{r.Count, r.Sample}, nil
		},
		"/purge-cancelled": func(ctx context.Context, q url.Values) (any, error) {
			return purgeCancelled(ctx, p.DB, ships, must(strconv.ParseFloat(q.Get("hours"), 64)))
		},
		"/warehouse-orders": pass(func(ctx context.Context, s *warehouse.Service, now time.Time) (any, error) {
			return s.SendOrders(ctx, now)
		}),
		"/warehouse-tracking": pass(func(ctx context.Context, s *warehouse.Service, now time.Time) (any, error) {
			return s.PullTracking(ctx, now)
		}),
		"/warehouse-stock": pass(func(ctx context.Context, s *warehouse.Service, now time.Time) (any, error) {
			return s.SyncStock(ctx, now)
		}),
	}, nil
}

const cancelledAt = `coalesce((SELECT max(a.at) FROM audit_log a WHERE a.store_id = o.store_id AND a.entity = 'order' AND a.entity_id = o.id::text AND a.to_state = 'Cancelled'), o.updated_at)`

const expired = `o.store_id = $1 AND o.state = 'Cancelled' AND ` + cancelledAt + ` < $2 AND (o.metadata #> '{vendure,financialReconciliationV1}'::text[]) IS NULL
	AND coalesce((o.metadata->>'retainCancelled')::boolean, false) = false
	AND NOT EXISTS (SELECT 1 FROM payment p WHERE p.order_id = o.id AND p.state NOT IN ('Declined', 'Failed'))
	AND NOT EXISTS (SELECT 1 FROM payment_attempt pa WHERE pa.order_id = o.id AND pa.status NOT IN ('failed', 'cancelled'))
	AND NOT EXISTS (SELECT 1 FROM refund r WHERE r.order_id = o.id) AND NOT EXISTS (SELECT 1 FROM fulfillment f WHERE f.order_id = o.id)
	AND NOT EXISTS (SELECT 1 FROM dispute d WHERE d.order_id = o.id)`

// Eligible is the check of the job that clears out cancelled orders, for one order.
func Eligible(orderID string, cutoff time.Time) func(context.Context, *tenancy.Tx) (*time.Time, error) {
	return func(ctx context.Context, tx *tenancy.Tx) (*time.Time, error) {
		var at time.Time
		err := tx.QueryRow(ctx, "SELECT "+cancelledAt+` FROM "order" o WHERE o.id = $3 AND `+expired+" FOR UPDATE", tx.StoreID(), cutoff, orderID).Scan(&at)
		if tenancy.NoRows(err) {
			return nil, nil
		}
		return &at, err
	}
}

// purgeCancelled stands in for that job: it belongs to another package, which calls PurgeExpired as this does.
func purgeCancelled(ctx context.Context, db *tenancy.DB, s *fulfilment.Service, hours float64) (any, error) {
	list, err := db.Stores(ctx)
	if err != nil {
		return nil, err
	}
	out := struct {
		Purged  int `json:"purged"`
		Skipped int `json:"skipped"`
	}{}
	cutoff := time.Now().Add(-time.Duration(hours * float64(time.Hour)))
	for _, st := range list {
		var ids []string
		if err := db.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
			rows, err := tx.Query(ctx, `SELECT o.id::text FROM "order" o WHERE `+expired+" ORDER BY o.created_at LIMIT 100", tx.StoreID(), cutoff)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					return err
				}
				ids = append(ids, id)
			}
			return rows.Err()
		}); err != nil {
			return nil, err
		}
		for _, id := range ids {
			_, kept, _, err := s.PurgeExpired(ctx, st.ID, id, Eligible(id, cutoff), hours)
			if err != nil {
				return nil, err
			}
			if kept == "" {
				out.Purged++
			} else {
				out.Skipped++
			}
		}
	}
	return out, nil
}
