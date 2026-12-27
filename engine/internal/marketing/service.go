// Package marketing is the side of the admin that brings customers back: discounts, the mailing list, subscribers, gift cards,
// loyalty points, account credit and the waiting-list report; and, for the shop, new reviews, the newsletter links of the
// previous platform and the file that lets an iOS app offer saved passwords.
//
// Points and credit change only through their ledgers (internal/loyalty, internal/credit), and an agent never moves either.
package marketing

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/account/turnstile"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/affiliate"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Deps is everything the routes need. AppIDs and AppLinks may be empty.
type Deps struct {
	DB         *tenancy.DB
	Auth       *auth.Service
	Cache      *cache.Service
	Locker     *locks.Locker
	Loyalty    *loyalty.Service
	Credit     *credit.Service
	Affiliates *affiliate.Service
	Outbound   *outbound.Client // to the store's own Listmonk server
	Limiter    *ratelimit.Limiter
	ClientIP   func(*http.Request) string
	StoreFor   func(*http.Request) (*stores.Store, error)
	Turnstile  turnstile.Config
	HTTP       *http.Client // for Cloudflare, whose address is a constant
	// StoreChanged drops the store from this process's cache.
	StoreChanged func(slug string)
	// PublishReview approves a review: *admincatalog.Service has it. RatingChanged announces the product's new rating.
	PublishReview func(ctx context.Context, tx *tenancy.Tx, id, actor string) (points int64, err error)
	RatingChanged func(storeSlug string, variantIDs ...string)
	AppIDs        string       // AASA_APP_IDS
	AppLinks      []func() obj // what private builds add to the app file, later ones over earlier ones
	Log           *slog.Logger
	Key           secrets.Key // seals and opens the store's keys
}

// Service answers the routes.
type Service struct {
	Deps
	desk    adminreq.Desk
	configs adminreq.Configs
	now     func() time.Time
}

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Auth == nil || d.Cache == nil || d.Locker == nil || d.Loyalty == nil || d.Credit == nil || d.Affiliates == nil || d.Outbound == nil || d.Limiter == nil ||
		d.ClientIP == nil || d.StoreFor == nil || d.HTTP == nil || d.StoreChanged == nil || d.PublishReview == nil || d.RatingChanged == nil || d.Log == nil {
		return nil, errors.New("marketing: a dependency is missing")
	}
	return &Service{Deps: d, desk: adminreq.Desk{DB: d.DB, Auth: d.Auth}, configs: adminreq.Configs{DB: d.DB, Cache: d.Cache, Changed: d.StoreChanged, Log: d.Log}, now: time.Now}, nil
}

func (s *Service) nowMS() time.Time { return s.now().UTC().Truncate(time.Millisecond) }

type (
	call = adminreq.Call
	obj  = adminreq.Obj
)

var (
	kv     = adminreq.KV
	field  = adminreq.Field
	refuse = adminreq.Refuse
	coded  = adminreq.Coded
)

// maxInt4 is what the integer columns hold. A larger number is the client's error, not a failure of the database.
const maxInt4 = 1<<31 - 1

func whole() reqin.Type { return reqin.Int(reqin.AtLeast(-maxInt4-1), reqin.AtMost(maxInt4)) }

// nonZero is a whole number that is not 0 and at most limit away from it.
func nonZero(limit int64) reqin.Type {
	return reqin.Union(reqin.Int(reqin.AtLeast(1), reqin.AtMost(limit)), reqin.Int(reqin.AtLeast(-limit), reqin.AtMost(-1)))
}

func found(err error, missing string) error {
	if tenancy.NoRows(err) {
		return refuse(http.StatusNotFound, missing)
	}
	return err
}

// day is the time an admin typed, or nil for none.
func day(b *reqin.Object, name string) (*time.Time, error) {
	text := b.Text(name)
	if text == "" {
		return nil, nil
	}
	at, ok := adminreq.ISODate(text)
	if !ok {
		return nil, &httpx.Error{Status: http.StatusBadRequest, Code: "VALIDATION_ERROR", Param: name, Message: "invalid request"}
	}
	return &at, nil
}

func csv(w http.ResponseWriter, name, body string) error {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.WriteHeader(http.StatusOK)
	_, err := w.Write([]byte(body))
	return err
}

// Routes are the patterns this package serves. A discount used to be called a promotion: the old paths are the same handlers.
func (s *Service) Routes() map[string]adminreq.Handler {
	routes := map[string]adminreq.Handler{
		"GET /v1/admin/marketing/config":                  s.ListServer(),
		"PATCH /v1/admin/marketing/config":                s.SetListServer(),
		"GET /v1/admin/marketing/lists":                   s.Lists(),
		"POST /v1/admin/marketing/sync":                   s.SyncCustomers(),
		"POST /v1/admin/marketing/campaigns":              s.CreateCampaign(),
		"GET /v1/admin/subscribers":                       s.Subscribers(),
		"GET /v1/admin/subscribers/export":                s.ExportSubscribers(),
		"GET /v1/admin/subscribers/stats":                 s.SubscriberStats(),
		"GET /v1/admin/gift-cards":                        s.GiftCards(),
		"POST /v1/admin/gift-cards":                       s.IssueGiftCard(),
		"PATCH /v1/admin/gift-cards/{id}":                 s.EditGiftCard(),
		"GET /v1/admin/loyalty/settings":                  s.LoyaltySettings(),
		"PUT /v1/admin/loyalty/settings":                  s.SetLoyaltySettings(),
		"GET /v1/admin/loyalty/summary":                   s.LoyaltySummary(),
		"POST /v1/admin/loyalty/ledger/{id}/reverse":      s.ReverseBonus(),
		"GET /v1/admin/customers/{id}/loyalty":            s.CustomerPoints(),
		"POST /v1/admin/customers/{id}/loyalty/adjust":    s.AdjustPoints(),
		"GET /v1/admin/account-credit":                    s.Credits(),
		"GET /v1/admin/account-credit/{id}":               s.CreditDetail(),
		"POST /v1/admin/account-credit/issue":             s.IssueCredit(),
		"POST /v1/admin/account-credit/issue-batch":       s.IssueCredits(),
		"POST /v1/admin/account-credit/{id}/adjust":       s.AdjustCredit(),
		"POST /v1/admin/account-credit/{id}/status":       s.SetCreditStatus(),
		"POST /v1/admin/account-credit/{id}/restore":      s.RestoreCredit(),
		"GET /v1/admin/waitlist/report":                   s.Waitlist(),
		"GET /v1/admin/waitlist/report.csv":               s.WaitlistCSV(),
		"POST /v1/shop/catalog/products/{slug}/reviews":   s.SubmitReview,
		"POST /v1/shop/newsletter/legacy/{action}/{uuid}": s.LegacyNewsletter,
		"GET /.well-known/apple-app-site-association":     s.AppSiteAssociation,
	}
	for _, path := range []string{"/v1/admin/discounts", "/v1/admin/promotions"} {
		routes["GET "+path], routes["POST "+path] = s.Discounts(), s.CreateDiscount()
		routes["GET "+path+"/{id}"], routes["PATCH "+path+"/{id}"], routes["DELETE "+path+"/{id}"] = s.Discount(), s.EditDiscount(), s.DeleteDiscount()
	}
	return routes
}
