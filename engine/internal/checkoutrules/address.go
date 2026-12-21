// Package checkoutrules holds the pure checks a checkout request passes before anything is priced or stored: addresses,
// the phone policy, and the marketing references kept with an order.
//
// The address rules are deliberately permissive. Refusing a real address loses a sale, and the carrier, not this file,
// decides what can be delivered. The storefront runs the same rules in TypeScript.
package checkoutrules

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

const (
	maxName       = 100
	maxLine       = 200
	maxCity       = 100
	maxRegion     = 100
	maxPostalCode = 20
	maxPhone      = 32
)

const notPrintable = " contains characters that can't be printed on a label"

// Letters are written out in both cases: Go's (?i) also folds U+017F and U+212A, which JavaScript's /i does not.
var (
	control          = regexp.MustCompile(`[\x{0000}-\x{001F}\x{007F}-\x{009F}\x{2028}\x{2029}]`)
	personName       = regexp.MustCompile(`^[\p{L}\p{M}](?:[\p{L}\p{M} '’‘.-]*[\p{L}\p{M}.])?$`)
	letterOrDigit    = regexp.MustCompile(`[\p{L}\p{N}]`)
	loosePostcode    = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9 -]{0,10}[A-Za-z0-9])?$`)
	countryShape     = regexp.MustCompile(`^[A-Z]{2}$`)
	countryAnyCase   = regexp.MustCompile(`^[A-Za-z]{2}$`)
	combiningMark    = regexp.MustCompile(`\p{M}`)
	notCapital       = regexp.MustCompile(`[^A-Z]`)
	phoneShape       = regexp.MustCompile(`^\+?[\d` + jsSpace + `()./-]+(?:[` + jsSpace + `]*(?:[xX]|[eE][xX][tT]\.?)[` + jsSpace + `]*\d{1,6})?$`)
	phoneExtension   = regexp.MustCompile(`(?:[xX]|[eE][xX][tT]\.?)[` + jsSpace + `]*\d+$`)
	jsSpace          = `\t\n\v\f\r \x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`
	postcodePatterns = map[string]struct {
		re      *regexp.Regexp
		example string
	}{
		"US": {regexp.MustCompile(`^\d{5}(?:[- ]?\d{4})?$`), "10001 or 10001-1234"},
		"CA": {regexp.MustCompile(`^[ABCEGHJ-NPRSTVXYabceghj-nprstvxy]\d[ABCEGHJ-NPRSTV-Zabceghj-nprstv-z] ?\d[ABCEGHJ-NPRSTV-Zabceghj-nprstv-z]\d$`), "K1A 0B1"},
		"GB": {regexp.MustCompile(`^(?:[Gg][Ii][Rr] ?0[Aa][Aa]|[A-Za-z]{1,2}\d[A-Za-z\d]? ?\d[A-Za-z]{2})$`), "SW1A 1AA"},
		"AU": {regexp.MustCompile(`^\d{4}$`), "2000"},
		"IN": {regexp.MustCompile(`^[1-9]\d{2} ?\d{3}$`), "400001"},
		"DE": {regexp.MustCompile(`^\d{5}$`), "10115"},
		"FR": {regexp.MustCompile(`^\d{5}$`), "75001"},
		"NL": {regexp.MustCompile(`^\d{4} ?[A-Za-z]{2}$`), "1012 AB"},
		"PT": {regexp.MustCompile(`^\d{4}-\d{3}$`), "1000-001"},
	}
)

// coerced is String(v) of a value decoded from JSON.
func coerced(v any) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case string:
		return v
	case bool:
		return strconv.FormatBool(v)
	case float64:
		if v == 0 {
			return "0"
		}
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return strings.Replace(strconv.FormatFloat(v, 'g', -1, 64), "Inf", "Infinity", 1)
		}
		raw, _ := json.Marshal(v) // follows the ECMAScript number format
		return string(raw)
	case []any:
		parts := make([]string, len(v))
		for i, x := range v {
			if x != nil {
				parts[i] = coerced(x)
			}
		}
		return strings.Join(parts, ",")
	}
	return "[object Object]"
}

func textOf(v any) string {
	if v == nil {
		return ""
	}
	return jsnum.Trim(coerced(v))
}

// upper is String.prototype.toUpperCase.
func upper(s string) string {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return cases.Upper(language.Und).String(s)
		}
	}
	return strings.ToUpper(s)
}

// The validators return the message for the shopper, or "" when the value is acceptable. Values are as decoded from
// JSON; nil is an absent field.

// PrintableName is the server's name check: wallet names such as "AT&T" must never fail an approved payment.
func PrintableName(value any, label string) string {
	v := textOf(value)
	switch {
	case v == "":
		return label + " is required"
	case jsnum.Len(v) > maxName:
		return label + " is too long"
	case control.MatchString(v):
		return label + notPrintable
	}
	return ""
}

// PersonName is the browser's stricter name check.
func PersonName(value any, label string) string {
	v := textOf(value)
	switch {
	case v == "":
		return label + " is required"
	case jsnum.Len(v) > maxName:
		return label + " is too long"
	case control.MatchString(v) || !personName.MatchString(v):
		return label + " can use letters, spaces, hyphens, apostrophes and periods"
	}
	return ""
}

func addressLine(value any, label string, required bool, limit int) string {
	v := textOf(value)
	switch {
	case v == "" && required:
		return label + " is required"
	case v == "":
		return ""
	case jsnum.Len(v) > limit:
		return label + " is too long"
	case control.MatchString(v):
		return label + notPrintable
	case !letterOrDigit.MatchString(v):
		return "Please enter a valid " + jsnum.Lower(label)
	}
	return ""
}

func City(value any) string { return addressLine(value, "City", true, maxCity) }

// PostcodeRequired is false for countries with no postal codes, or none in general use.
func PostcodeRequired(country string) bool { return !noPostcode[upper(country)] }

func PostcodeLabel(country string) string {
	switch upper(country) {
	case "US":
		return "ZIP code"
	case "GB":
		return "Postcode"
	case "IN":
		return "PIN code"
	}
	return "Postal code"
}

// PostcodeNoun is the label inside a sentence: "postal code", but "ZIP code" keeps its capitals.
func PostcodeNoun(country string) string {
	label := PostcodeLabel(country)
	if label[1] >= 'A' && label[1] <= 'Z' {
		return label
	}
	return jsnum.Lower(label)
}

func Postcode(value any, country string) string {
	c, v := upper(country), textOf(value)
	label, noun := PostcodeLabel(c), PostcodeNoun(c)
	if v == "" {
		if PostcodeRequired(c) {
			return label + " is required"
		}
		return ""
	}
	if jsnum.Len(v) > maxPostalCode {
		return label + " is too long"
	}
	if known, ok := postcodePatterns[c]; ok {
		if known.re.MatchString(v) {
			return ""
		}
		return "Please enter a valid " + noun + " (e.g. " + known.example + ")"
	}
	if loosePostcode.MatchString(v) {
		return ""
	}
	return "Please enter a valid " + noun
}

func foldRegion(s string) string {
	return notCapital.ReplaceAllString(upper(combiningMark.ReplaceAllString(norm.NFD.String(s), "")), "")
}

// RegionRequired lists the countries whose carriers need a state or province on the label.
func RegionRequired(country string) bool {
	switch upper(country) {
	case "US", "CA", "AU", "IN", "BR", "MX", "CN", "JP":
		return true
	}
	return false
}

// Region checks a state or province. lenient, the server's mode, skips the match against the known US, Canadian and
// Australian regions.
func Region(value any, country, label string, lenient bool) string {
	c, v := upper(country), textOf(value)
	switch {
	case v == "" && RegionRequired(c):
		return label + " is required"
	case v == "":
		return ""
	case jsnum.Len(v) > maxRegion:
		return label + " is too long"
	case control.MatchString(v):
		return label + notPrintable
	}
	if list, ok := regionLists[c]; ok && !lenient && !list.has(foldRegion(v)) {
		return "Please enter a valid " + list.name + " (e.g. " + list.example + ")"
	}
	return ""
}

// Phone accepts digits with common formatting, 6 to 15 of them (the E.164 maximum), and an extension.
func Phone(value any, required bool) string {
	v := textOf(value)
	if v == "" {
		if required {
			return "Phone number is required"
		}
		return ""
	}
	if jsnum.Len(v) > maxPhone || !phoneShape.MatchString(v) {
		return "Use digits only (spaces, +, - and brackets are fine)"
	}
	digits := 0
	number := v
	if at := phoneExtension.FindStringIndex(v); at != nil {
		number = v[:at[0]]
	}
	for _, r := range number {
		if r >= '0' && r <= '9' {
			digits++
		}
	}
	switch {
	case digits < 6:
		return "Phone number is too short"
	case digits > 15:
		return "Phone number is too long"
	}
	return ""
}

// Address is an address as sent: fullName, line1, line2, city, province, postalCode, country, phone, each any JSON value.
// nil means no address was sent.
type Address map[string]any

type FieldError struct{ Field, Message string }

// FieldErrors keeps the order in which the fields are checked: clients show the first. It encodes as a JSON object.
type FieldErrors []FieldError

func (e FieldErrors) MarshalJSON() ([]byte, error) {
	b := []byte{'{'}
	for i, f := range e {
		if i > 0 {
			b = append(b, ',')
		}
		for j, s := range []string{f.Field, f.Message} {
			raw, err := json.Marshal(s)
			if err != nil {
				return nil, err
			}
			if j == 1 {
				b = append(b, ':')
			}
			b = append(b, raw...)
		}
	}
	return append(b, '}'), nil
}

// AddressFieldErrors checks a whole address. Lenient is for the server: an express wallet's address arrives after the
// shopper approved the payment sheet, so it accepts any printable name and any non-empty state, and must stay looser
// than the browser.
func AddressFieldErrors(a Address, requireName, lenient bool) FieldErrors {
	var errs FieldErrors
	put := func(field, message string) {
		if message != "" {
			errs = append(errs, FieldError{field, message})
		}
	}
	country := upper(textOf(a["country"]))
	known := countryShape.MatchString(country)
	if !known {
		put("country", "Country is required")
	}
	if requireName || textOf(a["fullName"]) != "" {
		if lenient {
			put("fullName", PrintableName(a["fullName"], "Name"))
		} else {
			put("fullName", PersonName(a["fullName"], "Name"))
		}
	}
	put("line1", addressLine(a["line1"], "Street address", true, maxLine))
	put("line2", addressLine(a["line2"], "Apartment, suite, etc.", false, maxLine))
	put("city", City(a["city"]))
	if known {
		put("province", Region(a["province"], country, "State/Province", lenient))
		put("postalCode", Postcode(a["postalCode"], country))
	}
	put("phone", Phone(a["phone"], false))
	return errs
}

// CheckAddresses is the server's check of an order's addresses. Fields are prefixed with the address they belong to
// ("shippingAddress.postalCode"). An absent address is not checked: digital orders have none. An address with neither
// street nor city is only a location, sent for tax or a shipping quote, and only the fields it carries are checked.
func CheckAddresses(shipping, billing Address) FieldErrors {
	var out FieldErrors
	for _, kind := range []struct {
		name    string
		address Address
	}{{"shippingAddress", shipping}, {"billingAddress", billing}} {
		given := func(field string) bool { return textOf(kind.address[field]) != "" }
		full := given("line1") || given("city")
		for _, e := range AddressFieldErrors(kind.address, false, true) {
			if full || given(e.Field) {
				out = append(out, FieldError{kind.name + "." + e.Field, e.Message})
			}
		}
	}
	return out
}

// First is the first error with the address it is about named, for clients that show one line. errs must not be empty.
func (e FieldErrors) First() (param, message string) {
	param, message = e[0].Field, e[0].Message
	if strings.HasPrefix(param, "billingAddress.") {
		message = "Billing address: " + message
	}
	return param, message
}
