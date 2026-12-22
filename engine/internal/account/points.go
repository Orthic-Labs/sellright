package account

import (
	"context"
	"net/http"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// program is what a shopper may know of the points program.
type program struct {
	Enabled                    bool                      `json:"enabled"`
	EarnRatePerDollar          int64                     `json:"earnRatePerDollar"`
	PointsPerDollarOff         int64                     `json:"pointsPerDollarOff"`
	MinRedeemPoints            int64                     `json:"minRedeemPoints"`
	MaxRedeemPercentOfSubtotal *int64                    `json:"maxRedeemPercentOfSubtotal"`
	ExpiryDays                 *int64                    `json:"expiryDays"`
	ReviewBonusPoints          int64                     `json:"reviewBonusPoints"`
	ReviewBonusVerifiedOnly    bool                      `json:"reviewBonusVerifiedOnly"`
	SignupBonusPoints          int64                     `json:"signupBonusPoints"`
	FirstOrderBonusPoints      int64                     `json:"firstOrderBonusPoints"`
	BirthdayBonusPoints        int64                     `json:"birthdayBonusPoints"`
	ProductMultipliers         []money.ProductMultiplier `json:"productMultipliers"`
}

type activity struct {
	Kind      string  `json:"kind"`
	Points    int64   `json:"points"`
	CreatedAt string  `json:"createdAt"`
	ExpiresAt *string `json:"expiresAt"`
	OrderCode *string `json:"orderCode"`
	Label     *string `json:"label"`
}

type birthday struct {
	Month int64 `json:"month"`
	Day   int64 `json:"day"`
}

func bonusLabel(r loyalty.PageRow) *string {
	if r.Kind != "bonus" {
		return nil
	}
	label := "Bonus"
	rule, _ := jsval.Text(jsval.Get(jsval.Parse(r.Metadata), "rule"))
	switch b := loyalty.Bonus(rule); b {
	case loyalty.BonusReview, loyalty.BonusSignup, loyalty.BonusFirstOrder, loyalty.BonusBirthday:
		label = b.Label()
	}
	return &label
}

// Points is GET /v1/shop/account/loyalty. Points can be spent only at checkout and earned only by orders; nothing here
// writes them.
func (s *Service) Points(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	p := money.LoyaltySettingsFromConfig(st.Config)
	signup := p.SignupBonusPoints
	if signup < 0 || p.SignupBonusSince == nil || *p.SignupBonusSince == "" {
		signup = 0
	}
	out := struct {
		Program        program    `json:"program"`
		Currency       string     `json:"currency"`
		Balance        int64      `json:"balance"`
		Available      int64      `json:"available"`
		AvailableValue int64      `json:"availableValue"` // in cents
		Activity       []activity `json:"activity"`
		Birthday       *birthday  `json:"birthday"`
	}{Program: program{p.Enabled, p.EarnRatePerDollar, p.PointsPerDollarOff, p.MinRedeemPoints, p.MaxRedeemPercentOfSubtotal, p.ExpiryDays, p.ReviewBonusPoints, p.ReviewBonusVerifiedOnly, signup,
		p.FirstOrderBonusPoints, p.BirthdayBonusPoints, p.ProductMultipliers}, Currency: st.Currency, Activity: []activity{}}
	if err := s.asCustomer(r, st, func(ctx context.Context, tx *tenancy.Tx, c *auth.Customer) error {
		if !c.EmailVerified {
			return fail(http.StatusForbidden, "EMAIL_NOT_VERIFIED", "Verify your email before accessing loyalty points.")
		}
		points, err := loyalty.Balance(ctx, tx, c.ID, now())
		if err != nil {
			return err
		}
		out.Balance, out.Available, out.AvailableValue = points.Balance, points.Available, money.PointsToCents(points.Available, p.PointsPerDollarOff)
		rows, err := loyalty.Page(ctx, tx, c.ID, 25, c)
		if err != nil {
			return err
		}
		for _, x := range rows {
			out.Activity = append(out.Activity, activity{x.Kind, x.Points, jsval.ISO(x.CreatedAt), jsval.ISOOrNil(x.ExpiresAt), x.OrderCode, bonusLabel(x)})
		}
		var month, day *int64
		if err := tx.QueryRow(ctx, "SELECT birth_month, birth_day FROM customer WHERE store_id = $1 AND id = $2", st.ID, c.ID).Scan(&month, &day); err != nil {
			return err
		}
		if month != nil && day != nil && *month != 0 && *day != 0 {
			out.Birthday = &birthday{*month, *day}
		}
		return nil
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

var birthdayBody = reqin.Shape(reqin.Field{Name: "month", Type: reqin.Int(reqin.AtLeast(1), reqin.AtMost(12))}, reqin.Field{Name: "day", Type: reqin.Int(reqin.AtLeast(1), reqin.AtMost(31))})

// SetBirthday is PUT /v1/shop/account/birthday. It can be set once: otherwise a shopper would move it to collect the bonus.
func (s *Service) SetBirthday(w http.ResponseWriter, r *http.Request) error {
	in, err := reqin.Body(r, birthdayBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	b := birthday{in.Int("month"), in.Int("day")}
	if b.Day > [...]int64{31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}[b.Month-1] {
		return fail(http.StatusBadRequest, "INVALID_BIRTHDAY", "that date does not exist")
	}
	if err := s.asCustomer(r, st, func(ctx context.Context, tx *tenancy.Tx, c *auth.Customer) error {
		if !c.EmailVerified {
			return fail(http.StatusForbidden, "EMAIL_NOT_VERIFIED", "Verify your email first.")
		}
		n, err := tx.Exec(ctx, "UPDATE customer SET birth_month = $3, birth_day = $4, updated_at = $5 WHERE store_id = $1 AND id = $2 AND birth_month IS NULL", st.ID, c.ID, b.Month, b.Day, now())
		if err == nil && n == 0 {
			err = fail(http.StatusConflict, "BIRTHDAY_ALREADY_SET", "Your birthday is already saved. Contact support to change it.")
		}
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, b)
}
