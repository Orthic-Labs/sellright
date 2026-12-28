// Package paytest drives the payment, refund, webhook and dispute routes of two engines through the same shopper, staff
// and provider actions and compares everything they leave behind. Only tests import it.
package paytest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/contract"
	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	letters "github.com/Orthic-Labs/sellright/engine/internal/delivery/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/disputes"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/nmi"
	sezzlegate "github.com/Orthic-Labs/sellright/engine/internal/gateway/sezzle"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/orderedit"
	"github.com/Orthic-Labs/sellright/engine/internal/payments"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement/settletest"
	"github.com/Orthic-Labs/sellright/engine/internal/sezzle"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/subscriptions"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/webhooks"
)

var parameter = regexp.MustCompile(`\{([A-Za-z]+)\}`)

type ledger struct {
	*credit.Service
	points *loyalty.Service
}

func (l ledger) RedeemAfterSettlement(ctx context.Context, tx *tenancy.Tx, in settlement.CreditRedemption) (*settlement.CreditReconciliation, error) {
	var a credit.Allocation
	for id, cents := range in.Allocation {
		a = append(a, credit.LineUnits{OrderLineID: id, Cents: cents})
	}
	slices.SortFunc(a, func(x, y credit.LineUnits) int {
		if x.OrderLineID < y.OrderLineID {
			return -1
		}
		return 1
	})
	if _, failed := l.Service.RedeemAfterSettlement(ctx, tx, in.OrderID, in.AppliedAmount, a); failed != nil {
		return &settlement.CreditReconciliation{OrderID: in.OrderID, ErrorCode: failed.ErrorCode}, nil
	}
	return nil, nil
}

func (l ledger) PostPaidOrderRewards(ctx context.Context, tx *tenancy.Tx, in settlement.PaidOrderRewards) error {
	_, _, err := l.points.PostPaidOrderRewards(ctx, tx, in.OrderID, in.PaidAt, loyalty.StoreFacts{Name: in.StoreName, Currency: in.StoreCurrency, Config: in.StoreConfig})
	return err
}

func (l ledger) SettleDeferredEditEarn(ctx context.Context, tx *tenancy.Tx, orderID string) error {
	_, err := l.points.SettleDeferredEarn(ctx, tx, orderID)
	return err
}

// Serve runs the Go engine's routes as a process until it is killed. It reads the variables the TypeScript server reads.
func Serve() error {
	ctx := context.Background()
	env := func(k string) (string, bool) { return os.LookupEnv(k) }
	get := os.Getenv
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg, err := config.FromLookup(env)
	if err != nil {
		return err
	}
	db, err := tenancy.Open(ctx, cfg, log)
	if err != nil {
		return err
	}
	key, err := secrets.ParseKey(get("SELLRIGHT_MASTER_KEY"))
	if err != nil {
		return err
	}
	endpoint := gateway.TestEndpoint{Env: "test", BaseURL: get("PAY_FAKE")}
	creds := stripe.CredsFromEnv(env)
	stripes, err := stripe.New(db, key, creds, endpoint)
	if err != nil {
		return err
	}
	nmis, err := nmi.New(log, endpoint)
	if err != nil {
		return err
	}
	sezzles, err := sezzlegate.New(endpoint)
	if err != nil {
		return err
	}
	registry, err := gateway.NewRegistry(stripes, nmis, sezzles)
	if err != nil {
		return err
	}
	policies, err := policy.NewRegistry(policy.Default(), settletest.Scripted("alpha"), settletest.Scripted("beta"))
	if err != nil {
		return err
	}
	locker := locks.New(db, policies.LockPlans()...)
	credits := credit.New(locker, log)
	holds, err := reservation.New(db, locker, credits.ReleaseCancelledOrder, log, policies.Projections()...)
	if err != nil {
		return err
	}
	host, err := policy.NewHost(policies, locker, holds)
	if err != nil {
		return err
	}
	fxConfig := effects.Config{StorefrontURL: get("STOREFRONT_URL"), SMTPFrom: get("SMTP_FROM"), AdminSessionIdleHours: 12}
	fx, err := effects.New(fxConfig)
	if err != nil {
		return err
	}
	letters := letters.New(fxConfig)
	points := loyalty.New(locker, letters.Points)
	l := ledger{credits, points}
	authConfig, err := auth.ConfigFromLookup(env)
	if err != nil {
		return err
	}
	sessions := auth.New(authConfig, db, log)
	edits, err := orderedit.New(orderedit.Deps{DB: db, Locker: locker, Policies: host, Credit: credits, Loyalty: points, Mail: letters, Auth: sessions, StockChanged: func(string) {}, Log: log})
	if err != nil {
		return err
	}
	settle, err := settlement.New(settlement.Deps{DB: db, Locker: locker, Reservations: holds, Policies: host, Effects: fx, Credit: l, Rewards: l, Edits: edits, Log: log, StrictLockOrder: true})
	if err != nil {
		return err
	}
	limits, err := ratelimit.ConfigFromLookup(env)
	if err != nil {
		return err
	}
	limiter := ratelimit.New(limits, db)
	resolver := stores.NewResolver(db, false, "", nil)
	storeFor := func(r *http.Request) (*stores.Store, error) {
		return resolver.ForRequest(r.Context(), r.Header.Get("X-Store-Slug"), r.Header.Get("X-Forwarded-Host"), r.Host)
	}
	mails := mail.New(fxConfig)
	accounts := gateway.NewAccounts(db, key, get("GATEWAY_ACCOUNTS_JSON"))
	rf, err := refunds.New(refunds.Deps{DB: db, Locker: locker, Accounts: accounts, Providers: registry, Reservations: holds, Settlement: settle, Loyalty: points, Mail: mails, Edits: edits,
		Auth: sessions, Log: log})
	if err != nil {
		return err
	}
	pay, err := payments.New(payments.Deps{DB: db, Locker: locker, Policies: host, Reservations: holds, Settlement: settle, Refunds: rf, Accounts: accounts, Stripe: stripes, Endpoint: endpoint, NMI: nmis,
		Mail: mails, Edits: edits, Auth: sessions, Limiter: limiter, ClientIP: limits.ClientIP, StoreFor: storeFor, Log: log})
	if err != nil {
		return err
	}
	disputed, err := disputes.New(disputes.Deps{DB: db, Locker: locker, Accounts: accounts, Settlement: settle, Reservations: holds, Loyalty: points, Mail: mails, Auth: sessions, Log: log})
	if err != nil {
		return err
	}
	if err := edits.Link(orderedit.Links{Settlement: settle, Refunds: rf, RetireIntents: pay.CancelIntents}); err != nil {
		return err
	}
	hosted, err := sezzle.New(sezzle.Deps{DB: db, Locker: locker, Policies: host, Accounts: accounts, Client: sezzles, Payments: pay, Refunds: rf, Reservations: holds, Settlement: settle, Disputes: disputed,
		Mail: mails, Log: log})
	if err != nil {
		return err
	}
	billing, err := subscriptions.NewEvents(settle, locker)
	if err != nil {
		return err
	}
	hooks, err := webhooks.New(webhooks.Deps{Subscriptions: billing, DB: db, Locker: locker, Stripe: stripes, Env: creds, Payments: pay, Refunds: rf, Disputes: disputed, Settlement: settle, Reservations: holds, Mail: mails,
		Limiter: limiter, ClientIP: limits.ClientIP, Log: log})
	if err != nil {
		return err
	}
	mux := chi.NewRouter()
	var table []auth.Route
	var builtin []string
	for pattern, h := range map[string]func(http.ResponseWriter, *http.Request) error{
		"POST /v1/shop/orders/{code}/pay":                                          pay.Pay,
		"POST /v1/shop/orders/{code}/payment-intent":                               pay.CreateIntent,
		"POST /v1/shop/orders/{code}/payment/refresh":                              pay.Refresh,
		"POST /v1/shop/orders/{code}/gateway-payment":                              pay.StartGatewayPayment,
		"POST /v1/shop/orders/{code}/gateway-payment/{attempt}/verify":             pay.VerifyGatewayPayment,
		"GET /v1/admin/payment-archives":                                           pay.Archives,
		"GET /v1/admin/payment-reconciliation":                                     pay.Reconciliation,
		"POST /v1/admin/payment-reconciliation/reservations/{id}/override-release": pay.OverrideRelease,
		"POST /v1/admin/payment-reconciliation/effects/{id}/approve-issuance":      pay.ApproveIssuance,
		"POST /v1/admin/payment-reconciliation/effects/{id}/retry":                 pay.RetryEffect,
		"POST /v1/admin/payment-reconciliation/{id}/verify":                        pay.VerifyAttempt,
		"POST /v1/admin/payment-reconciliation/events/{id}/retry":                  pay.RetryEvent,
		"POST /v1/admin/payment-reconciliation/orders/{code}/stripe-reconcile":     pay.ReconcileStripe,
		"POST /v1/admin/orders/{code}/edit/preview":                                edits.PreviewEdit,
		"POST /v1/admin/orders/{code}/edit/commit":                                 edits.CommitEdit,
		"PUT /v1/admin/orders/{code}/address":                                      edits.PutAddress,
		"POST /v1/admin/orders/{code}/edit/{editId}/refund":                        edits.RetryEditRefund,
		"POST /v1/admin/orders/{code}/refund":                                      rf.RefundOrder,
		"POST /v1/admin/orders/{code}/returns":                                     rf.OpenReturn,
		"GET /v1/admin/returns":                                                    rf.ListReturns,
		"POST /v1/admin/returns/{id}/approve":                                      rf.ApproveReturn,
		"POST /v1/admin/returns/{id}/reject":                                       rf.RejectReturn,
		"GET /v1/admin/disputes":                                                   disputed.List,
		"POST /v1/webhooks/nmi/{storeId}/{accountId}":                              disputed.NMIWebhook,
		"POST /v1/webhooks/stripe":                                                 hooks.StripeWebhook,
		"POST /v1/webhooks/sezzle/{storeId}/{accountId}":                           hosted.Webhook,
	} {
		method, path, _ := strings.Cut(parameter.ReplaceAllString(pattern, ":$1"), " ")
		table, builtin = append(table, auth.Route{Method: method, Template: path}), append(builtin, method+" "+path)
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := h(w, r); err != nil {
				httpx.Fail(w, r, log, false, err)
			}
		})
	}
	known, err := auth.NewRouteTable(table)
	if err != nil {
		return err
	}
	agents, err := auth.NewAgentRoutes(builtin, nil)
	if err != nil {
		return err
	}
	var h http.Handler = mux
	h = auth.RequireAdminCredential(auth.AdminCSRF(sessions.AgentGuard(known, agents)(auth.ShopCSRF(h))))
	h = httpx.CORS(func(*http.Request, string) bool { return false })(h)
	h = contract.Checked(httpx.CachePolicy(httpx.RequestIDs(h)))
	go func() { _ = http.ListenAndServe("127.0.0.1:"+get("PAY_JOBS_PORT"), jobs(pay, hosted, db)) }()
	listener, err := net.Listen("tcp", "127.0.0.1:"+get("PORT"))
	if err != nil {
		return err
	}
	fmt.Println("ready")
	return http.Serve(listener, h)
}

func jobs(pay *payments.Service, hosted *sezzle.Service, db *tenancy.DB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		store := q.Get("store")
		ms, _ := strconv.ParseInt(q.Get("now"), 10, 64)
		now := time.UnixMilli(ms)
		ctx := tenancy.JobScope(r.Context())
		var out any
		var err error
		stats := func(s payments.SweepStats, err error) (map[string]int, error) {
			return map[string]int{"checked": s.Checked, "settled": s.Settled, "held": s.Held, "cancelled": s.Cancelled, "errors": s.Errors, "flagged": s.Flagged}, err
		}
		switch q.Get("job") {
		case "events":
			n, e := hosted.ReconcileEvents(ctx, store)
			out, err = map[string]int{"processed": n}, e
		case "returns":
			c, res, e := hosted.VerifyReturned(ctx, store, 15*time.Minute)
			out, err = map[string]int{"checked": c, "resolved": res}, e
		case "recover", "recover-dry":
			dry := q.Get("job") == "recover-dry"
			c, res, m, e := pay.RecoverCharges(ctx, store, payments.RecoverOptions{MaxAttempts: 3, Backoff: 5 * time.Minute, Now: now, DryRun: dry,
				Session: hosted.Recovery(sezzle.RecoverOptions{Expiry: time.Hour, DryRun: dry})})
			out, err = map[string]int{"checked": c, "resolved": res, "manual": m}, e
		case "settle", "settle-dry":
			out, err = stats(pay.SettlePaidIntents(ctx, store, payments.RecoverOptions{MinAge: 15 * time.Minute, MaxAttempts: 3, Backoff: 5 * time.Minute, Now: now, DryRun: q.Get("job") == "settle-dry"}))
		case "stale":
			out, err = stats(pay.SweepStaleIntents(ctx, store, now, now, 50))
		case "balance":
			out, err = stats(pay.SweepBalanceIntents(ctx, store, now, 50))
		case "orphans":
			s, e := pay.SweepOrphanPreMints(ctx, store, now, 50)
			out, err = map[string]int{"checked": s.Checked, "bound": s.Bound, "cancelled": s.Cancelled, "errors": s.Errors, "flagged": s.Flagged}, e
		case "discover":
			var c json.RawMessage
			if err = db.WithStore(ctx, store, func(ctx context.Context, tx *tenancy.Tx) error {
				return tx.QueryRow(ctx, "SELECT config FROM store WHERE id = $1", store).Scan(&c)
			}); err == nil {
				s, e := pay.DiscoverStaleUntracked(ctx, store, c, now, now, 50)
				out, err = map[string]int{"checked": s.Checked, "found": s.Bound, "held": s.Held, "flagged": s.Flagged}, e
			}
		case "cancel":
			var ids []string
			err = db.WithStore(ctx, store, func(ctx context.Context, tx *tenancy.Tx) error {
				rows, err := tx.Query(ctx, `SELECT id::text FROM "order" WHERE store_id = $1 ORDER BY code`, store)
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
			})
			for _, id := range ids {
				err = errors.Join(err, pay.CancelIntents(ctx, store, id, "boss@example.com"))
			}
			out = map[string]int{}
		default:
			err = errors.New("no such job")
		}
		if err != nil {
			w.WriteHeader(500)
			_, _ = io.WriteString(w, err.Error())
			return
		}
		b, _ := jsonx.Marshal(out)
		_, _ = w.Write(b)
	})
}
