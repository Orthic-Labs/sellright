package orderedit_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/contract"
	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	delivery "github.com/Orthic-Labs/sellright/engine/internal/delivery/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/nmi"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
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
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// TestMain lets the test binary be the engine: a scenario needs a server of its own that shares nothing with the test.
func TestMain(m *testing.M) {
	if os.Getenv("PAY_SERVE") == "1" {
		fmt.Println(serve())
		os.Exit(1)
	}
	os.Exit(m.Run())
}

type ledger struct {
	*credit.Service
	points *loyalty.Service
}

func (l ledger) RedeemAfterSettlement(ctx context.Context, tx *tenancy.Tx, in settlement.CreditRedemption) (*settlement.CreditReconciliation, error) {
	var a credit.Allocation
	for id, cents := range in.Allocation {
		a = append(a, credit.LineUnits{OrderLineID: id, Cents: cents})
	}
	slices.SortFunc(a, func(x, y credit.LineUnits) int { return strings.Compare(x.OrderLineID, y.OrderLineID) })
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

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func serve() error {
	ctx, get := context.Background(), os.Getenv
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	db := must(tenancy.Open(ctx, must(config.FromLookup(os.LookupEnv)), log))
	key := must(secrets.ParseKey(get("SELLRIGHT_MASTER_KEY")))
	endpoint := gateway.TestEndpoint{Env: "test", BaseURL: get("PAY_FAKE")}
	stripes := must(stripe.New(db, key, stripe.CredsFromEnv(os.LookupEnv), endpoint))
	nmis := must(nmi.New(log, endpoint))
	policies := must(policy.NewRegistry(policy.Default(), settletest.Scripted("alpha"), settletest.Scripted("beta")))
	locker := locks.New(db, policies.LockPlans()...)
	credits := credit.New(locker, log)
	holds := must(reservation.New(db, locker, credits.ReleaseCancelledOrder, log, policies.Projections()...))
	host := must(policy.NewHost(policies, locker, holds))
	fxConfig := effects.Config{StorefrontURL: get("STOREFRONT_URL"), SMTPFrom: get("SMTP_FROM"), AdminSessionIdleHours: 12}
	letters := delivery.New(fxConfig)
	points := loyalty.New(locker, letters.Points)
	sessions := auth.New(must(auth.ConfigFromLookup(os.LookupEnv)), db, log)
	edits := must(orderedit.New(orderedit.Deps{DB: db, Locker: locker, Policies: host, Credit: credits, Loyalty: points, Mail: letters, Auth: sessions, StockChanged: func(string) {}, Log: log}))
	l := ledger{credits, points}
	settle := must(settlement.New(settlement.Deps{DB: db, Locker: locker, Reservations: holds, Policies: host, Effects: must(effects.New(fxConfig)), Credit: l, Rewards: l, Edits: edits, Log: log, StrictLockOrder: true}))
	limits := must(ratelimit.ConfigFromLookup(os.LookupEnv))
	resolver := stores.NewResolver(db, false, "", nil)
	storeFor := func(r *http.Request) (*stores.Store, error) {
		return resolver.ForRequest(r.Context(), r.Header.Get("X-Store-Slug"), r.Header.Get("X-Forwarded-Host"), r.Host)
	}
	accounts := gateway.NewAccounts(db, key, get("GATEWAY_ACCOUNTS_JSON"))
	rf := must(refunds.New(refunds.Deps{DB: db, Locker: locker, Accounts: accounts, Providers: must(gateway.NewRegistry(stripes, nmis)), Reservations: holds, Settlement: settle, Loyalty: points,
		Mail: mail.New(fxConfig), Edits: edits, Auth: sessions, Log: log}))
	pay := must(payments.New(payments.Deps{DB: db, Locker: locker, Policies: host, Reservations: holds, Settlement: settle, Refunds: rf, Accounts: accounts, Stripe: stripes, Endpoint: endpoint, NMI: nmis,
		Mail: mail.New(fxConfig), Edits: edits, Auth: sessions, Limiter: ratelimit.New(limits, db), ClientIP: limits.ClientIP, StoreFor: storeFor, Log: log}))
	if err := edits.Link(orderedit.Links{Settlement: settle, Refunds: rf, RetireIntents: pay.CancelIntents}); err != nil {
		return err
	}
	mux := chi.NewRouter()
	for pattern, h := range map[string]func(http.ResponseWriter, *http.Request) error{
		"GET /v1/admin/orders/{code}/edit/context":          edits.Context,
		"GET /v1/admin/orders/{code}/edit/variants":         edits.Variants,
		"POST /v1/admin/orders/{code}/edit/preview":         edits.PreviewEdit,
		"POST /v1/admin/orders/{code}/edit/commit":          edits.CommitEdit,
		"PUT /v1/admin/orders/{code}/address":               edits.PutAddress,
		"POST /v1/admin/orders/{code}/edit/{editId}/refund": edits.RetryEditRefund,
		"POST /v1/admin/orders/{code}/refund":               rf.RefundOrder,
		"POST /v1/shop/orders/{code}/pay":                   pay.Pay,
		"POST /v1/shop/orders/{code}/payment-intent":        pay.CreateIntent,
	} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := h(w, r); err != nil {
				httpx.Fail(w, r, log, false, err)
			}
		})
	}
	var h http.Handler = auth.ShopCSRF(auth.AdminCSRF(auth.RequireAdminCredential(mux)))
	h = httpx.CORS(func(*http.Request, string) bool { return false })(h)
	h = contract.Checked(httpx.CachePolicy(httpx.RequestIDs(h)))
	go func() {
		_ = http.ListenAndServe("127.0.0.1:"+get("PAY_JOBS_PORT"), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }))
	}()
	listener, err := net.Listen("tcp", "127.0.0.1:"+get("PORT"))
	if err != nil {
		return err
	}
	return errors.Join(http.Serve(listener, h), errors.New(time.Now().String()))
}
