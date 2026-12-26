package admincatalog

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/affiliate/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/content"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	noReview = "review not found"
	// publicFrom is the number of approved reviews from which a product page shows its reviews, and with them the #reviews
	// anchor that the mail links to. The storefront holds the same number.
	publicFrom = 5
)

type review struct {
	ID            string  `json:"id"`
	ProductID     string  `json:"productId"`
	ProductName   *string `json:"productName"`
	ProductSlug   *string `json:"productSlug"`
	CustomerID    *string `json:"customerId"`
	AuthorName    string  `json:"authorName"`
	AuthorEmail   string  `json:"authorEmail"`
	Rating        int64   `json:"rating"`
	Title         *string `json:"title"`
	Body          string  `json:"body"`
	Status        string  `json:"status"`
	VerifiedBuyer bool    `json:"verifiedBuyer"`
	Reply         *string `json:"reply"`
	RepliedAt     *string `json:"repliedAt"`
	BonusPoints   int64   `json:"bonusPoints"`
	ModeratedBy   *string `json:"moderatedBy"`
	ModeratedAt   *string `json:"moderatedAt"`
	CreatedAt     string  `json:"createdAt"`

	replied, moderated *time.Time
	created            time.Time
}

// Reviews is GET /v1/admin/reviews.
func (s *Service) Reviews() Handler {
	query := page(25, field("status", reqin.Default(reqin.Enum("pending", "approved", "rejected", "all"), "pending")), field("q", reqin.Optional(reqin.String(reqin.Trim(), reqin.Max(200)))))
	return s.route(input{query: query}, func(c *call) error {
		var rows []review
		var total int64
		var counts struct {
			Pending  int64 `json:"pending"`
			Approved int64 `json:"approved"`
			Rejected int64 `json:"rejected"`
		}
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			from := ` from product_review r left join product p on p.id = r.product_id where r.store_id = $1 and ($2 = 'all' or r.status = $2)
				and ($3 = '%%' or r.body ilike $3 or r.title ilike $3 or r.author_name ilike $3 or r.author_email ilike $3 or p.name ilike $3)`
			args := []any{tx.StoreID(), c.query.Text("status"), "%" + c.query.Text("q") + "%"}
			if err := tx.QueryRow(ctx, "select count(*)::int"+from, args...).Scan(&total); err != nil {
				return err
			}
			limit, offset := c.window()
			if rows, err = scan(ctx, tx, func(r *review) []any {
				return []any{&r.ID, &r.ProductID, &r.ProductName, &r.ProductSlug, &r.CustomerID, &r.AuthorName, &r.AuthorEmail, &r.Rating, &r.Title, &r.Body, &r.Status, &r.VerifiedBuyer,
					&r.Reply, &r.replied, &r.BonusPoints, &r.ModeratedBy, &r.moderated, &r.created}
			}, `select r.id::text, r.product_id::text, p.name, p.slug, r.customer_id::text, r.author_name, r.author_email, r.rating, r.title, r.body, r.status, r.verified_buyer,
				r.reply, r.replied_at, r.bonus_points, r.moderated_by, r.moderated_at, r.created_at`+from+` order by r.created_at desc, r.id desc limit $4 offset $5`, append(args, limit, offset)...); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `select count(*) filter (where status = 'pending'), count(*) filter (where status = 'approved'), count(*) filter (where status = 'rejected')
				from product_review where store_id = $1`, tx.StoreID()).Scan(&counts.Pending, &counts.Approved, &counts.Rejected)
		}); err != nil {
			return err
		}
		for i := range rows {
			r := &rows[i]
			r.RepliedAt, r.ModeratedAt, r.CreatedAt = jsval.ISOOrNil(r.replied), jsval.ISOOrNil(r.moderated), jsval.ISO(r.created)
		}
		return c.ok(obj{kv("items", rows), kv("total", total), kv("page", c.query.Int("page")), kv("pageSize", c.query.Int("pageSize")), kv("counts", counts)})
	})
}

type decision string

const (
	approve decision = "approve"
	reject  decision = "reject"
	remove  decision = "delete"
)

func reviewID() reqin.Type { return reqin.String(reqin.GUID()) }

func (s *Service) moderate(d decision) Handler {
	in := writing("id", nil)
	in.id = reviewID()
	return s.route(in, func(c *call) error {
		var product string
		var points int64
		var variants []string
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			err := tx.QueryRow(ctx, "select product_id::text from product_review where id = $1 and store_id = $2", c.id, tx.StoreID()).Scan(&product)
			if tenancy.NoRows(err) {
				return errMissing
			}
			if err != nil {
				return err
			}
			switch d {
			case approve:
				if points, err = s.PublishReview(ctx, tx, strings.ToLower(c.id), c.actor); err != nil {
					return err
				}
			case reject:
				if err := s.decide(ctx, tx, c.id, "rejected", c.actor); err != nil {
					return err
				}
			case remove:
				if _, err := tx.Exec(ctx, "delete from product_review where id = $1", c.id); err != nil {
					return err
				}
			}
			if err := c.audit(ctx, tx, "review", c.id, "review_"+string(d), obj{kv("productId", product), kv("bonusPoints", points)}); err != nil {
				return err
			}
			variants, err = scan(ctx, tx, func(id *string) []any { return []any{id} }, "select id::text from product_variant where product_id = $1", product)
			return err
		}); err != nil {
			return found(err, noReview)
		}
		s.Publish.StockChanged(c.st.Slug, variants...) // the published catalogue carries the rating
		return c.ok(obj{kv("ok", true), kv("bonusPoints", points)})
	})
}

func (s *Service) decide(ctx context.Context, tx *tenancy.Tx, id, status, actor string) error {
	_, err := tx.Exec(ctx, "update product_review set status = $2, moderated_by = $3, moderated_at = $4, updated_at = $4 where id = $1", id, status, actor, s.nowMS())
	return err
}

// PublishReview approves a review, pays its bonus and tells the author. A review that is public already only has its bonus
// looked at, which the ledger pays once. The caller announces the product's new rating after the commit.
func (s *Service) PublishReview(ctx context.Context, tx *tenancy.Tx, id, actor string) (points int64, err error) {
	var product, status, author string
	var customer *string
	if err := tx.QueryRow(ctx, "select product_id::text, status, author_email, customer_id::text from product_review where id = $1 and store_id = $2", id, tx.StoreID()).
		Scan(&product, &status, &author, &customer); err != nil {
		return 0, err
	}
	if status != "approved" {
		if err := s.decide(ctx, tx, id, "approved", actor); err != nil {
			return 0, err
		}
	}
	if points, _, err = s.Loyalty.GrantReview(ctx, tx, id); err != nil || status == "approved" {
		return points, err
	}
	return points, s.tellAuthor(ctx, tx, id, product, author, customer, points)
}

func (s *Service) tellAuthor(ctx context.Context, tx *tenancy.Tx, id, product, author string, customer *string, points int64) error {
	var name, slug string
	var st stores.Store
	if err := tx.QueryRow(ctx, "select p.name, p.slug, s.name, s.config from product p join store s on s.id = p.store_id where p.id = $1", product).Scan(&name, &slug, &st.Name, &st.Config); err != nil {
		return err
	}
	m := mail.Review{Product: name, Points: points}
	if customer != nil {
		b, err := loyalty.Balance(ctx, tx, *customer, s.now())
		if err != nil {
			return err
		}
		m.Balance = &b.Available
	}
	ratings, err := catalog.Ratings(ctx, tx, []string{product})
	if err != nil {
		return err
	}
	from := mail.ForStore(s.Mail, st.Name, st.Config)
	seo := content.SEOFor(&st)
	if m.URL = from.StorefrontURL + seo.ProductPath(slug); ratings[product].Count >= publicFrom {
		m.URL += "#reviews"
	}
	_, err = effects.EnqueueEmail(ctx, tx, effects.Email{Kind: "review_approved", Recipient: author, From: from.From, DedupeKey: "review_approved:" + id, Message: from.ReviewApproved(m)})
	return err
}

// ApproveReview, RejectReview and DeleteReview are POST /v1/admin/reviews/{id}/approve, .../reject and DELETE /v1/admin/reviews/{id}.
func (s *Service) ApproveReview() Handler { return s.moderate(approve) }
func (s *Service) RejectReview() Handler  { return s.moderate(reject) }
func (s *Service) DeleteReview() Handler  { return s.moderate(remove) }

var controls = regexp.MustCompile("[\x00-\x08\x0B\x0C\x0E-\x1F\x7F]")

// ReplyToReview is PUT /v1/admin/reviews/{id}/reply. null or blank removes the reply.
func (s *Service) ReplyToReview() Handler {
	in := writing("id", reqin.Shape(field("reply", reqin.Nullable(reqin.String(reqin.Trim(), reqin.Max(2000))))))
	in.id = reviewID()
	return s.route(in, func(c *call) error {
		var reply *string
		var at *time.Time
		if text := c.body.Text("reply"); text != "" {
			text = strings.TrimRightFunc(controls.ReplaceAllString(text, ""), jsval.IsSpace)
			reply = &text
			if now := s.nowMS(); text != "" {
				at = &now
			}
		}
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			n, err := tx.Exec(ctx, "update product_review set reply = $3, replied_at = $4, updated_at = $5 where id = $1 and store_id = $2", c.id, tx.StoreID(), reply, at, s.nowMS())
			if err != nil {
				return err
			}
			if n == 0 {
				return errMissing
			}
			return c.audit(ctx, tx, "review", c.id, "review_reply", obj{kv("cleared", jsnum.Trim(c.body.Text("reply")) == "")})
		}); err != nil {
			return found(err, noReview)
		}
		return c.ok(done)
	})
}

func shownSettings(config json.RawMessage) obj {
	r := catalog.ReviewSettingsFromConfig(config)
	return obj{kv("enabled", r.Enabled), kv("allowGuests", r.AllowGuests), kv("autoApprove", r.AutoApprove), kv("requirePurchase", r.RequirePurchase)}
}

// ReviewSettings is GET /v1/admin/reviews-settings.
func (s *Service) ReviewSettings() Handler {
	return s.route(input{}, func(c *call) error {
		var config json.RawMessage
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			return tx.QueryRow(ctx, "select config from store where id = $1", tx.StoreID()).Scan(&config)
		}); err != nil {
			return err
		}
		return c.ok(shownSettings(config))
	})
}

// UpdateReviewSettings is PUT /v1/admin/reviews-settings.
func (s *Service) UpdateReviewSettings() Handler {
	flag := func(def bool) reqin.Type { return reqin.Default(reqin.Bool(), def) }
	body := reqin.Shape(field("enabled", flag(true)), field("allowGuests", flag(false)), field("autoApprove", flag(false)), field("requirePurchase", flag(false)), field("expected", reqin.Any())).Strict()
	in := writing("", body)
	in.may = append(in.may, auth.RequireManage)
	return s.route(in, func(c *call) error {
		sent := without(c.body, "expected")
		if _, err := s.editConfig(c, func(config obj) obj { return set(config, "reviews", sent) }, func(ctx context.Context, tx *tenancy.Tx, e changed) error {
			before, err := encoded(e.before)
			if err != nil {
				return err
			}
			was := shownSettings(json.RawMessage(before))
			if err := adminreq.Unchanged(c.body.Value("expected"), was); err != nil {
				return err
			}
			return c.audit(ctx, tx, "store", tx.StoreID(), "settings_update", obj{kv("section", "reviews"), kv("before", was), kv("after", sent)})
		}); err != nil {
			return err
		}
		return c.ok(sent)
	})
}
