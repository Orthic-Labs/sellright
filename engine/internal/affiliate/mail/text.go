package mail

import (
	"html"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf16"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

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
	if u.Scheme == "https" && port == "443" || u.Scheme == "http" && port == "80" {
		h = strings.TrimSuffix(h, ":"+port)
	}
	return strings.TrimPrefix(h, "www.")
}

// LineLabel names an order line: "Product · Variant". A variant name that already starts with the product, which is how
// imported lines look, is shown as it is; one equal to the product shows once.
func LineLabel(product *string, variant string) string {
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
