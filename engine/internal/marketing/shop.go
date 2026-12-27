package marketing

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/storekeys"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const slugSource = `/^[a-z0-9][a-z0-9\-_]*$/i`

func reviewBody() reqin.Type {
	opt := reqin.Optional
	return reqin.Shape(field("rating", reqin.Int(reqin.AtLeast(1), reqin.AtMost(5))), field("title", opt(reqin.String(reqin.Trim(), reqin.Max(120)))), field("body", adminreq.Trimmed(10, 5000)),
		field("name", opt(adminreq.Trimmed(1, 60))), field("email", opt(reqin.String(reqin.Trim(), reqin.Max(254)))), field("orderCode", opt(reqin.String(reqin.Trim(), reqin.Max(64)))),
		field("turnstileToken", opt(reqin.String(reqin.Max(4096)))), field("honeypot", opt(reqin.String(reqin.Max(200)))))
}

const (
	reviewsPerHour = 10 // per address
	autoApprove    = "system:auto-approve"
)

// SubmitReview is POST /v1/shop/catalog/products/{slug}/reviews. A guest names an order that contains the product; whether the
// author bought it is always looked up, never believed. The bonus comes with the approval.
func (s *Service) SubmitReview(w http.ResponseWriter, r *http.Request) error {
	slug := shopreq.Param(r, "slug")
	if slug == "" {
		return shopreq.NoRoute(w)
	}
	check := &shopreq.Checker{}
	check.Text(shopreq.Query{"slug": {slug}}, "slug", 1, 200, &shopreq.Pattern{Name: "regex", Source: slugSource, Message: "Invalid string: must match pattern " + slugSource, Match: slugShape})
	if err := check.Err(); err != nil {
		return shopreq.Answer(w, err)
	}
	b, err := reqin.Body(r, reviewBody())
	if err != nil {
		return reqin.Answer(w, err)
	}
	if b.Text("honeypot") != "" { // a bot filled the hidden field: it hears that all went well
		return httpx.WriteJSON(w, http.StatusCreated, obj{kv("id", "00000000-0000-0000-0000-000000000000"), kv("status", "pending"), kv("verifiedBuyer", false)})
	}
	ip, limits := s.ClientIP(r), s.Limiter.Backend()
	retry, err := limits.Check(r.Context(), "review-submit", ratelimit.IPKey(ip), time.Hour, reviewsPerHour)
	if err != nil {
		return err
	}
	if retry > 0 {
		return httpx.TooMany(retry, "too many submissions — try again in "+strconv.Itoa(retry)+"s")
	}
	if err := limits.RecordFailure(r.Context(), "review-submit", ratelimit.IPKey(ip), time.Hour); err != nil {
		return err
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	var customer *auth.Customer
	if token := auth.CustomerToken(r); token != "" {
		if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			customer, err = s.Auth.ResolveCustomer(ctx, tx, token, auth.RenewInWindow)
			return err
		}); err != nil {
			return err
		}
	}
	if customer == nil {
		secret, err := storekeys.Reader{DB: s.DB, Key: s.Key}.Open(r.Context(), st.ID, storekeys.TurnstileForms, s.Turnstile.FormSecret(st.Config))
		if err != nil {
			return err
		}
		if !s.Turnstile.Verify(r.Context(), s.HTTP, secret, b.Text("turnstileToken"), ip) {
			return coded(http.StatusBadRequest, "SECURITY_CHECK_FAILED", "", "security verification failed — please try again")
		}
	}
	var out submitted
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		out, err = s.submit(ctx, tx, st, slug, b, customer)
		return err
	}); err != nil {
		return err
	}
	status := "pending"
	if out.approved {
		status = "approved"
		s.RatingChanged(st.Slug, out.variants...) // the published catalogue carries the rating
	}
	return httpx.WriteJSON(w, http.StatusCreated, obj{kv("id", out.id), kv("status", status), kv("verifiedBuyer", out.verified)})
}

// The i flag alone would not fold letters outside ASCII into it, as Go's would.
var slugShape = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9\-_]*$`)

type submitted struct {
	id                 string
	approved, verified bool
	variants           []string
}

var controls = regexp.MustCompile("[\x00-\x08\x0B\x0C\x0E-\x1F\x7F]")

func printable(s string) string {
	return strings.TrimRightFunc(controls.ReplaceAllString(s, ""), jsval.IsSpace)
}

func displayName(c *auth.Customer) string {
	trimmed := func(p *string) string {
		if p == nil {
			return ""
		}
		return jsnum.Trim(*p)
	}
	first, last := trimmed(c.FirstName), trimmed(c.LastName)
	switch {
	case first == "":
		return "Verified customer"
	case last == "":
		return first
	}
	_, n := utf8.DecodeRuneInString(last)
	return first + " " + jsval.Upper(last[:n]) + "."
}

// bought finds a paid order with the product in it.
const bought = ` from "order" o where o.store_id = $1 and o.state in ('Paid', 'PartiallyRefunded') and exists (select 1 from order_line l join product_variant v on v.id = l.variant_id
	where l.order_id = o.id and v.product_id = $2 and l.quantity - l.edit_removed_qty > 0)`

func proof(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) (*string, error) {
	var id string
	err := tx.QueryRow(ctx, sql, args...).Scan(&id)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	return &id, err
}

func (s *Service) submit(ctx context.Context, tx *tenancy.Tx, st *stores.Store, slug string, b *reqin.Object, c *auth.Customer) (out submitted, err error) {
	settings := catalog.ReviewSettingsFromConfig(st.Config)
	if !settings.Enabled {
		return out, coded(http.StatusForbidden, "REVIEWS_DISABLED", "", "reviews are not enabled")
	}
	var product string
	err = tx.QueryRow(ctx, "select id::text from product where store_id = $1 and slug = $2 and status = 'active' and deleted_at is null", tx.StoreID(), slug).Scan(&product)
	if tenancy.NoRows(err) {
		return out, coded(http.StatusNotFound, "PRODUCT_NOT_FOUND", "", "product not found")
	}
	if err != nil {
		return out, err
	}
	unbought := coded(http.StatusForbidden, "PURCHASE_REQUIRED", "", "only customers who bought this product can review it")
	name, email := b.Text("name"), ""
	var customer, order *string
	if c != nil {
		if !c.EmailVerified {
			return out, coded(http.StatusForbidden, "EMAIL_NOT_VERIFIED", "", "verify your email before writing a review")
		}
		email, customer = auth.NormalizeEmail(c.Email), &c.ID
		if name == "" {
			name = displayName(c)
		}
		mine, args := auth.OrderProvenanceSQL("o", 4, c)
		order, err = proof(ctx, tx, "select o.id::text"+bought+" and o.customer_id = $3 and "+mine+" order by o.created_at desc, o.id desc limit 1", append([]any{tx.StoreID(), product, c.ID}, args...)...)
	} else {
		if !settings.AllowGuests || b.Text("email") == "" || b.Text("orderCode") == "" {
			return out, coded(http.StatusUnauthorized, "SIGN_IN_REQUIRED", "", "sign in to write a review")
		}
		if email = auth.NormalizeEmail(b.Text("email")); name == "" {
			name = "Verified customer"
		}
		order, err = proof(ctx, tx, "select o.id::text"+bought+" and o.code = $3 and lower(coalesce(o.metadata->'contact'->>'email', '')) = $4 limit 1", tx.StoreID(), product, b.Text("orderCode"), email)
	}
	if err != nil {
		return out, err
	}
	if order == nil && (c == nil || settings.RequirePurchase) {
		return out, unbought
	}
	var title *string
	if t := b.Text("title"); t != "" {
		t = printable(t)
		title = &t
	}
	out.verified = order != nil
	err = tx.QueryRow(ctx, `insert into product_review (store_id, product_id, customer_id, order_id, author_name, author_email, rating, title, body, status, verified_buyer)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'pending', $10) on conflict do nothing returning id::text`, tx.StoreID(), product, customer, order, printable(name), email, b.Int("rating"), title,
		printable(b.Text("body")), out.verified).Scan(&out.id)
	if tenancy.NoRows(err) {
		return out, coded(http.StatusConflict, "ALREADY_REVIEWED", "", "you have already reviewed this product")
	}
	if err != nil || !settings.AutoApprove {
		return out, err
	}
	out.approved = true
	if _, err := s.PublishReview(ctx, tx, out.id, autoApprove); err != nil {
		return out, err
	}
	out.variants, err = adminreq.Scan(ctx, tx, func(id *string) []any { return []any{id} }, "select id::text from product_variant where product_id = $1", product)
	return out, err
}

// AppSiteAssociation is GET /.well-known/apple-app-site-association: the iOS apps that belong to the domain, so that they may
// offer the passwords saved for it. It is served here and not as a file because Apple wants the JSON content type.
func (s *Service) AppSiteAssociation(w http.ResponseWriter, _ *http.Request) error {
	doc, ids := obj{}, []any{}
	for id := range strings.SplitSeq(s.AppIDs, ",") {
		if id = jsnum.Trim(id); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) > 0 {
		doc = obj{kv("webcredentials", obj{kv("apps", ids)})}
	}
	for _, more := range s.AppLinks {
		for _, f := range more() {
			apps, listed := adminreq.At(f.Value, "apps").([]any)
			if listed && (f.Key == "webcredentials" || f.Key == "appclips") { // both parts count
				all, _ := adminreq.At(doc, f.Key, "apps").([]any)
				all = slices.Clone(all)
				for _, a := range apps {
					if !slices.Contains(all, a) {
						all = append(all, a)
					}
				}
				f.Value = adminreq.Set(adminreq.Object(f.Value), "apps", all)
			}
			doc = adminreq.Set(doc, f.Key, f.Value)
		}
	}
	if len(doc) == 0 {
		return coded(http.StatusNotFound, "NOT_FOUND", "", "not found")
	}
	return httpx.WriteJSON(w, http.StatusOK, doc)
}
