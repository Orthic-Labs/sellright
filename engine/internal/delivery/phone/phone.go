// Package phone reads a phone number as people type it and returns it with its country code. It decides exactly as the
// TypeScript engine's library does, because the result is hashed: advertising matches a customer only when both sides
// wrote the same digits. metadata.json is that library's table (libphonenumber-js 1.13.15, from Google's Apache-2.0 data).
package phone

import (
	_ "embed"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"
)

//go:embed metadata.json
var table []byte

type kind struct {
	pattern *regexp.Regexp
	lengths []int
}

type plan struct {
	code        string
	idd, number *regexp.Regexp
	lengths     []int
	parsing     *regexp.Regexp // the national prefix, or what stands for it
	groups      int
	rewrite     string
	leading     *regexp.Regexp
	rest        []kind
	typed       bool
}

// Parser holds the compiled table. It is safe for concurrent use.
type Parser struct {
	countries map[string]*plan
	codes     map[string][]string
	global    map[string]*plan // numbers of no country
}

const (
	digits      = "0-9\uFF10-\uFF19\u0660-\u0669\u06F0-\u06F9"
	punctuation = "\\-\u2010-\u2015\u2212\u30FC\uFF0D\uFF0F/\uFF0E. \u00A0\u00AD\u200B\u2060\u3000()\uFF08\uFF09\uFF3B\uFF3D\\[\\]~\u2053\u223C\uFF5E"
	afterLabel  = "[:\\.\uFF0E]?[ \u00A0\\t,\\-]*"
	extension   = ";ext=([" + digits + "]{1,20})" +
		"|[ \u00A0\\t,]*(?:e?xt(?:ensi(?:o\u0301?|\u00F3))?n?|\uFF45?\uFF58\uFF54\uFF4E?|\u0434\u043E\u0431|anexo)" + afterLabel + "([" + digits + "]{1,20})#?" +
		"|[ \u00A0\\t,]*(?:[x\uFF58#\uFF03~\uFF5E]|int|\uFF49\uFF4E\uFF54)" + afterLabel + "([" + digits + "]{1,9})#?" +
		"|[\\- ]+([" + digits + "]{1,6})#" +
		"|[ \u00A0\\t]*(?:,{2}|;)" + afterLabel + "([" + digits + "]{1,15})#?" +
		"|[ \u00A0\\t]*(?:,)+" + afterLabel + "([" + digits + "]{1,9})#?"
)

var (
	start    = regexp.MustCompile("[+\uFF0B" + digits + "]")
	end      = regexp.MustCompile("[^" + digits + "#]+$")
	viable   = regexp.MustCompile("(?i)^[" + digits + "]{2}$|^[+\uFF0B]{0,1}(?:[" + punctuation + "]*[" + digits + "]){3,}[" + punctuation + digits + "]*(?:" + extension + ")?$")
	extended = regexp.MustCompile("(?i)(?:" + extension + ")$")
)

// New reads the table.
func New() (*Parser, error) {
	var raw struct {
		Codes     map[string][]string          `json:"country_calling_codes"`
		Countries map[string][]json.RawMessage `json:"countries"`
		Global    map[string][]json.RawMessage `json:"nonGeographic"`
	}
	if err := json.Unmarshal(table, &raw); err != nil {
		return nil, err
	}
	p := &Parser{countries: map[string]*plan{}, global: map[string]*plan{}, codes: raw.Codes}
	for _, s := range []struct {
		from map[string][]json.RawMessage
		to   map[string]*plan
	}{{raw.Countries, p.countries}, {raw.Global, p.global}} {
		for name, fields := range s.from {
			c, err := compile(fields)
			if err != nil {
				return nil, err
			}
			s.to[name] = c
		}
	}
	return p, nil
}

func compile(f []json.RawMessage) (*plan, error) {
	text := func(i int) (s string) {
		if i < len(f) {
			_ = json.Unmarshal(f[i], &s) // 0 stands for none
		}
		return s
	}
	c := &plan{code: text(0), rewrite: text(8)}
	_ = json.Unmarshal(f[3], &c.lengths)
	whole := func(s string) (*regexp.Regexp, error) { return regexp.Compile("^(?:" + s + ")$") }
	var err error
	if c.number, err = whole(text(2)); err != nil {
		return nil, err
	}
	if c.idd, err = regexp.Compile(text(1)); err != nil {
		return nil, err
	}
	prefix := text(7)
	if prefix == "" {
		prefix = text(5)
	}
	if prefix != "" {
		if c.parsing, err = regexp.Compile("^(?:" + prefix + ")"); err != nil {
			return nil, err
		}
		c.groups = c.parsing.NumSubexp()
	}
	if s := text(10); s != "" {
		if c.leading, err = regexp.Compile(s); err != nil {
			return nil, err
		}
	}
	var types []json.RawMessage
	if len(f) > 11 {
		_ = json.Unmarshal(f[11], &types)
	}
	c.typed = len(types) > 0
	for _, t := range types {
		var parts []json.RawMessage
		if json.Unmarshal(t, &parts) != nil || len(parts) == 0 {
			continue
		}
		var s string
		_ = json.Unmarshal(parts[0], &s)
		if s == "" {
			continue
		}
		k := kind{lengths: c.lengths}
		if k.pattern, err = whole(s); err != nil {
			return nil, err
		}
		if len(parts) > 1 {
			var own []int
			if json.Unmarshal(parts[1], &own) == nil && own != nil {
				k.lengths = own
			}
		}
		c.rest = append(c.rest, k)
	}
	return c, nil
}

func (k kind) matches(n string) bool {
	return (k.lengths == nil || slices.Contains(k.lengths, len(n))) && k.pattern.MatchString(n)
}

// known says that n belongs to some kind of number of the plan.
func (c *plan) known(n string) bool {
	return c.number.MatchString(n) && slices.ContainsFunc(c.rest, func(k kind) bool { return k.matches(n) })
}

func (p *Parser) byCode(code string) *plan {
	if names := p.codes[code]; len(names) > 0 && len(names[0]) == 2 {
		return p.countries[names[0]]
	}
	return p.global[code]
}

// country finds whose number n is, among the countries that share a calling code. nil is none.
func (p *Parser) country(code, n string) *plan {
	names := p.codes[code]
	if len(names) == 0 || len(names[0]) != 2 {
		return nil
	}
	if len(names) == 1 {
		return p.countries[names[0]]
	}
	for _, name := range names {
		c := p.countries[name]
		if c.leading != nil {
			if at := c.leading.FindStringIndex(n); n != "" && at != nil && at[0] == 0 {
				return c
			}
		} else if c.known(n) {
			return c
		}
	}
	return nil
}

type length int

const (
	fits length = iota
	short
	long
	impossible
)

func (c *plan) length(n string) length {
	l := c.lengths
	switch {
	case len(l) == 0 || l[0] == len(n):
		return fits
	case l[0] > len(n):
		return short
	case l[len(l)-1] < len(n):
		return long
	case slices.Contains(l[1:], len(n)):
		return fits
	}
	return impossible
}

// national takes the prefix off that people dial inside a country.
func (p *Parser) national(c *plan, n string) string {
	if n == "" || c.parsing == nil {
		return n
	}
	m := c.parsing.FindStringSubmatchIndex(n)
	if m == nil {
		return n
	}
	captured := c.groups > 0 && m[2*c.groups] >= 0 && m[2*c.groups] < m[2*c.groups+1]
	out := n[m[1]:]
	if c.rewrite != "" && captured {
		out = string(c.parsing.ExpandString(nil, strings.ReplaceAll(c.rewrite, "$1", "${1}"), n, m)) + out
	}
	if out == n {
		return n
	}
	if c.number.MatchString(n) && !c.number.MatchString(out) {
		return n
	}
	if c.lengths != nil {
		in := p.country(c.code, out)
		if in == nil {
			in = c
		}
		if l := in.length(out); l == short || l == impossible {
			return n
		}
	}
	return out
}

func digitsOf(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '+' && b.Len() == 0:
			b.WriteByte('+')
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r >= 0xff10 && r <= 0xff19:
			b.WriteByte(byte('0' + r - 0xff10))
		case r >= 0x660 && r <= 0x669:
			b.WriteByte(byte('0' + r - 0x660))
		case r >= 0x6f0 && r <= 0x6f9:
			b.WriteByte(byte('0' + r - 0x6f0))
		}
	}
	return b.String()
}

// International returns the digits of a valid number, country code first and without "+". A number written without a code
// belongs to country, an upper-case ISO code; an unknown country is no country. "" is no valid number.
func (p *Parser) International(text, country string) string {
	if len(utf16.Encode([]rune(text))) > 250 || strings.Contains(text, ";phone-context=") {
		return ""
	}
	at := start.FindStringIndex(text)
	if at == nil {
		return ""
	}
	text = end.ReplaceAllString(text[at[0]:], "")
	if i := strings.Index(text, ";isub="); i > 0 {
		text = text[:i]
	}
	if len([]rune(text)) < 2 || !viable.MatchString(text) {
		return ""
	}
	if at := extended.FindStringIndex(text); at != nil {
		text = text[:at[0]]
	}
	home := p.countries[country]
	code, n, ok := p.callingCode(digitsOf(text), home)
	if !ok {
		return ""
	}
	var c *plan
	switch {
	case code != "":
		c = p.byCode(code)
	case n != "" && home != nil:
		c, code = home, home.code
	}
	if c == nil || n == "" {
		return ""
	}
	n = p.national(c, n)
	if exact := p.country(code, n); exact != nil {
		c = exact
	}
	if len(n) < 2 || len(n) > 17 {
		return ""
	}
	if c.typed && !c.known(n) || !c.typed && !c.number.MatchString(n) {
		return ""
	}
	return code + n
}

// callingCode splits off the country code. ok is false for a number that names a code there is none of.
func (p *Parser) callingCode(n string, home *plan) (code, rest string, ok bool) {
	if n == "" {
		return "", "", false
	}
	if n[0] != '+' {
		abroad := ""
		if home != nil {
			if m := home.idd.FindStringIndex(n); m != nil && m[0] == 0 && m[1] > 0 && !strings.HasPrefix(n[m[1]:], "0") {
				abroad = n[m[1]:]
			}
		}
		if abroad == "" {
			if home != nil && strings.HasPrefix(n, home.code) {
				shorter := n[len(home.code):]
				full := p.national(home, n)
				if !home.number.MatchString(full) && home.number.MatchString(p.national(home, shorter)) || home.length(full) == long {
					return home.code, shorter, true
				}
			}
			return "", n, true
		}
		n = "+" + abroad
	}
	if len(n) > 1 && n[1] == '0' {
		return "", "", false
	}
	for i := 2; i <= 4 && i <= len(n); i++ {
		if p.byCode(n[1:i]) != nil {
			return n[1:i], n[i:], true
		}
	}
	return "", "", false
}
