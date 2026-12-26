// Package mailtext makes the plain-text part of the mails.
package mailtext

import (
	"html"
	"regexp"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// space is JavaScript's \s, wider than Go's.
const space = `[\s\v\x{A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}]`

var (
	endsOnNewline = regexp.MustCompile(`\n` + space + `*$`)
	blankBefore   = regexp.MustCompile(`[ \t]+\n`)
	blankAfter    = regexp.MustCompile(`\n[ \t]+`)
	manyNewlines  = regexp.MustCompile(`\n{3,}`)
	tag           = regexp.MustCompile(`<(/?)([a-z0-9]+)([^>]*)>`)
	hrefAttribute = regexp.MustCompile(` href="([^"]*)"`)
	heading       = regexp.MustCompile(`^h[1-6]$`)
)

// Body is the plain-text part of a message. It reads only the markup the mail packages write, in which every inserted
// value is escaped, so a tag is always one of theirs. What it returns is plain text, never markup: &, < and > stand as they are.
func Body(markup string) string {
	var out strings.Builder
	var links []string
	text := func(s string) { out.WriteString(html.UnescapeString(s)) }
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
				out.WriteString(" (" + href + ")")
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
