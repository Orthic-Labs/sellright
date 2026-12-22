package content

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/shipping"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// StripeKeys resolves a store's Stripe credentials; *stripe.Service does.
type StripeKeys interface {
	Resolve(ctx context.Context, storeID string, mode gateway.Mode) (stripe.Creds, error)
}

// SignIn holds the deployment's sign-in settings. A store's own config overrides the first two.
type SignIn struct {
	MagicLink      bool   // MAGIC_LINK_ENABLED
	GoogleClientID string // GOOGLE_CLIENT_ID
	Passkeys       bool   // PASSKEYS_ENABLED
}

// Deps is everything the routes need. All fields are required; the zero SignIn offers no optional sign-in.
type Deps struct {
	DB       *tenancy.DB
	StoreFor func(*http.Request) (*Store, error)
	Stripe   StripeKeys
	Accounts *gateway.Accounts
	SignIn   SignIn
}

// Service answers the routes. It keeps no state.
type Service struct {
	Deps
	now func() time.Time
}

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.StoreFor == nil || d.Stripe == nil || d.Accounts == nil {
		return nil, errors.New("content: a dependency is missing")
	}
	return &Service{Deps: d, now: time.Now}, nil
}

type image struct {
	ID   string `json:"id"`
	Path string `json:"path"`
}

type postHead struct {
	ID          string          `json:"id"`
	Title       string          `json:"title"`
	Slug        string          `json:"slug"`
	Excerpt     *string         `json:"excerpt"`
	AuthorName  *string         `json:"authorName"`
	ReadingTime *int64          `json:"readingTime"`
	PublishDate *string         `json:"publishDate"`
	CreatedAt   string          `json:"createdAt"`
	UpdatedAt   string          `json:"updatedAt"`
	Tags        json.RawMessage `json:"tags"`
	Image       *image          `json:"featuredImage"`
}

type post struct {
	ID             string          `json:"id"`
	Title          string          `json:"title"`
	Slug           string          `json:"slug"`
	Excerpt        *string         `json:"excerpt"`
	BodyHTML       *string         `json:"bodyHtml"`
	AuthorName     *string         `json:"authorName"`
	ReadingTime    *int64          `json:"readingTime"`
	PublishDate    *string         `json:"publishDate"`
	CreatedAt      string          `json:"createdAt"`
	UpdatedAt      string          `json:"updatedAt"`
	SEOTitle       *string         `json:"seoTitle"`
	SEODescription *string         `json:"seoDescription"`
	Tags           json.RawMessage `json:"tags"`
	Image          *image          `json:"featuredImage"`
}

const (
	postColumns = `blog_post.id::text, blog_post.title, blog_post.slug, blog_post.excerpt, blog_post.author_name, blog_post.reading_time, blog_post.publish_date,
		blog_post.created_at, blog_post.updated_at, blog_post.tags::text, asset.id::text, asset.path, blog_post.body_html, blog_post.seo_title, blog_post.seo_description
		from blog_post left join asset on asset.id = blog_post.featured_asset_id where `
	visible = `(blog_post.is_published = true and (blog_post.publish_date is null or blog_post.publish_date <= $1))`
)

func scanPost(row interface{ Scan(...any) error }) (*post, error) {
	var p post
	var published *time.Time
	var created, updated time.Time
	var tags, imageID, imagePath *string
	err := row.Scan(&p.ID, &p.Title, &p.Slug, &p.Excerpt, &p.AuthorName, &p.ReadingTime, &published, &created, &updated, &tags, &imageID, &imagePath, &p.BodyHTML, &p.SEOTitle, &p.SEODescription)
	if err != nil {
		return nil, err
	}
	p.PublishDate, p.CreatedAt, p.UpdatedAt = jsval.ISOOrNil(published), jsval.ISO(created), jsval.ISO(updated)
	if imageID != nil && imagePath != nil {
		p.Image = &image{*imageID, *imagePath}
	}
	p.Tags, err = jsval.Canonical(tags)
	return &p, err
}

// Posts is GET /v1/shop/blog: published posts whose date has come, newest first.
func (s *Service) Posts(w http.ResponseWriter, r *http.Request) error {
	q, c := shopreq.ReadQuery(r), &shopreq.Checker{}
	take := c.IntegerOr(q, "take", 20, 1, 100)
	skip := c.IntegerOr(q, "skip", 0, 0, 100000)
	if err := c.Err(); err != nil {
		return shopreq.Answer(w, err)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	out := struct {
		Items []postHead `json:"items"`
		Total int64      `json:"totalItems"`
	}{Items: []postHead{}}
	now := s.now()
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, "select "+postColumns+visible+" order by blog_post.publish_date desc nulls last, blog_post.id desc limit $2 offset $3", now, take, skip)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			p, err := scanPost(rows)
			if err != nil {
				return err
			}
			out.Items = append(out.Items, postHead{p.ID, p.Title, p.Slug, p.Excerpt, p.AuthorName, p.ReadingTime, p.PublishDate, p.CreatedAt, p.UpdatedAt, p.Tags, p.Image})
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "select count(*) from blog_post where "+visible, now).Scan(&out.Total)
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

var errPost = httpx.NewError(http.StatusNotFound, "POST_NOT_FOUND", "post not found")

// Post is GET /v1/shop/blog/{slug}.
func (s *Service) Post(w http.ResponseWriter, r *http.Request) error {
	slug := shopreq.Param(r, "slug")
	if slug == "" {
		return shopreq.NoRoute(w)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	var p *post
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		p, err = scanPost(tx.QueryRow(ctx, "select "+postColumns+visible+" and blog_post.slug = $2 limit 1", s.now(), slug))
		if tenancy.NoRows(err) {
			return errPost
		}
		return err
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, p)
}

// ShippingMethods is GET /v1/shop/shipping-methods: the methods a cart of this value may use in this country.
func (s *Service) ShippingMethods(w http.ResponseWriter, r *http.Request) error {
	q, c := shopreq.ReadQuery(r), &shopreq.Checker{}
	var about shipping.Context
	if country := c.OptionalText(q, "country", shopreq.NoLimit, shopreq.NoLimit); country != nil {
		about.Country = *country
	}
	about.Subtotal = c.IntegerOr(q, "subtotal", 0, shopreq.NoLimit, shopreq.NoLimit)
	if n, ok := c.Integer(q, "discountedSubtotalWithTax", 0, shopreq.NoLimit); ok {
		about.DiscountedSubtotalWithTax = &n
	}
	if err := c.Err(); err != nil {
		return shopreq.Answer(w, err)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	type method struct {
		Code string `json:"code"`
		Name string `json:"name"`
		Rate int64  `json:"rate"`
	}
	out := struct {
		Methods []method `json:"methods"`
	}{[]method{}}
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		enabled, err := shipping.EnabledMethods(ctx, tx)
		if err != nil {
			return err
		}
		for _, m := range enabled {
			ok, err := shipping.Eligible(m.Calculator, about)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			rate, err := shipping.Rate(m.Calculator)
			if err != nil {
				return err
			}
			out.Methods = append(out.Methods, method{m.Code, m.Name, rate})
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

const uuidSource = `/^([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}|00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff)$/`

var uuidPattern = &shopreq.Pattern{Name: "uuid", Source: uuidSource, Message: "Invalid UUID", Match: regexp.MustCompile(uuidSource[1 : len(uuidSource)-1])}

// landing answers the GET of an e-mailed link with a form that posts back to the same address. It changes nothing and is the
// same for every token: mail scanners open links.
func landing(title, sentence, button string, noStore bool) func(http.ResponseWriter, *http.Request) error {
	page := `<!doctype html><html><head><meta charset="utf-8"><title>` + title + `</title></head>
   <body style="font-family:-apple-system,Segoe UI,Roboto,sans-serif;max-width:480px;margin:48px auto;padding:0 24px;color:#222">
     <h2 style="margin:0 0 12px">` + title + `</h2>
     <p style="line-height:1.5"><p>` + sentence + `</p>
      <form method="post" action="">
        <button type="submit" style="display:inline-block;padding:10px 16px;background:#222;color:#fff;border:none;border-radius:6px;font-size:14px;cursor:pointer">` + button + `</button>
      </form></p>
   </body></html>`
	return func(w http.ResponseWriter, r *http.Request) error {
		token := shopreq.Param(r, "token")
		if token == "" {
			return shopreq.NoRoute(w)
		}
		c := &shopreq.Checker{}
		c.Text(shopreq.Query{"token": {token}}, "token", shopreq.NoLimit, shopreq.NoLimit, uuidPattern)
		if err := c.Err(); err != nil {
			return shopreq.Answer(w, err)
		}
		if noStore {
			w.Header().Set("Cache-Control", "no-store")
		}
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		_, err := w.Write([]byte(page))
		return err
	}
}

// ConfirmPage is GET /v1/shop/subscriber/confirm/{token}.
func (s *Service) ConfirmPage(w http.ResponseWriter, r *http.Request) error {
	return landing("Confirm your subscription", "Click the button below to confirm your subscription.", "Confirm subscription", true)(w, r)
}

// UnsubscribePage is GET /v1/shop/subscriber/unsubscribe/{token}.
func (s *Service) UnsubscribePage(w http.ResponseWriter, r *http.Request) error {
	return landing("Manage your subscription", "If you no longer want to receive these emails, click the button below.", "Unsubscribe", false)(w, r)
}

// RestockCancelPage is GET /v1/shop/restock-request/cancel/{token}.
func (s *Service) RestockCancelPage(w http.ResponseWriter, r *http.Request) error {
	return landing("Cancel stock notification", "You asked to be notified when an item comes back in stock. Click below to cancel that request.", "Cancel notification", false)(w, r)
}
