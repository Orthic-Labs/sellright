package orderedit

import (
	"regexp"
	"strings"
	"unicode/utf16"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

const jsSpace = `\t\n\v\f\r \x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`

var (
	joiners   = regexp.MustCompile(`^[` + jsSpace + `\-–·/|,:]+`)
	separator = regexp.MustCompile(`[` + jsSpace + `]*-[` + jsSpace + `]+`)
)

// lineLabel names a line "Product · Variant". A variant name that already starts with the product is shown as it is.
func lineLabel(product, variant string) string {
	if product = jsnum.Trim(product); product == "" {
		return variant
	}
	v := jsnum.Trim(variant)
	if low, prefix := jsnum.Lower(v), jsnum.Lower(product); low == prefix {
		units := utf16.Encode([]rune(v))
		v = joiners.ReplaceAllString(string(utf16.Decode(units[min(len(units), jsnum.Len(product)):])), "")
	} else if strings.HasPrefix(low, prefix) {
		return variant
	}
	parts := []string{product}
	for _, part := range separator.Split(v, -1) {
		if part = jsnum.Trim(part); part != "" {
			parts = append(parts, part)
		}
	}
	if len(parts) == 1 {
		return product
	}
	return product + " · " + strings.Join(parts[1:], " · ")
}
