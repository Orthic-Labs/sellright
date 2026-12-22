package mail

import (
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/Orthic-Labs/sellright/engine/internal/delivery/idna"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// currencySymbols and currencyDigits are what Intl.NumberFormat('en-US') prints where it differs from "XYZ 1.00"
// (CLDR 48, Node 26). The space is U+00A0.
func currencySymbol(code string) string {
	switch code {
	case "USD":
		return "$"
	case "EUR":
		return "€"
	case "GBP":
		return "£"
	case "AUD":
		return "A$"
	case "BRL":
		return "R$"
	case "CAD":
		return "CA$"
	case "CNY":
		return "CN¥"
	case "HKD":
		return "HK$"
	case "ILS":
		return "₪"
	case "INR":
		return "₹"
	case "JPY":
		return "¥"
	case "KRW":
		return "₩"
	case "MXN":
		return "MX$"
	case "NZD":
		return "NZ$"
	case "PHP":
		return "₱"
	case "TWD":
		return "NT$"
	case "VND":
		return "₫"
	case "XAF":
		return "FCFA "
	case "XCD":
		return "EC$"
	case "XCG":
		return "Cg. "
	case "XOF":
		return "F CFA "
	case "XPF":
		return "CFPF "
	}
	return code + " "
}

func currencyDigits(code string) int {
	switch code {
	case "BHD", "JOD", "KWD", "LYD", "OMR", "TND":
		return 3
	case "AFN", "ALL", "BIF", "CLP", "COP", "DJF", "GNF", "HUF", "IDR", "IQD", "IRR", "ISK", "JPY", "KMF", "KPW", "KRW", "LAK", "LBP", "MGA", "MMK",
		"PKR", "PYG", "RWF", "SLL", "SOS", "SYP", "UGX", "VND", "VUV", "XAF", "XOF", "XPF", "YER":
		return 0
	}
	return 2
}

var currencyCode = regexp.MustCompile(`^[A-Za-z]{3}$`)

// formatCurrency is (cents / 100).toLocaleString('en-US', { style: 'currency', currency }). ok is false for a code Intl
// refuses.
func formatCurrency(cents int64, currency string) (text string, ok bool) {
	if !currencyCode.MatchString(currency) {
		return "", false
	}
	currency = strings.ToUpper(currency)
	sign, abs := "", cents
	if cents < 0 {
		sign, abs = "-", -cents
	}
	whole, tail := abs/100, ""
	switch currencyDigits(currency) {
	case 0:
		whole = (abs + 50) / 100
	case 2:
		tail = fmt.Sprintf(".%02d", abs%100)
	case 3:
		tail = fmt.Sprintf(".%02d0", abs%100)
	}
	digits := strconv.FormatInt(whole, 10)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return sign + currencySymbol(currency) + digits + tail, true
}

func fixed2(cents int64) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return fmt.Sprintf("%s%d.%02d", sign, cents/100, cents%100)
}

func formatMoney(cents int64, currency string) string {
	if s, ok := formatCurrency(cents, currency); ok {
		return s
	}
	return fixed2(cents) + " " + currency
}

var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

func escape(s string) string { return escaper.Replace(s) }

// space is JavaScript's \s, wider than Go's.
const space = `[\s\v\x{A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}]`

var (
	spaces          = regexp.MustCompile(space + `+`)
	optionSeparator = regexp.MustCompile(space + `*-` + space + `+`)
	leadingJoiners  = regexp.MustCompile(`^(?:` + space + `|[-–·/|,:])+`)
	lineBreaks      = regexp.MustCompile(`[\r\n]+`)
	endsOnNewline   = regexp.MustCompile(`\n` + space + `*$`)
	blankBefore     = regexp.MustCompile(`[ \t]+\n`)
	blankAfter      = regexp.MustCompile(`\n[ \t]+`)
	manyNewlines    = regexp.MustCompile(`\n{3,}`)
	tag             = regexp.MustCompile(`<(/?)([a-z0-9]+)([^>]*)>`)
	hrefAttribute   = regexp.MustCompile(` href="([^"]*)"`)
	heading         = regexp.MustCompile(`^h[1-6]$`)
)

// textBody is the plain-text part of a message. It reads only the markup this package writes, in which every inserted
// value is escaped, so a tag is always one of ours. Text keeps &, < and > as entities, as the source does.
func textBody(markup string) string {
	var out strings.Builder
	var links []string
	text := func(s string) {
		out.WriteString(strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(html.UnescapeString(s)))
	}
	at := 0
	for _, m := range tag.FindAllStringSubmatchIndex(markup, -1) {
		text(markup[at:m[0]])
		at = m[1]
		name := markup[m[4]:m[5]]
		if m[2] == m[3] { // an opening tag
			switch name {
			case "a":
				href := ""
				if h := hrefAttribute.FindStringSubmatch(markup[m[6]:m[7]]); h != nil {
					href = html.UnescapeString(h[1])
				}
				links = append(links, href)
			case "br":
				out.WriteString("\n")
			case "li":
				out.WriteString("\n• ")
			}
			continue
		}
		switch {
		case name == "a" && len(links) > 0:
			if href := links[len(links)-1]; href != "" {
				out.WriteString(" (" + escape(href) + ")")
			}
			links = links[:len(links)-1]
		case name == "p", name == "table", name == "ul", heading.MatchString(name):
			out.WriteString("\n\n")
		case name == "td":
			if !endsOnNewline.MatchString(out.String()) {
				out.WriteString("  ")
			}
		case name == "tr":
			out.WriteString("\n")
		}
	}
	text(markup[at:])
	s := blankBefore.ReplaceAllString(out.String(), "\n")
	s = blankAfter.ReplaceAllString(s, "\n")
	return jsnum.Trim(manyNewlines.ReplaceAllString(s, "\n\n"))
}

// webURL reports an absolute http(s) URL with a host.
func webURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) && u.Hostname() != ""
}

// hostOf is new URL(url).host without "www.", or the text itself when it is not a URL.
func hostOf(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return s
	}
	h, port := strings.ToLower(u.Host), u.Port()
	if ascii, err := idna.ToASCII(h); err == nil { // as the source's URL parser shows it
		h = ascii
	}
	if u.Scheme == "https" && port == "443" || u.Scheme == "http" && port == "80" {
		h = strings.TrimSuffix(h, ":"+port)
	}
	return strings.TrimPrefix(h, "www.")
}

// encodeURIComponent escapes everything JavaScript's function of that name does.
func encodeURIComponent(s string) string {
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-_.!~*'()", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// lineLabel names an order line: "Product · Variant". A variant name that already starts with the product, which is how
// imported lines look, is shown as it is; one equal to the product shows once.
func lineLabel(product *string, variant string) string {
	p := ""
	if product != nil {
		p = jsnum.Trim(*product)
	}
	if p == "" {
		return variant
	}
	v := jsnum.Trim(variant)
	if low, prefix := jsnum.Lower(v), jsnum.Lower(p); strings.HasPrefix(low, prefix) {
		if low != prefix {
			return variant
		}
		u := utf16.Encode([]rune(v))
		v = leadingJoiners.ReplaceAllString(string(utf16.Decode(u[min(len(u), jsnum.Len(p)):])), "")
	}
	var parts []string
	for _, part := range optionSeparator.Split(v, -1) {
		if part = jsnum.Trim(part); part != "" {
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return p
	}
	return p + " · " + strings.Join(parts, " · ")
}

func title(s string) string { // charAt(0).toUpperCase() + slice(1)
	r := []rune(s)
	if len(r) == 0 {
		return ""
	}
	return strings.ToUpper(string(r[0])) + string(r[1:])
}
