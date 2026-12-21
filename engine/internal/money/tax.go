package money

import (
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"strings"
)

type TaxZone struct {
	Countries []string `json:"countries"`
	Rate      int64    `json:"rate"` // basis points
	Priority  int64    `json:"priority"`
}

// ResolveTaxRate picks the highest-priority zone listing country, first one on a tie, else the store's flat rate.
func ResolveTaxRate(zones []TaxZone, country string, fallback int64) int64 {
	c := strings.ToUpper(jsnum.Trim(country))
	if c == "" {
		return fallback
	}
	var best *TaxZone
	for i := range zones {
		z := &zones[i]
		if (best == nil || z.Priority > best.Priority) && slices.ContainsFunc(z.Countries, func(x string) bool { return strings.ToUpper(jsnum.Trim(x)) == c }) {
			best = z
		}
	}
	if best == nil {
		return fallback
	}
	return best.Rate
}
