// Package checkouttest runs the shopper's checkout and order routes the way the server will, against scenarios the
// TypeScript app answered first (scripts/oracle/checkout-lib.ts). Only tests use it.
package checkouttest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cart"
	"github.com/Orthic-Labs/sellright/engine/internal/checkout"
	"github.com/Orthic-Labs/sellright/engine/internal/contract"
	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/orders"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// noStripe stands for a store without Stripe and a build without order edits. Checkout uses neither.
type noStripe struct{}

func (noStripe) Discoverable(context.Context, *cart.Store) (bool, error) { return false, nil }
func (noStripe) DiscoverUntracked(context.Context, string, cart.UnpaidOrder) (bool, error) {
	return false, nil
}
func (noStripe) CancelIntents(context.Context, string, string, string) error { return nil }
func (noStripe) ActivatePreparedOrderEdit(context.Context, *tenancy.Tx, settlement.EditActivation) (bool, error) {
	return false, errors.New("order edits are not part of this test")
}

// App is one process: its rate limits outlive a change of policies.
type App struct {
	db      *tenancy.DB
	limiter *ratelimit.Limiter
	handler http.Handler
	orders  *orders.Service

	// Stripe answers a reconciliation; nil knows nothing.
	Stripe func(ctx context.Context, storeID, orderID string) error

	mu         sync.Mutex
	Published  []string // stores whose stock was announced
	Reconciled []string // orders whose payment was asked for
}

func New(db *tenancy.DB, policies ...Script) (*App, error) {
	a := &App{db: db, limiter: ratelimit.New(ratelimit.Config{Memory: true}, db)}
	return a, a.Use(policies...)
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// Use builds the services again with the default policy and these.
func (a *App) Use(scripts ...Script) error {
	list := []policy.Policy{policy.Default()}
	for _, s := range scripts {
		list = append(list, s.policy())
	}
	registry, err := policy.NewRegistry(list...)
	if err != nil {
		return err
	}
	locker := locks.New(a.db, registry.LockPlans()...)
	credits := credit.New(locker, quiet)
	holds, err := reservation.New(a.db, locker, credits.ReleaseCancelledOrder, quiet, registry.Projections()...)
	if err != nil {
		return err
	}
	host, err := policy.NewHost(registry, locker, holds)
	if err != nil {
		return err
	}
	fx, err := effects.New(effects.Config{StorefrontURL: "https://default.example.com", SMTPFrom: "orders@default.example.com", AdminSessionIdleHours: 12})
	if err != nil {
		return err
	}
	// The points mail has no renderer yet: the row is written, its text is not compared.
	points := loyalty.New(locker, func(ctx context.Context, tx *tenancy.Tx, m loyalty.PointsMail) error {
		_, err := effects.EnqueueEmail(ctx, tx, effects.Email{Kind: "points_earned", Recipient: m.To, DedupeKey: m.DedupeKey})
		return err
	})
	settle, err := settlement.New(settlement.Deps{DB: a.db, Locker: locker, Reservations: holds, Policies: host, Effects: fx, Credit: checkout.SettledCredit{Service: credits}, Edits: noStripe{},
		Rewards: checkout.SettledRewards{Service: points}, Log: quiet, StrictLockOrder: true})
	if err != nil {
		return err
	}
	authConfig, err := auth.ConfigFromLookup(func(string) (string, bool) { return "", false })
	if err != nil {
		return err
	}
	sessions := auth.New(authConfig, a.db, quiet)
	ip := ratelimit.Config{TrustedHeader: "x-real-ip"}
	resolver := stores.NewResolver(a.db, false, "", nil)
	storeFor := func(r *http.Request) (*cart.Store, error) {
		return resolver.ForRequest(r.Context(), r.Header.Get("X-Store-Slug"), r.Header.Get("X-Forwarded-Host"), r.Host)
	}
	announce := func(slug string) { a.mu.Lock(); defer a.mu.Unlock(); a.Published = append(a.Published, slug) }
	carts, err := cart.New(cart.Deps{DB: a.db, StoreFor: storeFor, Auth: sessions, Limiter: a.limiter, ClientIP: ip.ClientIP, Lifecycle: cart.Lifecycle{AbandonAfterHours: 4, TTLDays: 1}, Locker: locker,
		Loyalty: points, Reservations: holds, Stripe: noStripe{}, StockChanged: announce})
	if err != nil {
		return err
	}
	co, err := checkout.New(checkout.Deps{DB: a.db, StoreFor: storeFor, Auth: sessions, Limiter: a.limiter, ClientIP: ip.ClientIP, Cart: carts, Locker: locker, Policies: host, Credit: credits,
		Loyalty: points, Settlement: settle, StockChanged: announce})
	if err != nil {
		return err
	}
	if a.orders == nil { // it remembers which orders it asked Stripe about
		if a.orders, err = orders.New(orders.Deps{DB: a.db, StoreFor: storeFor, Auth: sessions, Reconcile: a.reconcile, Log: quiet}); err != nil {
			return err
		}
	}
	mux := chi.NewRouter()
	for pattern, h := range map[string]func(http.ResponseWriter, *http.Request) error{
		"POST /v1/shop/checkout": co.Checkout, "GET /v1/shop/cart/{token}/checkout": co.Recover, "PATCH /v1/shop/cart/{token}/lines": carts.UpdateLines,
		"GET /v1/shop/orders/{code}": a.orders.Get, "GET /v1/shop/orders/{code}/state": a.orders.GetState,
	} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := h(w, r); err != nil {
				httpx.Fail(w, r, quiet, false, err)
			}
		})
	}
	a.handler = contract.Checked(httpx.CachePolicy(httpx.RequestIDs(auth.ShopCSRF(mux))))
	return nil
}

func (a *App) reconcile(ctx context.Context, storeID, orderID string) error {
	a.mu.Lock()
	a.Reconciled = append(a.Reconciled, orderID)
	a.mu.Unlock()
	if a.Stripe == nil {
		return nil
	}
	return a.Stripe(ctx, storeID, orderID)
}

// Request is one HTTP request. It is safe to Serve many at once.
type Request struct {
	Method, Path, Peer string
	Body               *string
	Headers            map[string]string
}

func (a *App) Serve(q Request) *httptest.ResponseRecorder {
	var in io.Reader
	if q.Body != nil {
		in = strings.NewReader(*q.Body)
	}
	r := httptest.NewRequest(q.Method, "http://shop.invalid"+strings.NewReplacer(`"`, "%22", "[", "%5B", "]", "%5D", "{", "%7B", "}", "%7D", " ", "%20").Replace(q.Path), in)
	r.RemoteAddr = "127.0.0.1:1"
	if q.Peer != "" {
		r.RemoteAddr = q.Peer + ":1"
	}
	for k, v := range q.Headers {
		wire := make([]byte, 0, len(v))
		for _, c := range v { // a header goes over the wire as Latin-1
			wire = append(wire, byte(c))
		}
		r.Header.Set(k, string(wire))
	}
	w := httptest.NewRecorder()
	a.handler.ServeHTTP(w, r)
	return w
}

// Script is a policy described by data, so that both engines run the same one. A hook first records what it was given.
type Script struct {
	ID                                          string
	Ext                                         bool
	Eligibility, Order, Replay, Legacy, Attempt json.RawMessage
}

type scriptVeto struct {
	Code, Message string
	Extra         struct{ State *string }
}

func (v *scriptVeto) veto() *policy.Veto {
	if v == nil {
		return nil
	}
	return &policy.Veto{Code: v.Code, Message: v.Message, State: v.Extra.State}
}

type scriptRefusal struct {
	Status        int
	Code, Message string
	Extra         policy.Fields
}

type scriptReserve struct {
	Kind, OwnerKey      string
	Holder              json.RawMessage
	ReleaseOnFullRefund bool
}

func reserves(in []scriptReserve) (out []policy.ReservationRequest) {
	for _, r := range in {
		out = append(out, policy.ReservationRequest{Kind: r.Kind, OwnerKey: r.OwnerKey, Holder: r.Holder, ReleaseOnFullRefund: r.ReleaseOnFullRefund})
	}
	return out
}

func (s Script) act(ctx context.Context, tx *tenancy.Tx, orderID *string, hook string, how json.RawMessage, data map[string]any) error {
	b, err := jsonx.Marshal(data)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO audit_log (store_id, actor, entity, entity_id, action, data) VALUES ($1, 'script', 'order', $2, $3, $4::text::jsonb)", tx.StoreID(), orderID, hook+":"+s.ID, string(b)); err != nil {
		return err
	}
	switch string(how) {
	case `"throw"`:
		panic("hook failed") // a crash must be contained like an error
	case `"sql"`:
		_, err = tx.Exec(ctx, "SELECT 1/0")
	}
	return err
}

func orderFacts(o policy.Order) map[string]any {
	return map[string]any{"code": o.Code, "state": o.State, "currency": o.Currency, "grandTotal": o.GrandTotal, "customer": o.CustomerID, "metadata": o.Metadata}
}

func customerFacts(c *policy.Customer) any {
	if c == nil {
		return nil
	}
	return map[string]any{"id": c.ID, "email": c.Email, "emailVerified": c.EmailVerified}
}

func requestFacts(into map[string]any, lines []policy.CheckoutLine, ext json.RawMessage, c *policy.Customer, i policy.RequestIntent) map[string]any {
	list := []any{}
	for _, l := range lines {
		list = append(list, map[string]any{"variantId": l.VariantID, "sku": l.SKU, "productId": l.ProductID, "quantity": l.Quantity, "unitPrice": l.UnitPrice})
	}
	into["lines"], into["extension"], into["customer"], into["coupon"], into["card"], into["points"] = list, ext, customerFacts(c), i.CouponCode, i.GiftCardCode, i.RedeemPoints
	return into
}

func (s Script) policy() policy.Policy {
	p := policy.Policy{ID: s.ID}
	if s.Ext {
		p.ParseExtension = func(raw json.RawMessage) (json.RawMessage, bool) {
			if raw == nil {
				return nil, true
			}
			var v struct{ Source *string }
			if json.Unmarshal(raw, &v) != nil || v.Source == nil {
				return nil, false
			}
			b, err := jsonx.Marshal(map[string]string{"source": *v.Source})
			return b, err == nil
		}
	}
	p.BeforePaymentAttempt = func(ctx context.Context, tx *tenancy.Tx, in policy.AttemptInput) (out policy.AttemptDecision, err error) {
		facts, holds := orderFacts(in.Order), []string{}
		for _, r := range in.Reservations {
			holds = append(holds, r.Kind+":"+r.OwnerKey+":"+string(r.State))
		}
		slices.Sort(holds)
		facts["provider"], facts["purpose"], facts["holds"] = in.Provider, in.Purpose, holds
		if err := s.act(ctx, tx, &in.Order.ID, "attempt", s.Attempt, facts); err != nil {
			return out, err
		}
		var how struct {
			Veto    *scriptVeto
			Reserve []scriptReserve
		}
		_ = json.Unmarshal(s.Attempt, &how)
		return policy.AttemptDecision{Allow: how.Veto == nil, Veto: how.Veto.veto(), Reserve: reserves(how.Reserve)}, nil
	}
	if s.Eligibility != nil {
		p.CheckoutEligibility = func(ctx context.Context, tx *tenancy.Tx, in policy.EligibilityInput) (*policy.Refusal, error) {
			if err := s.act(ctx, tx, nil, "eligibility", s.Eligibility, requestFacts(map[string]any{"currency": in.Currency}, in.Lines, in.Extension, in.Customer, in.Intent)); err != nil {
				return nil, err
			}
			var how struct{ Refusal *scriptRefusal }
			_ = json.Unmarshal(s.Eligibility, &how)
			return (*policy.Refusal)(how.Refusal), nil
		}
	}
	if s.Order != nil {
		p.OnCheckoutOrder = func(ctx context.Context, tx *tenancy.Tx, in policy.CheckoutOrderInput) (out policy.CheckoutOrderResult, err error) {
			if err := s.act(ctx, tx, &in.Order.ID, "order", s.Order, requestFacts(orderFacts(in.Order), in.Lines, in.Extension, in.Customer, in.Intent)); err != nil {
				return out, err
			}
			var how struct {
				Veto             *scriptVeto
				Refusal          *scriptRefusal
				Metadata         map[string]any
				Reserve          []scriptReserve
				ReplacePromotion *struct{ FixedDiscount int64 }
				PriceAdjustment  *policy.PriceAdjustment
			}
			if err := json.Unmarshal(s.Order, &how); err != nil {
				return out, err
			}
			out = policy.CheckoutOrderResult{Veto: how.Veto.veto(), Refusal: (*policy.Refusal)(how.Refusal), Metadata: how.Metadata, Reserve: reserves(how.Reserve), PriceAdjustment: how.PriceAdjustment}
			if how.ReplacePromotion != nil {
				out.ReplacePromotion = &how.ReplacePromotion.FixedDiscount
			}
			return out, nil
		}
	}
	if s.Replay != nil {
		p.CheckoutReplay = func(ctx context.Context, tx *tenancy.Tx, in policy.ReplayInput) (out policy.ReplayDecision, err error) {
			facts := orderFacts(in.Existing)
			facts["extension"], facts["customer"], facts["origin"] = in.Extension, customerFacts(in.Customer), in.Origin
			if err := s.act(ctx, tx, &in.Existing.ID, "replay", s.Replay, facts); err != nil {
				return out, err
			}
			var no scriptRefusal
			_ = json.Unmarshal(s.Replay, &no)
			return policy.ReplayDecision{Allow: string(s.Replay) == "true", Refusal: policy.Refusal(no)}, nil
		}
	}
	if s.Legacy != nil {
		p.LegacyFingerprint = func(ctx context.Context, tx *tenancy.Tx, in policy.FingerprintInput) (string, error) {
			if err := s.act(ctx, tx, &in.Existing.ID, "legacy", s.Legacy, map[string]any{"extension": in.Extension, "customer": customerFacts(in.Customer), "origin": in.Origin, "request": string(in.Request)}); err != nil {
				return "", err
			}
			var how string
			_ = json.Unmarshal(s.Legacy, &how)
			if how != "match" {
				return how, nil
			}
			var m struct{ CheckoutFingerprint string }
			err := json.Unmarshal(in.Existing.Metadata, &m)
			return m.CheckoutFingerprint, err
		}
	}
	return p
}
