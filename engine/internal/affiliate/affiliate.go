// Package affiliate serves affiliate coupons: onboarding, the link that opens an affiliate's own dashboard, commission and
// payouts.
//
// An affiliate earns a tenth of what an order's goods cost after discounts and after goods refunded, rounded per order and then
// summed. Shipping and tax never count. The access token is the affiliate's only credential, so changing the recipient replaces
// it, and it never appears in a log or an audit row.
package affiliate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/affiliate/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	percent   = 10
	maxOrders = 500
	minToken  = 16
	counted   = "o.state = any(array['Paid','PartiallyRefunded']::order_state[])"
	// refunded is the goods already paid back on order o. Refunds from an order edit are left out: the edit lowered the
	// order's own totals, and they would count twice.
	refunded = `coalesce((select sum(r.items_amount) from refund r where r.order_id = o.id and r.store_id = o.store_id and r.state = 'Settled'
		and coalesce(r.metadata->>'source', '') <> 'order_edit'), 0)`
	basis      = "greatest(o.subtotal - o.discount_total - " + refunded + ", 0)"
	commission = "floor(" + basis + " * 10::numeric / 100.0 + 0.5)"
	placed     = "coalesce(o.placed_at, o.created_at)"
)

func commissionOf(cents int64) int64 { return (cents*percent + 50) / 100 }

// Deps is everything the routes need.
type Deps struct {
	DB       *tenancy.DB
	Auth     *auth.Service
	Limiter  *ratelimit.Limiter
	ClientIP func(*http.Request) string
	// StoreBySlug resolves the shop of the public page, which is named by its header alone.
	StoreBySlug func(ctx context.Context, slug string) (*stores.Store, error)
	DefaultSlug string // DEV_DEFAULT_STORE_SLUG. The source falls back to it in production too
	Mail        effects.Config
}

type Service struct {
	Deps
	now func() time.Time
}

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Auth == nil || d.Limiter == nil || d.ClientIP == nil || d.StoreBySlug == nil || d.Mail.StorefrontURL == "" {
		return nil, errors.New("affiliate: a dependency is missing")
	}
	return &Service{Deps: d, now: time.Now}, nil
}

type Handler = func(http.ResponseWriter, *http.Request) error

// Routes lists every route of the package with its handler.
func (s *Service) Routes() map[string]Handler {
	return map[string]Handler{
		"GET /v1/admin/affiliates":              s.List,
		"POST /v1/admin/affiliates":             s.Onboard,
		"POST /v1/admin/affiliates/link":        s.Link,
		"GET /v1/admin/affiliates/{id}":         s.Detail,
		"PATCH /v1/admin/affiliates/{id}":       s.Reassign,
		"GET /v1/admin/affiliates/{id}/stats":   s.Stats,
		"POST /v1/admin/affiliates/{id}/settle": s.Settle,
		"GET /v1/shop/affiliate":                s.Dashboard,
	}
}

type obj = jsval.Fields

func kv(key string, value any) jsval.Field { return jsval.Field{Key: key, Value: value} }

func field(name string, t reqin.Type) reqin.Field { return reqin.Field{Name: name, Type: t} }

func refuse(status int, message string) error { return httpx.NewError(status, "", message) }

var errUnknown = refuse(http.StatusNotFound, "affiliate not found")

func (s *Service) admit(r *http.Request, may ...func(*auth.StoreAccess) error) (actor string, st *auth.StoreAccess, err error) {
	admin, _, err := s.Auth.RequireAdmin(r)
	if err != nil {
		return "", nil, err
	}
	if st, err = auth.RequireStore(admin, r); err != nil {
		return "", nil, err
	}
	for _, check := range may {
		if err := check(st); err != nil {
			return "", nil, err
		}
	}
	return admin.Email, st, nil
}

// affiliate is one row with its coupon.
type affiliate struct {
	id, promotion, email, token string
	code                        *string
	enabled                     bool
	onboarded                   time.Time
}

const columns = `select a.id::text, a.promotion_id::text, a.email, a.access_token, p.code, p.enabled, a.onboarded_at from affiliate a join promotion p on p.id = a.promotion_id`

func (a *affiliate) into() []any {
	return []any{&a.id, &a.promotion, &a.email, &a.token, &a.code, &a.enabled, &a.onboarded}
}

func (a *affiliate) status() string {
	if a.enabled {
		return "Active"
	}
	return "Disabled"
}

// find returns nil for no row.
func find(ctx context.Context, tx *tenancy.Tx, where string, arg any) (*affiliate, error) {
	var a affiliate
	err := tx.QueryRow(ctx, columns+" where "+where, arg).Scan(a.into()...)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	return &a, err
}

func scan[T any](ctx context.Context, tx *tenancy.Tx, into func(*T) []any, sql string, args ...any) ([]T, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		var v T
		if err := rows.Scan(into(&v)...); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

type amounts struct {
	earned, settled, orders, subtotals int64
	last                               *time.Time
}

func amountsOf(ctx context.Context, tx *tenancy.Tx, promotion string) (a amounts, err error) {
	err = tx.QueryRow(ctx, `with counted as (select `+basis+` as basis, `+commission+` as commission from "order" o where o.promotion_id = $1 and `+counted+`)
		select (select coalesce(sum(basis), 0) from counted)::bigint, (select coalesce(sum(commission), 0) from counted)::bigint, (select count(*) from counted),
			coalesce(sum(amount_cents), 0)::bigint, max(settled_at) from affiliate_settle where promotion_id = $1`, promotion).Scan(&a.subtotals, &a.earned, &a.orders, &a.settled, &a.last)
	return a, err
}

func (a amounts) fields() obj {
	return obj{kv("earned", a.earned), kv("settled", a.settled), kv("unsettled", a.earned-a.settled), kv("orders", a.orders), kv("subtotals", a.subtotals), kv("lastSettledAt", jsval.ISOOrNil(a.last))}
}

// List is GET /v1/admin/affiliates.
func (s *Service) List(w http.ResponseWriter, r *http.Request) error {
	_, st, err := s.admit(r)
	if err != nil {
		return err
	}
	items := []obj{}
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		list, err := scan(ctx, tx, (*affiliate).into, columns+" order by a.onboarded_at desc, a.id desc")
		if err != nil {
			return err
		}
		for _, a := range list {
			sums, err := amountsOf(ctx, tx, a.promotion)
			if err != nil {
				return err
			}
			items = append(items, append(obj{kv("id", a.id), kv("email", a.email), kv("accessToken", a.token), kv("promotionId", a.promotion), kv("code", a.code), kv("onboardedAt", jsval.ISO(a.onboarded)),
				kv("status", a.status())}, sums.fields()...))
		}
		return nil
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, obj{kv("items", items), kv("commissionPct", percent)})
}

var notSlug = regexp.MustCompile(`[^a-z0-9]+`)

// couponFor makes a coupon code of what stands before the @.
func couponFor(email string) string {
	name, _, _ := strings.Cut(email, "@")
	s := strings.Trim(notSlug.ReplaceAllString(jsnum.Trim(jsnum.Lower(name)), "-"), "-")
	if s == "" {
		return "item"
	}
	return s
}

func newToken() string {
	var b [24]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func address() reqin.Type { return reqin.String(reqin.Email(), reqin.Max(320)) }

// Onboard is POST /v1/admin/affiliates. The coupon, the affiliate and the welcome mail appear together or not at all.
func (s *Service) Onboard(w http.ResponseWriter, r *http.Request) error {
	b, err := reqin.Body(r, reqin.Shape(field("email", address()), field("code", reqin.Optional(reqin.String(reqin.Min(1), reqin.Max(64)))),
		field("discountPct", reqin.Default(reqin.Int(reqin.AtLeast(0), reqin.AtMost(100)), int64(10)))))
	if err != nil {
		return reqin.AdminError(err)
	}
	actor, st, err := s.admit(r, auth.RequireWrite)
	if err != nil {
		return err
	}
	email, code := b.Text("email"), b.Text("code")
	if code == "" {
		code = couponFor(email)
	}
	code = jsval.Slice(jsval.Upper(code), 24)
	var id string
	token := newToken()
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		var taken bool
		if err := tx.QueryRow(ctx, "select exists (select 1 from promotion where code = $1)", code).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return refuse(http.StatusConflict, "coupon code "+code+" already exists — pass a different code")
		}
		var promotion string
		if err := tx.QueryRow(ctx, "insert into promotion (store_id, code, type, value, enabled) values ($1, $2, 'percentage', $3, true) returning id::text", tx.StoreID(), code, b.Int("discountPct")).Scan(&promotion); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "insert into affiliate (store_id, promotion_id, email, access_token) values ($1, $2, $3, $4) returning id::text", tx.StoreID(), promotion, email, token).Scan(&id); err != nil {
			return err
		}
		if err := effects.Audit(ctx, tx, actor, "affiliate", id, "onboard", map[string]any{"email": email, "code": code}); err != nil {
			return err
		}
		return s.invite(ctx, tx, welcome, email, &code, token, id)
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, obj{kv("id", id), kv("code", code), kv("accessToken", token)})
}

type letter string

const (
	welcome  letter = "affiliate_welcome"
	rotation letter = "affiliate_rotation"
)

// invite queues the mail with the dashboard link. The token stands in the fragment, which browsers send to no server. The
// sender is the deployment's own and the look the default one: the source ignores the store's settings here.
func (s *Service) invite(ctx context.Context, tx *tenancy.Tx, kind letter, email string, code *string, token, dedupe string) error {
	var name, currency string
	var link, discount *string
	if err := tx.QueryRow(ctx, "select name, currency, config->>'storefrontUrl' from store where id = $1", tx.StoreID()).Scan(&name, &currency, &link); err != nil {
		return err
	}
	base := s.Mail.StorefrontURL
	if link != nil {
		base = *link
	}
	i := mail.Invite{Link: strings.TrimSuffix(base, "/") + "/affiliate#t=" + token, Percent: percent}
	if code != nil && *code != "" {
		i.Code = *code
		err := tx.QueryRow(ctx, `select case type when 'percentage' then value || '%' when 'fixed' then to_char(value / 100.0, 'FM999999990.00') || ' ' || $2::text end from promotion where code = $1 limit 1`, *code, currency).Scan(&discount)
		if err != nil && !tenancy.NoRows(err) {
			return err
		}
		if discount != nil {
			i.Discount = *discount
		}
	}
	from := mail.ForApp(effects.Config{StorefrontURL: base, SMTPFrom: s.Mail.SMTPFrom}, name, "")
	message := from.AffiliateWelcome(i)
	if kind == rotation {
		message = from.AffiliateReassigned(i)
	}
	_, err := effects.EnqueueEmail(ctx, tx, effects.Email{Kind: string(kind), Recipient: email, From: s.Mail.SMTPFrom, DedupeKey: string(kind) + ":" + dedupe, Message: message})
	return err
}

// rotate gives the affiliate a new recipient and a new token, which kills the old link, and mails the new recipient.
func (s *Service) rotate(ctx context.Context, tx *tenancy.Tx, a *affiliate, email, actor string) error {
	token := newToken()
	if _, err := tx.Exec(ctx, "update affiliate set email = $2, access_token = $3 where id = $1", a.id, email, token); err != nil {
		return err
	}
	if err := effects.Audit(ctx, tx, actor, "affiliate", a.id, "rotate", map[string]any{"from": a.email, "to": email, "code": a.code}); err != nil {
		return err
	}
	return s.invite(ctx, tx, rotation, email, a.code, token, a.id+":"+email)
}

// Binding is what SyncPromotion did.
type Binding string

const (
	Unchanged Binding = "noop"
	Missing   Binding = "missing"
	Onboarded Binding = "onboarded"
	Rotated   Binding = "rotated"
	unbound   Binding = "unbound"
)

// SyncPromotion makes the affiliate of a promotion agree with promotion.affiliate_email. Call it after every save of a
// promotion: the same address changes nothing, a new one is onboarded, another one replaces the recipient.
func (s *Service) SyncPromotion(ctx context.Context, tx *tenancy.Tx, promotion, actor string) (Binding, error) {
	var code, bound *string
	err := tx.QueryRow(ctx, "select code, affiliate_email from promotion where id = $1", promotion).Scan(&code, &bound)
	if tenancy.NoRows(err) {
		return Missing, nil
	}
	if err != nil || bound == nil {
		return Unchanged, err
	}
	email := jsnum.Lower(jsnum.Trim(*bound))
	if !strings.Contains(email, "@") {
		return Unchanged, nil
	}
	a, err := find(ctx, tx, "a.promotion_id = $1", promotion)
	if err != nil {
		return "", err
	}
	if a != nil {
		if a.email == email {
			return Unchanged, nil
		}
		return Rotated, s.rotate(ctx, tx, a, email, actor)
	}
	var id string
	token := newToken()
	err = tx.QueryRow(ctx, "insert into affiliate (store_id, promotion_id, email, access_token) values ($1, $2, $3, $4) on conflict do nothing returning id::text", tx.StoreID(), promotion, email, token).Scan(&id)
	if tenancy.NoRows(err) { // a save at the same moment onboarded them
		return Unchanged, nil
	}
	if err != nil {
		return "", err
	}
	if err := effects.Audit(ctx, tx, actor, "affiliate", id, "onboard", map[string]any{"email": email, "code": code, "source": "promotion"}); err != nil {
		return "", err
	}
	return Onboarded, s.invite(ctx, tx, welcome, email, code, token, id)
}

// Link is POST /v1/admin/affiliates/link: it binds a promotion to an address, or unbinds it with null.
func (s *Service) Link(w http.ResponseWriter, r *http.Request) error {
	b, err := reqin.Body(r, reqin.Shape(field("promotionId", reqin.String(reqin.UUID())), field("email", reqin.Nullable(address()))))
	if err != nil {
		return reqin.AdminError(err)
	}
	actor, st, err := s.admit(r, auth.RequireWrite)
	if err != nil {
		return err
	}
	result := unbound
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		n, err := tx.Exec(ctx, "update promotion set affiliate_email = $2 where id = $1", b.Text("promotionId"), b.Ptr("email"))
		if err != nil {
			return err
		}
		if n == 0 {
			return refuse(http.StatusNotFound, "promotion not found")
		}
		if b.Ptr("email") != nil {
			result, err = s.SyncPromotion(ctx, tx, b.Text("promotionId"), actor)
		}
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, obj{kv("result", result)})
}

// Reassign is PATCH /v1/admin/affiliates/{id}. Saving the same address does nothing, and then the answer has no code.
func (s *Service) Reassign(w http.ResponseWriter, r *http.Request) error {
	id, err := reqin.Param(r, "id", reqin.String())
	if err != nil {
		return reqin.AdminError(err)
	}
	b, err := reqin.Body(r, reqin.Shape(field("email", address())))
	if err != nil {
		return reqin.AdminError(err)
	}
	actor, st, err := s.admit(r, auth.RequireWrite)
	if err != nil {
		return err
	}
	email := jsnum.Lower(jsnum.Trim(b.Text("email")))
	var code *string
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		a, err := find(ctx, tx, "a.id = $1", id)
		if err != nil {
			return err
		}
		if a == nil {
			return errUnknown
		}
		id = a.id
		if a.email == email {
			return nil
		}
		code = a.code
		return s.rotate(ctx, tx, a, email, actor)
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, obj{kv("id", id), kv("email", email), kv("code", code)})
}

// Settle is POST /v1/admin/affiliates/{id}/settle. It records a payout made elsewhere. What is owed is worked out here, never
// taken from the client, and the payout needs its own permission because it is money outside the order ledger.
func (s *Service) Settle(w http.ResponseWriter, r *http.Request) error {
	id, err := reqin.Param(r, "id", reqin.String())
	if err != nil {
		return reqin.AdminError(err)
	}
	b, err := reqin.Body(r, reqin.Shape(field("amountCents", reqin.Optional(reqin.Int(reqin.AtLeast(1), reqin.AtMost(1_000_000_000)))), field("txRef", reqin.Optional(reqin.String(reqin.Max(255)))),
		field("notes", reqin.Optional(reqin.String(reqin.Max(2000))))))
	if err != nil {
		return reqin.AdminError(err)
	}
	actor, st, err := s.admit(r, auth.RequireWrite, func(st *auth.StoreAccess) error { return auth.RequirePermission(st, "affiliate_payouts") })
	if err != nil {
		return err
	}
	text := func(k string) *string {
		if t := jsnum.Trim(b.Text(k)); t != "" {
			return &t
		}
		return nil
	}
	reference, notes := text("txRef"), text("notes")
	var pay int64
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		// The lock makes payouts of one affiliate wait for each other; without it two at once both see the full amount as owed.
		a, err := find(ctx, tx, "a.id = $1 for update of a", id)
		if err != nil {
			return err
		}
		if a == nil {
			return errUnknown
		}
		sums, err := amountsOf(ctx, tx, a.promotion)
		if err != nil {
			return err
		}
		owed := sums.earned - sums.settled
		if pay = owed; b.Has("amountCents") {
			pay = b.Int("amountCents")
		}
		if pay <= 0 || pay > owed {
			return httpx.NewError(http.StatusConflict, "PAYOUT_OUT_OF_RANGE", fmt.Sprintf("payout must be 1..%d cents (outstanding)", owed))
		}
		// The period begins where the last one ended.
		if _, err := tx.Exec(ctx, `insert into affiliate_settle (store_id, promotion_id, amount_cents, period_start_at, period_end_at, tx_ref, notes)
			values ($1, $2, $3, (select date_trunc('milliseconds', max(period_end_at)) from affiliate_settle where promotion_id = $2), $4, $5, $6)`,
			tx.StoreID(), a.promotion, pay, s.now().UTC().Truncate(time.Millisecond), reference, notes); err != nil {
			return err
		}
		return effects.Audit(ctx, tx, actor, "affiliate", a.id, "settle", map[string]any{"amountCents": pay, "txRef": reference, "notes": notes})
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, obj{kv("settled", pay)})
}

func dollars(cents int64) float64 { return float64(cents) / 100 }
