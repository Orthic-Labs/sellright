package checkoutrules

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// Marketing references come from the shopper's browser. They are claims: never used for money, access or reporting
// exclusions, and never part of the checkout idempotency fingerprint, so a retry with another landing page still
// replays the first order.

const (
	maxReference = 256
	maxUserAgent = 512
)

// Attribution is stored as order.metadata.attribution.
type Attribution struct {
	UTMSource   string `json:"utm_source,omitempty"`
	UTMMedium   string `json:"utm_medium,omitempty"`
	UTMCampaign string `json:"utm_campaign,omitempty"`
	UTMContent  string `json:"utm_content,omitempty"`
	UTMTerm     string `json:"utm_term,omitempty"`
	Oppref      string `json:"oppref,omitempty"` // the ad platform's click reference
}

var attributionKeys = []string{"utm_source", "utm_medium", "utm_campaign", "utm_content", "utm_term", "oppref"}

func printable(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7F }) < 0
}

// cut keeps at most n UTF-16 units. JavaScript's slice can leave half of a surrogate pair, which PostgreSQL refuses to
// store in jsonb; here the whole character goes.
func cut(s string, n int) string {
	for i, r := range s {
		n--
		if r > 0xFFFF {
			n--
		}
		if n < 0 {
			return s[:i]
		}
	}
	return s
}

// NormalizeAttribution keeps the allowlisted, printable, non-empty values, trimmed. nil when nothing remains. Use it on
// write and on every read back.
func NormalizeAttribution(raw any) *Attribution {
	m, _ := raw.(map[string]any)
	var a Attribution
	for i, into := range []*string{&a.UTMSource, &a.UTMMedium, &a.UTMCampaign, &a.UTMContent, &a.UTMTerm, &a.Oppref} {
		if s, ok := m[attributionKeys[i]].(string); ok && printable(s) {
			*into = cut(jsnum.Trim(s), maxReference)
		}
	}
	if a == (Attribution{}) {
		return nil
	}
	return &a
}

// OrderAttribution reads an order's stored attribution from its metadata.
func OrderAttribution(metadata any) *Attribution {
	m, _ := metadata.(map[string]any)
	return NormalizeAttribution(m["attribution"])
}

// AdMatch is stored as order.metadata.adMatch for the server-side ad conversion. IP and UserAgent are removed once the
// conversion has been accepted.
type AdMatch struct {
	Obref     string `json:"obref,omitempty"`
	VisitorID string `json:"visitorId,omitempty"`
	IP        string `json:"ip,omitempty"`
	UserAgent string `json:"userAgent,omitempty"`
}

var (
	visitorShape = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)
	addressShape = regexp.MustCompile(`^[0-9A-Fa-f:.]+$`)
)

// AdMatchFor builds the match keys of a checkout request. nil unless the storefront sent a key: an address and user agent
// alone are not worth keeping. ip can be the placeholder "unknown", which is dropped.
func AdMatchFor(tracking any, ip, userAgent string) *AdMatch {
	t, _ := tracking.(map[string]any)
	var out AdMatch
	if s, ok := t["obref"].(string); ok && printable(s) {
		out.Obref = cut(jsnum.Trim(s), maxReference)
	}
	if s, ok := t["visitorId"].(string); ok && visitorShape.MatchString(s) {
		out.VisitorID = s
	}
	if out == (AdMatch{}) {
		return nil
	}
	if addressShape.MatchString(ip) {
		out.IP = ip
	}
	if ua := jsnum.Trim(userAgent); printable(ua) {
		out.UserAgent = cut(ua, maxUserAgent)
	}
	return &out
}

// Issue is one schema violation, worded as the TypeScript API's schema library words it.
type Issue struct {
	Code    string   `json:"code"`
	Path    []string `json:"path"`
	Message string   `json:"message"`
}

func typeName(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "boolean"
	case float64:
		return "number"
	case []any:
		return "array"
	}
	return "object"
}

type fieldRule struct {
	name, pattern string // pattern is the JavaScript source, quoted in the message
	max           int
	matches       func(string) bool
}

const printablePattern = `/^[^\u0000-\u001f\u007f]*$/`

// strictObject checks an optional object of optional strings that allows no other key. order lists raw's keys as sent.
func strictObject(raw any, order []string, rules []fieldRule) []Issue {
	m, ok := raw.(map[string]any)
	if !ok {
		return []Issue{{"invalid_type", []string{}, "Invalid input: expected object, received " + typeName(raw)}}
	}
	var out []Issue
	known := make([]string, len(rules))
	for i, r := range rules {
		known[i] = r.name
		v, given := m[r.name]
		if !given {
			continue
		}
		at := []string{r.name}
		s, isText := v.(string)
		if !isText {
			out = append(out, Issue{"invalid_type", at, "Invalid input: expected string, received " + typeName(v)})
			continue
		}
		if r.max > 0 && utf8.RuneCountInString(s) > r.max {
			out = append(out, Issue{"too_big", at, "Too big: expected string to have <=" + strconv.Itoa(r.max) + " characters"})
		}
		if !r.matches(s) {
			out = append(out, Issue{"invalid_format", at, "Invalid string: must match pattern " + r.pattern})
		}
	}
	var unknown []string
	for _, k := range order {
		if !slices.Contains(known, k) {
			unknown = append(unknown, `"`+k+`"`)
		}
	}
	if len(unknown) > 0 {
		plural := ""
		if len(unknown) > 1 {
			plural = "s"
		}
		out = append(out, Issue{"unrecognized_keys", []string{}, "Unrecognized key" + plural + ": " + strings.Join(unknown, ", ")})
	}
	return out
}

// ValidateAttribution checks the checkout request's attribution field when it is present. keys lists its keys in the
// order they were sent, which only the message for unknown keys shows. No issues means it is acceptable.
func ValidateAttribution(raw any, keys []string) []Issue {
	rules := make([]fieldRule, len(attributionKeys))
	for i, k := range attributionKeys {
		rules[i] = fieldRule{k, printablePattern, maxReference, printable}
	}
	return strictObject(raw, keys, rules)
}

// ValidateTracking checks the checkout request's tracking field when it is present; keys as in ValidateAttribution.
func ValidateTracking(raw any, keys []string) []Issue {
	return strictObject(raw, keys, []fieldRule{{"obref", printablePattern, maxReference, printable}, {"visitorId", `/^[A-Za-z0-9-]{8,64}$/`, 0, visitorShape.MatchString}})
}
