package checkoutrules

import (
	"encoding/json"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// PhoneRequiredMessage answers an order that PhoneRequired refuses.
const PhoneRequiredMessage = "Phone number is required for international orders"

// PhoneRequiredOutside reads store.config.checkout.phoneRequiredOutside: the countries where a phone stays optional, for
// stores whose carriers ask for one on customs forms. nil, which also covers an empty or malformed setting, means a
// phone is optional everywhere.
func PhoneRequiredOutside(config json.RawMessage) []string {
	var v any
	if json.Unmarshal(config, &v) != nil {
		return nil
	}
	c, _ := v.(map[string]any)
	checkout, _ := c["checkout"].(map[string]any)
	list, _ := checkout["phoneRequiredOutside"].([]any)
	var out []string
	for _, x := range list {
		s, _ := x.(string)
		if s = jsnum.Trim(s); !countryAnyCase.MatchString(s) {
			continue
		}
		if s = upper(s); !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// PhoneRequired reports whether an order shipped to country must carry a phone number.
func PhoneRequired(config json.RawMessage, country string) bool {
	optional := PhoneRequiredOutside(config)
	c := upper(jsnum.Trim(country))
	return optional != nil && countryShape.MatchString(c) && !slices.Contains(optional, c)
}

// NormalizeEmail is the form an e-mail address is stored and compared in.
func NormalizeEmail(email string) string { return jsnum.Lower(jsnum.Trim(email)) }
