package subscriptions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/licensing/schema"
	"github.com/Orthic-Labs/sellright/engine/internal/ordernumber"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Deps are the collaborators of the routes. All are required.
type Deps struct {
	DB            *tenancy.DB
	StoreFor      func(*http.Request) (*stores.Store, error)
	Auth          *auth.Service
	Stripe        *stripe.Service
	Limiter       *ratelimit.Limiter
	ClientIP      func(*http.Request) string
	StorefrontURL string // STOREFRONT_URL: where Stripe sends the customer back to
	Log           *slog.Logger
}

type Service struct{ Deps }

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.StoreFor == nil || d.Auth == nil || d.Stripe == nil || d.Limiter == nil || d.ClientIP == nil || d.StorefrontURL == "" || d.Log == nil {
		return nil, errors.New("subscriptions: a dependency is missing")
	}
	d.StorefrontURL = strings.TrimSuffix(d.StorefrontURL, "/")
	return &Service{d}, nil
}

// The budget's rows are shared with the other engine.
const (
	bucket = "subscribe"
	window = 10 * time.Minute
	limit  = 10
)

var (
	errSignedOut    = httpx.NewError(http.StatusUnauthorized, "NOT_AUTHENTICATED", "not authenticated")
	errNotRecurring = httpx.NewError(http.StatusBadRequest, "VARIANT_NOT_RECURRING", "variant is not a recurring plan")
	errKeyTaken     = httpx.NewError(http.StatusConflict, "IDEMPOTENCY_PAYLOAD_MISMATCH", "Idempotency-Key was already used for a different request")
)

func (s *Service) usable(ctx context.Context, st *stores.Store) (gateway.Mode, error) {
	mode := stripe.ModeFromConfig(st.Config)
	creds, err := s.Stripe.Resolve(ctx, st.ID, mode)
	if err == nil && !creds.Usable(mode) {
		err = httpx.NewError(http.StatusServiceUnavailable, "STRIPE_NOT_CONFIGURED", fmt.Sprintf("stripe is not configured (%s mode)", mode))
	}
	return mode, err
}

func (s *Service) customer(ctx context.Context, tx *tenancy.Tx, r *http.Request) (*auth.Customer, error) {
	token := auth.CustomerToken(r)
	if token == "" {
		return nil, errSignedOut
	}
	c, err := s.Auth.ResolveCustomer(ctx, tx, token, auth.RenewNever)
	if err == nil && c == nil {
		err = errSignedOut
	}
	return c, err
}

type started struct {
	orderID, code, price, customerID, email string
	url                                     string // a session made earlier for the same key
}

type link struct {
	URL string `json:"url"`
}

// Subscribe is POST /v1/shop/subscribe. It creates the order behind the plan and sends the customer to Stripe to pay.
// The same Idempotency-Key gives the same order and page again.
func (s *Service) Subscribe(w http.ResponseWriter, r *http.Request) error {
	key, keyed := auth.Header(r, "Idempotency-Key")
	var c schema.Checker
	if keyed {
		c.Length("idempotency-key", key, 1, 200)
		if err := c.Err(); err != nil {
			return schema.Answer(w, err)
		}
	}
	raw, err := schema.Declared(r)
	if err != nil {
		return err
	}
	variant := ""
	if raw != nil {
		variant = c.Object(raw).Text("variantId", schema.None, schema.None, schema.GUID)
		if err := c.Err(); err != nil {
			return schema.Answer(w, err)
		}
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	ctx := context.WithoutCancel(r.Context()) // the order must not be left without its page because the browser went away
	budget, err := jsonx.Marshal([]string{st.ID, s.ClientIP(r)})
	if err != nil {
		return err
	}
	wait, err := s.Limiter.Backend().Consume(ctx, bucket, string(budget), window, limit)
	if err != nil {
		return err
	}
	if wait > 0 {
		return &httpx.Error{Status: http.StatusTooManyRequests, Code: "RATE_LIMITED", Message: fmt.Sprintf("too many attempts — try again in %ds", wait), RetryAfter: time.Duration(wait) * time.Second}
	}
	if !gateway.Enabled(st.Config, string(gateway.Stripe)) {
		return httpx.NewError(http.StatusConflict, "PAYMENT_METHOD_DISABLED", "payment method disabled: stripe")
	}
	mode, err := s.usable(ctx, st)
	if err != nil {
		return err
	}
	var out started
	run := func() error {
		return s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			out, err = s.order(ctx, tx, r, st, variant, key)
			return err
		})
	}
	if err = run(); key != "" && tenancy.SQLState(err) == "23505" { // the same key committed meanwhile: answer with its order
		err = run()
	}
	if err != nil {
		return err
	}
	if out.url != "" {
		return httpx.WriteJSON(w, http.StatusOK, link{out.url})
	}
	page := s.StorefrontURL + "/account/subscriptions"
	url, session, err := s.Stripe.CreateSubscriptionCheckout(ctx, mode, stripe.SubscriptionCheckout{PriceID: out.price, SuccessURL: page + "?session_id={CHECKOUT_SESSION_ID}", CancelURL: page + "?canceled=1",
		CustomerEmail: out.email, StoreID: st.ID, OrderCode: out.code, CustomerID: out.customerID, IdempotencyKey: "subscribe:" + out.code})
	if err != nil {
		return err
	}
	if key != "" {
		// Kept so that a repeat gets the same page. Without it a repeat makes a new page for the same order, which is harmless.
		facts, err := jsonx.Marshal(map[string]string{"subscriptionCheckoutUrl": url, "subscriptionCheckoutSessionId": session})
		if err == nil {
			err = s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
				_, err := tx.Exec(ctx, `UPDATE "order" SET metadata = coalesce(metadata, '{}'::jsonb) || $3::text::jsonb WHERE id = $1 AND store_id = $2`, out.orderID, st.ID, string(facts))
				return err
			})
		}
		if err != nil {
			s.Log.Warn("checkout page of a subscription was not stored", "err", err, "storeId", st.ID)
		}
	}
	return httpx.WriteJSON(w, http.StatusOK, link{url})
}

func (s *Service) order(ctx context.Context, tx *tenancy.Tx, r *http.Request, st *stores.Store, variant, key string) (out started, err error) {
	customer, err := s.customer(ctx, tx, r)
	if err != nil {
		return out, err
	}
	out.customerID, out.email = customer.ID, customer.Email
	if key != "" {
		var owner *string
		var metadata json.RawMessage
		err := tx.QueryRow(ctx, `SELECT id::text, code, customer_id::text, metadata FROM "order" WHERE store_id = $1 AND idempotency_key = $2 LIMIT 1`, tx.StoreID(), key).Scan(&out.orderID, &out.code, &owner, &metadata)
		if err == nil {
			return s.repeat(ctx, tx, out, owner, metadata, variant)
		}
		if !tenancy.NoRows(err) {
			return out, err
		}
	}
	// A plan is sold under the catalogue's own rule: what the shop does not show cannot be bought.
	var sku, name string
	var price int64
	var sale *int64
	var stripePrice *string
	err = tx.QueryRow(ctx, `SELECT v.id::text, v.sku, v.name, v.price, v.sale_price, v.stripe_price_id FROM product_variant v JOIN product p ON p.id = v.product_id
		WHERE v.store_id = $1 AND v.id = nullif($2, '')::uuid AND v.deleted_at IS NULL AND v.enabled AND p.status = 'active' AND p.deleted_at IS NULL LIMIT 1`, tx.StoreID(), variant).
		Scan(&variant, &sku, &name, &price, &sale, &stripePrice)
	if tenancy.NoRows(err) || err == nil && value(stripePrice) == "" {
		return out, errNotRecurring
	}
	if err != nil {
		return out, err
	}
	out.price = *stripePrice
	if sale != nil {
		price = *sale
	}
	out.code, err = ordernumber.With(ctx, tx, func(ctx context.Context, tx *tenancy.Tx, code string) error {
		return tx.QueryRow(ctx, `INSERT INTO "order" (store_id, code, customer_id, state, currency, subtotal, grand_total, idempotency_key, metadata)
			VALUES ($1, $2, $3, 'PendingPayment', $4, $5, $5, nullif($6, ''), '{"subscription": true}') RETURNING id::text`, tx.StoreID(), code, customer.ID, st.Currency, price, key).Scan(&out.orderID)
	})
	if err != nil {
		return out, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO order_line (store_id, order_id, variant_id, variant_sku, variant_name, quantity, unit_price, line_subtotal, line_discount, line_tax, line_total)
		VALUES ($1, $2, $3, $4, $5, 1, $6, $6, 0, 0, $6)`, tx.StoreID(), out.orderID, variant, sku, name, price)
	return out, err
}

// repeat answers a key that has an order. It must be this customer's order for this plan.
func (s *Service) repeat(ctx context.Context, tx *tenancy.Tx, out started, owner *string, metadata json.RawMessage, variant string) (started, error) {
	var bought string
	var price *string
	err := tx.QueryRow(ctx, "SELECT v.id::text, v.stripe_price_id FROM order_line l JOIN product_variant v ON v.id = l.variant_id WHERE l.store_id = $1 AND l.order_id = $2 LIMIT 1", tx.StoreID(), out.orderID).Scan(&bought, &price)
	if err != nil && !tenancy.NoRows(err) {
		return out, err
	}
	var plan bool
	_ = json.Unmarshal(at(metadata, "subscription"), &plan)
	if err != nil || value(owner) != out.customerID || !plan || bought != variant {
		return out, errKeyTaken
	}
	if out.url = value(text(at(metadata, "subscriptionCheckoutUrl"))); out.url != "" {
		return out, nil
	}
	if out.price = value(price); out.price == "" {
		return out, errNotRecurring
	}
	return out, nil // the order was stored and its page was not
}

// BillingPortal is POST /v1/shop/account/billing-portal: Stripe's page to cancel or to change the card.
func (s *Service) BillingPortal(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	mode, err := s.usable(r.Context(), st)
	if err != nil {
		return err
	}
	var account string
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		customer, err := s.customer(ctx, tx, r)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, "SELECT stripe_customer_id FROM subscription WHERE store_id = $1 AND customer_id = $2 AND stripe_customer_id IS NOT NULL ORDER BY created_at DESC LIMIT 1", tx.StoreID(), customer.ID).Scan(&account)
		if tenancy.NoRows(err) || err == nil && account == "" {
			return httpx.NewError(http.StatusNotFound, "SUBSCRIPTION_NOT_FOUND", "no subscription found")
		}
		return err
	}); err != nil {
		return err
	}
	url, err := s.Stripe.CreateBillingPortal(r.Context(), st.ID, mode, account, s.StorefrontURL+"/account/subscriptions")
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, link{url})
}

type item struct {
	ID         string  `json:"id"`
	Status     string  `json:"status"`
	PriceID    *string `json:"priceId"`
	StripeID   string  `json:"stripeSubscriptionId"`
	PeriodEnd  *string `json:"currentPeriodEnd"`
	Cancelling bool    `json:"cancelAtPeriodEnd"`
	CreatedAt  string  `json:"createdAt"`
	Email      *string `json:"email"`
}

// List is GET /v1/admin/subscriptions.
func (s *Service) List(w http.ResponseWriter, r *http.Request) error {
	q := shopreq.ReadQuery(r)
	invalid := func(name string) error {
		return &httpx.Error{Status: http.StatusBadRequest, Code: "VALIDATION_ERROR", Message: "invalid request", Param: name}
	}
	whole := func(name string, def, hi int64) (int64, bool) {
		if len(q[name]) == 0 {
			return def, true
		}
		v, ok := jsnum.Number(q[name][0])
		n, safe := jsnum.SafeInteger(v)
		return n, ok && safe && len(q[name]) == 1 && n >= 1 && n <= hi
	}
	if len(q["status"]) > 1 {
		return invalid("status")
	}
	customer := q.First("customerId")
	var c schema.Checker
	if c.Format("customerId", customer, schema.GUID); len(q["customerId"]) > 1 || len(q["customerId"]) == 1 && c.Err() != nil {
		return invalid("customerId")
	}
	page, ok := whole("page", 1, math.MaxInt64)
	if !ok {
		return invalid("page")
	}
	size, ok := whole("pageSize", 25, 100)
	if !ok {
		return invalid("pageSize")
	}
	admin, _, err := s.Auth.RequireAdmin(r)
	if err != nil {
		return err
	}
	st, err := auth.RequireStore(admin, r)
	if err != nil {
		return err
	}
	out := struct {
		Items []item `json:"items"`
		Total int64  `json:"total"`
		Page  int64  `json:"page"`
		Size  int64  `json:"pageSize"`
	}{Items: []item{}, Page: page, Size: size}
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		const where = " FROM subscription s LEFT JOIN customer c ON c.id = s.customer_id WHERE s.store_id = $1 AND ($2::text = '' OR s.status = nullif($2::text, '')::subscription_status) AND ($3::text = '' OR s.customer_id = nullif($3::text, '')::uuid)"
		if err := tx.QueryRow(ctx, "SELECT count(*)"+where, tx.StoreID(), q.First("status"), customer).Scan(&out.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "SELECT s.id::text, s.status::text, s.price_id, s.stripe_subscription_id, s.current_period_end, s.cancel_at_period_end, s.created_at, c.email"+where+" ORDER BY s.created_at DESC LIMIT $4 OFFSET $5",
			tx.StoreID(), q.First("status"), customer, size, float64(page-1)*float64(size))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x item
			var end *time.Time
			var created time.Time
			if err := rows.Scan(&x.ID, &x.Status, &x.PriceID, &x.StripeID, &end, &x.Cancelling, &created, &x.Email); err != nil {
				return err
			}
			x.PeriodEnd, x.CreatedAt = jsval.ISOOrNil(end), jsval.ISO(created)
			out.Items = append(out.Items, x)
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}
