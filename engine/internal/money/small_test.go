package money

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

func unmarshalRow[T any](t *testing.T, r corpusRow) (v T) {
	if err := json.Unmarshal(r.In, &v); err != nil {
		t.Errorf("%s: %v in %s", r.Kind, err, r.In)
	}
	return v
}

// sameValue compares two JSON texts without regard to key order.
func sameValue(r corpusRow, got any) string {
	raw, err := json.Marshal(got)
	if err != nil {
		return err.Error()
	}
	a, _ := parseValue(raw)
	b, _ := parseValue(r.Out)
	if serial(a) != serial(b) {
		return "got " + string(raw) + ", want " + string(r.Out)
	}
	return ""
}

// Sample: scripts/oracle/money-small.vec.ts, FUZZ_SEED=3 FUZZ_N=120.
func TestSmallMoneyCorpus(t *testing.T) {
	kinds := []string{"giftcard", "unitprice", "settings", "plan", "points", "earnable", "multiplier", "expired"}
	eachRow(t, "money-small.jsonl", "ENGINE_MONEY_SMALL_CORPUS", kinds, func(r corpusRow) string {
		switch r.Kind {
		case "giftcard":
			in := unmarshalRow[struct {
				Card GiftCard
				Due  int64
				Now  time.Time
			}](t, r)
			return sameValue(r, ApplyGiftCard(in.Card, in.Due, in.Now))
		case "unitprice":
			in := unmarshalRow[struct {
				V      VariantPrices
				Config json.RawMessage
			}](t, r)
			rule := VariantPriceRuleFromConfig(in.Config)
			return sameValue(r, map[string]any{"rule": rule, "price": SelectUnitPrice(in.V, rule)})
		case "settings":
			return sameValue(r, LoyaltySettingsFromConfig(r.In))
		case "plan":
			in := unmarshalRow[struct {
				Settings                                            LoyaltySettings
				RequestedPoints, AvailablePoints, DiscountableCents int64
			}](t, r)
			return sameValue(r, PlanRedemption(in.Settings, in.RequestedPoints, in.AvailablePoints, in.DiscountableCents))
		case "points":
			in := unmarshalRow[struct{ A, B, C int64 }](t, r)
			return sameValue(r, []int64{PointsEarned(in.A, in.B), PointsToCents(in.A, in.B), CentsToPoints(in.A, in.B), ProportionalTarget(in.B, in.A, in.C), ProportionalTarget(in.C, in.B, in.A)})
		case "earnable":
			in := unmarshalRow[struct {
				Subtotal, DiscountTotal, TaxRate int64
				TaxInclusive                     bool
			}](t, r)
			return sameValue(r, EarnableCents(in.Subtotal, in.DiscountTotal, in.TaxRate, in.TaxInclusive))
		case "multiplier":
			in := unmarshalRow[struct {
				Lines                                      []EarningLine
				Subtotal, EarnableCents, EarnRatePerDollar int64
				Multipliers                                []ProductMultiplier
			}](t, r)
			return sameValue(r, MultiplierBonusPoints(in.Lines, in.Subtotal, in.EarnableCents, in.EarnRatePerDollar, in.Multipliers))
		case "expired":
			in := unmarshalRow[struct {
				Entries []LoyaltyEntry
				Now     time.Time
			}](t, r)
			return sameValue(r, UnpostedExpiredPoints(in.Entries, in.Now))
		}
		return "unknown kind"
	})
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

// Key order, number text and escaping decide every stored hash. Sample: scripts/oracle/js-values.vec.ts, FUZZ_SEED=3
// FUZZ_N=300.
func TestJSValuesCorpus(t *testing.T) {
	eachRow(t, "js-values.jsonl", "ENGINE_JS_VALUES_CORPUS", []string{"compare", "digest", "migration"}, func(r corpusRow) string {
		switch r.Kind {
		case "compare":
			in := unmarshalRow[struct{ A, B string }](t, r)
			return sameValue(r, []int{sign(localeCompare(in.A, in.B)), sign(compareUTF16(in.A, in.B))})
		case "digest":
			v, err := parseValue([]byte(unmarshalRow[string](t, r)))
			if err != nil {
				return err.Error()
			}
			return sameValue(r, []string{plainJSON(v), pricingDigest(v), creditDigest(v)})
		case "migration":
			in := unmarshalRow[struct {
				S, K string
				ID   any
			}](t, r)
			return sameValue(r, migrationID(in.S, in.K, "order", in.ID))
		}
		return "unknown kind"
	})
}

func TestNumberTextOfWholeAmounts(t *testing.T) {
	for _, f := range []float64{jsnum.MaxSafeInteger, 1e15 - 1, 1e15, -1e15, 1e20, 1e21} {
		raw, _ := json.Marshal(f)
		if got := numberText(f, ""); got != string(raw) {
			t.Errorf("%v: got %s, want %s", f, got, raw)
		}
	}
}
