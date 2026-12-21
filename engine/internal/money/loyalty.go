package money

import (
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

type ProductMultiplier struct {
	ProductID  string  `json:"productId"`
	Multiplier float64 `json:"multiplier"`
}

// LoyaltySettings is store.config.loyalty. A bonus of 0 is off.
type LoyaltySettings struct {
	Enabled                    bool                `json:"enabled"`
	EarnRatePerDollar          int64               `json:"earnRatePerDollar"`
	PointsPerDollarOff         int64               `json:"pointsPerDollarOff"`
	MinRedeemPoints            int64               `json:"minRedeemPoints"`
	MaxRedeemPercentOfSubtotal *int64              `json:"maxRedeemPercentOfSubtotal"`
	ExpiryDays                 *int64              `json:"expiryDays"` // nil: points never expire
	ReviewBonusPoints          int64               `json:"reviewBonusPoints"`
	ReviewBonusVerifiedOnly    bool                `json:"reviewBonusVerifiedOnly"`
	SignupBonusPoints          int64               `json:"signupBonusPoints"`
	SignupBonusSince           *string             `json:"signupBonusSince"` // customers created before it never qualify
	FirstOrderBonusPoints      int64               `json:"firstOrderBonusPoints"`
	BirthdayBonusPoints        int64               `json:"birthdayBonusPoints"`
	ProductMultipliers         []ProductMultiplier `json:"productMultipliers"`
}

// DefaultLoyaltySettings is the disabled program.
func DefaultLoyaltySettings() LoyaltySettings {
	return LoyaltySettings{EarnRatePerDollar: 1, PointsPerDollarOff: 10, ReviewBonusPoints: 25, ReviewBonusVerifiedOnly: true, ProductMultipliers: []ProductMultiplier{}}
}

// isoInstant is the schema library's datetime format: a real calendar date, seconds, optional fraction, Z.
var isoInstant = regexp.MustCompile(`^(?:(?:\d\d[2468][048]|\d\d[13579][26]|\d\d0[48]|[02468][048]00|[13579][26]00)-02-29|\d{4}-(?:(?:0[13578]|1[02])-(?:0[1-9]|[12]\d|3[01])|(?:0[469]|11)-(?:0[1-9]|[12]\d|30)|(?:02)-(?:0[1-9]|1\d|2[0-8])))T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?Z$`)

// LoyaltySettingsFromConfig reads store.config.loyalty. A missing, unknown or out-of-range field makes the whole block
// the disabled program, never a half-configured one.
func LoyaltySettingsFromConfig(config json.RawMessage) LoyaltySettings {
	v, err := parseValue(config)
	if err != nil {
		return DefaultLoyaltySettings()
	}
	raw, ok := maybe(v, "loyalty").(*jsObject)
	if !ok {
		return DefaultLoyaltySettings()
	}
	s, ok := parseLoyalty(raw)
	if !ok {
		return DefaultLoyaltySettings()
	}
	return s
}

func parseLoyalty(raw *jsObject) (s LoyaltySettings, ok bool) {
	s, ok = DefaultLoyaltySettings(), true
	known := map[string]bool{}
	field := func(name string) (any, bool) { known[name] = true; return raw.get(name), raw.has(name) }
	whole := func(v any, lo, hi float64) int64 {
		ok = ok && isSafeInteger(v) && number(v) >= lo && number(v) <= hi
		if !ok {
			return 0
		}
		return int64(number(v))
	}
	integer := func(name string, into *int64, lo, hi float64) {
		if v, given := field(name); given {
			*into = whole(v, lo, hi)
		}
	}
	optional := func(name string, into **int64, lo, hi float64) {
		if v, given := field(name); given && v != nil {
			n := whole(v, lo, hi)
			*into = &n
		}
	}
	flag := func(name string, into *bool) {
		if v, given := field(name); given {
			b, isFlag := v.(bool)
			*into, ok = b, ok && isFlag
		}
	}
	flag("enabled", &s.Enabled)
	integer("earnRatePerDollar", &s.EarnRatePerDollar, 0, 10_000)
	integer("pointsPerDollarOff", &s.PointsPerDollarOff, 1, 1_000_000)
	integer("minRedeemPoints", &s.MinRedeemPoints, 0, 100_000_000)
	optional("maxRedeemPercentOfSubtotal", &s.MaxRedeemPercentOfSubtotal, 1, 100)
	optional("expiryDays", &s.ExpiryDays, 1, 36_500)
	integer("reviewBonusPoints", &s.ReviewBonusPoints, 0, 1_000_000)
	flag("reviewBonusVerifiedOnly", &s.ReviewBonusVerifiedOnly)
	integer("signupBonusPoints", &s.SignupBonusPoints, 0, 1_000_000)
	if v, given := field("signupBonusSince"); given && v != nil {
		text, isText := v.(string)
		ok = ok && isText && isoInstant.MatchString(text)
		s.SignupBonusSince = &text
	}
	integer("firstOrderBonusPoints", &s.FirstOrderBonusPoints, 0, 1_000_000)
	integer("birthdayBonusPoints", &s.BirthdayBonusPoints, 0, 1_000_000)
	if v, given := field("productMultipliers"); given {
		a, isList := v.(*jsArray)
		if ok = ok && isList && len(a.items) <= 200; !ok {
			return s, false
		}
		for _, x := range a.items {
			o, isObj := x.(*jsObject)
			if !isObj || len(o.names) != 2 {
				return s, false
			}
			id, isText := o.get("productId").(string)
			m, isNumber := o.get("multiplier").(float64)
			ok = ok && isText && uuidShape.MatchString(id) && isNumber && m >= 1 && m <= 100
			s.ProductMultipliers = append(s.ProductMultipliers, ProductMultiplier{id, m})
		}
	}
	return s, ok && !slices.ContainsFunc(raw.names, func(k string) bool { return !known[k] })
}

// PointsEarned floors: partial points are never granted.
func PointsEarned(eligibleCents, earnRatePerDollar int64) int64 {
	if eligibleCents <= 0 || earnRatePerDollar <= 0 {
		return 0
	}
	return int64(math.Floor(float64(float64(eligibleCents)*float64(earnRatePerDollar)) / 100))
}

// PointsToCents is what points buy, in whole cents.
func PointsToCents(points, pointsPerDollarOff int64) int64 {
	if points <= 0 || pointsPerDollarOff <= 0 {
		return 0
	}
	return int64(math.Floor(float64(float64(points)*100) / float64(pointsPerDollarOff)))
}

// CentsToPoints is the smallest number of points that buys cents.
func CentsToPoints(cents, pointsPerDollarOff int64) int64 {
	if cents <= 0 {
		return 0
	}
	return int64(math.Ceil(float64(float64(cents)*float64(pointsPerDollarOff)) / 100))
}

type RedeemPlan struct {
	OK            bool   `json:"ok"`
	Reason        string `json:"reason,omitempty"` // disabled | below_minimum | insufficient_balance | nothing_to_discount
	Points        int64  `json:"points,omitempty"`
	DiscountCents int64  `json:"discountCents,omitempty"`
}

// PlanRedemption decides a redemption. requested is the most the shopper agreed to spend: a cap lowers the points
// charged to what the discount costs, and a request above the balance is refused, never clamped, so the server does not
// spend points the shopper did not see. discountableCents is merchandise after promotions, before tax.
func PlanRedemption(s LoyaltySettings, requested, available, discountableCents int64) RedeemPlan {
	switch {
	case !s.Enabled:
		return RedeemPlan{Reason: "disabled"}
	case requested <= 0:
		return RedeemPlan{Reason: "below_minimum"}
	case requested > max(0, available):
		return RedeemPlan{Reason: "insufficient_balance"}
	case requested < s.MinRedeemPoints:
		return RedeemPlan{Reason: "below_minimum"}
	}
	limit := max(0, discountableCents)
	if p := s.MaxRedeemPercentOfSubtotal; p != nil {
		limit = int64(math.Floor(float64(float64(limit)*float64(*p)) / 100))
	}
	discount := min(PointsToCents(requested, s.PointsPerDollarOff), limit)
	if discount <= 0 {
		return RedeemPlan{Reason: "nothing_to_discount"}
	}
	points := min(requested, CentsToPoints(discount, s.PointsPerDollarOff))
	if points < s.MinRedeemPoints {
		return RedeemPlan{Reason: "below_minimum"}
	}
	return RedeemPlan{OK: true, Points: points, DiscountCents: discount}
}

// ProportionalTarget is how much of total must be reversed in all once num of den has been refunded. Callers post the
// difference from what they already reversed, so partial refunds end at exactly total.
func ProportionalTarget(total, num, den int64) int64 {
	switch {
	case total <= 0 || den <= 0 || num <= 0:
		return 0
	case num >= den:
		return total
	}
	return int64(jsnum.Round(float64(float64(total)*float64(num)) / float64(den)))
}

type LoyaltyEntry struct {
	Kind      string     `json:"kind"`
	Points    int64      `json:"points"`
	ExpiresAt *time.Time `json:"expiresAt"`
	CreatedAt time.Time  `json:"createdAt"`
}

// UnpostedExpiredPoints is what has expired by now without an expire entry: the next posting removes it and a balance
// must hide it. Debits spend the lot that expires soonest among those still valid when they were posted; an expire
// entry spends lots already expired then. entries are in posting order. Times compare in milliseconds, as the
// TypeScript engine reads them.
func UnpostedExpiredPoints(entries []LoyaltyEntry, now time.Time) int64 {
	const never = math.MaxInt64
	type lot struct{ remaining, expires int64 }
	var lots []*lot
	spend := func(left int64, eligible func(*lot) bool) int64 {
		var found []*lot
		for _, l := range lots {
			if l.remaining > 0 && eligible(l) {
				found = append(found, l)
			}
		}
		slices.SortStableFunc(found, func(a, b *lot) int {
			switch {
			case a.expires < b.expires:
				return -1
			case a.expires > b.expires:
				return 1
			}
			return 0
		})
		for _, l := range found {
			take := min(l.remaining, left)
			l.remaining -= take
			left -= take
		}
		return left
	}
	for _, e := range entries {
		at := e.CreatedAt.UnixMilli()
		switch {
		case e.Points > 0:
			l := &lot{e.Points, never}
			if e.ExpiresAt != nil {
				l.expires = e.ExpiresAt.UnixMilli()
			}
			lots = append(lots, l)
		case e.Points < 0 && e.Kind == "expire":
			spend(-e.Points, func(l *lot) bool { return l.expires != never && l.expires <= at })
		case e.Points < 0:
			left := spend(-e.Points, func(l *lot) bool { return l.expires > at })
			spend(left, func(*lot) bool { return true })
		}
	}
	var expired int64
	for _, l := range lots {
		if l.expires != never && l.expires <= now.UnixMilli() {
			expired += l.remaining
		}
	}
	return expired
}

// EarnableCents is the merchandise base that earns points: after every discount, without included tax.
func EarnableCents(subtotal, discountTotal, taxRateBps int64, taxInclusive bool) int64 {
	discounted := max(0, subtotal-discountTotal)
	if !taxInclusive || taxRateBps <= 0 {
		return discounted
	}
	return int64(jsnum.Round(float64(float64(discounted)*10000) / float64(10000+taxRateBps)))
}

type EarningLine struct {
	ProductID string `json:"productId"`
	Cents     int64  `json:"cents"`
}

// MultiplierBonusPoints is what product multipliers add on top of PointsEarned: a 2x product earns one more copy of its
// base points. Each line counts for its share of the discounted base.
func MultiplierBonusPoints(lines []EarningLine, subtotal, earnableCents, earnRatePerDollar int64, multipliers []ProductMultiplier) int64 {
	if subtotal <= 0 || earnableCents <= 0 || earnRatePerDollar <= 0 {
		return 0
	}
	byProduct := map[string]float64{}
	for _, m := range multipliers {
		byProduct[jsnum.Lower(m.ProductID)] = m.Multiplier
	}
	var points int64
	for _, l := range lines {
		m := byProduct[jsnum.Lower(l.ProductID)]
		if !(m > 1) || l.Cents <= 0 {
			continue
		}
		share := math.Floor(float64(float64(l.Cents)*float64(earnableCents)) / float64(subtotal))
		points += int64(math.Floor(float64(float64(share*float64(earnRatePerDollar))*(m-1)) / 100))
	}
	return points
}
