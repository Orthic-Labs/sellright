package catalog

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// ReviewSettings is store.config.reviews.
type ReviewSettings struct {
	Enabled, AllowGuests, AutoApprove, RequirePurchase bool
}

// ReviewSettingsFromConfig returns the defaults when the block is absent or anything in it is not a known flag.
func ReviewSettingsFromConfig(config json.RawMessage) ReviewSettings {
	def := ReviewSettings{Enabled: true}
	raw, ok := jsval.Get(jsval.Parse(config), "reviews").(map[string]any)
	if !ok {
		return def
	}
	s := def
	fields := map[string]*bool{"enabled": &s.Enabled, "allowGuests": &s.AllowGuests, "autoApprove": &s.AutoApprove, "requirePurchase": &s.RequirePurchase}
	for k, v := range raw {
		b, isFlag := v.(bool)
		if fields[k] == nil || !isFlag {
			return def
		}
		*fields[k] = b
	}
	return s
}

// Distribution counts approved reviews by stars, one to five.
type Distribution struct {
	One   int64 `json:"1"`
	Two   int64 `json:"2"`
	Three int64 `json:"3"`
	Four  int64 `json:"4"`
	Five  int64 `json:"5"`
}

type Rating struct {
	Average      float64 // one decimal
	Count        int64
	Distribution Distribution
}

// Ratings aggregates the approved reviews of each product. A product without one is absent.
func Ratings(ctx context.Context, tx *tenancy.Tx, productIDs []string) (map[string]Rating, error) {
	out := map[string]Rating{}
	if len(productIDs) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `select product_id::text, count(*), sum(rating), count(*) filter (where rating = 1), count(*) filter (where rating = 2),
		count(*) filter (where rating = 3), count(*) filter (where rating = 4), count(*) filter (where rating = 5) from product_review
		where store_id = $1 and status = 'approved' and product_id = any($2::text[]::uuid[]) group by product_id`, tx.StoreID(), productIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var sum int64
		var r Rating
		d := &r.Distribution
		if err := rows.Scan(&id, &r.Count, &sum, &d.One, &d.Two, &d.Three, &d.Four, &d.Five); err != nil {
			return nil, err
		}
		r.Average = jsnum.Round(float64(sum)/float64(r.Count)*10) / 10
		out[id] = r
	}
	return out, rows.Err()
}

type review struct {
	ID            string  `json:"id"`
	AuthorName    string  `json:"authorName"`
	Rating        int64   `json:"rating"`
	Title         *string `json:"title"`
	Body          string  `json:"body"`
	VerifiedBuyer bool    `json:"verifiedBuyer"`
	CreatedAt     string  `json:"createdAt"`
	Reply         *string `json:"reply"`
	RepliedAt     *string `json:"repliedAt"`
}

const slugSource = `/^[a-z0-9][a-z0-9\-_]*$/i`

// The i flag alone does not fold letters outside ASCII into it, as Go's would.
var slugPattern = &shopreq.Pattern{Name: "regex", Source: slugSource, Message: "Invalid string: must match pattern " + slugSource,
	Match: regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9\-_]*$`)}

// Reviews is GET /v1/shop/catalog/products/{slug}/reviews: approved reviews and their aggregate.
func (s *Service) Reviews(w http.ResponseWriter, r *http.Request) error {
	slug := shopreq.Param(r, "slug")
	if slug == "" {
		return shopreq.NoRoute(w)
	}
	// Query and path are two schemas: a bad path is reported only when the query is right.
	q, c := shopreq.ReadQuery(r), &shopreq.Checker{}
	limit := c.IntegerOr(q, "limit", 10, 1, 50)
	offset := c.IntegerOr(q, "offset", 0, 0, 10000)
	sort := c.Choice(q, "sort", "newest", "highest", "lowest")
	if c.Err() == nil {
		c.Text(shopreq.Query{"slug": {slug}}, "slug", 1, 200, slugPattern)
	}
	if err := c.Err(); err != nil {
		return shopreq.Answer(w, err)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	settings, program := ReviewSettingsFromConfig(st.Config), money.LoyaltySettingsFromConfig(st.Config)
	out := struct {
		Enabled         bool         `json:"enabled"`
		AllowGuests     bool         `json:"allowGuests"`
		RequirePurchase bool         `json:"requirePurchase"`
		BonusPoints     int64        `json:"bonusPoints"`
		Average         float64      `json:"average"`
		Count           int64        `json:"count"`
		Distribution    Distribution `json:"distribution"`
		Reviews         []review     `json:"reviews"`
	}{Enabled: settings.Enabled, AllowGuests: settings.AllowGuests, RequirePurchase: settings.RequirePurchase, Reviews: []review{}}
	if program.Enabled {
		out.BonusPoints = program.ReviewBonusPoints
	}
	order := map[string]string{"highest": "rating desc, created_at desc", "lowest": "rating asc, created_at desc"}[sort]
	if order == "" {
		order = "created_at desc"
	}
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		id, err := productID(ctx, tx, slug)
		if err != nil {
			return err
		}
		if id == "" {
			return errReviewProduct
		}
		ratings, err := Ratings(ctx, tx, []string{id})
		if err != nil {
			return err
		}
		out.Average, out.Count, out.Distribution = ratings[id].Average, ratings[id].Count, ratings[id].Distribution
		if !settings.Enabled {
			return nil
		}
		rows, err := tx.Query(ctx, `select id::text, author_name, rating, title, body, verified_buyer, created_at, reply, replied_at from product_review
			where store_id = $1 and product_id = $2 and status = 'approved' order by `+order+`, id desc limit $3 offset $4`, tx.StoreID(), id, limit, offset)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v review
			var created time.Time
			var replied *time.Time
			if err := rows.Scan(&v.ID, &v.AuthorName, &v.Rating, &v.Title, &v.Body, &v.VerifiedBuyer, &created, &v.Reply, &replied); err != nil {
				return err
			}
			v.CreatedAt, v.RepliedAt = jsval.ISO(created), jsval.ISOOrNil(replied)
			out.Reviews = append(out.Reviews, v)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}
