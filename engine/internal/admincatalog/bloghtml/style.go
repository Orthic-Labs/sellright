package bloghtml

import (
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// A style attribute is parsed as the body of a rule and written back as "property:value" pairs. One that does not parse is
// dropped whole.

var errStyle = errors.New("the style attribute cannot be parsed")

type tokenKind string

const (
	kindSpace    tokenKind = "space"
	kindString   tokenKind = "string"
	kindBrackets tokenKind = "brackets"
	kindAt       tokenKind = "at-word"
	kindWord     tokenKind = "word"
	kindComment  tokenKind = "comment"
)

// token is a piece of CSS. A control character is its own kind.
type token struct {
	kind tokenKind
	text string
}

const cssSpace = " \n\t\r\f"

var (
	atEnd      = regexp.MustCompile(`[\t\n\f\r "#'()/;\[\\\]{}]`)
	wordEnd    = regexp.MustCompile(`[\t\n\f\r !"#'():;@\[\\\]{}]|/\*`)
	badBracket = regexp.MustCompile(`[^\n\r\x{2028}\x{2029}][\r\n"'(/\\]`)
	hexDigit   = regexp.MustCompile(`^[0-9a-fA-F]`)
	wordChar   = regexp.MustCompile(`[A-Za-z0-9_]`)
)

type cssReader struct {
	css     string
	pos     int
	words   []string
	back    []token
	badTill int
	nodes   []string // of the first rule
}

func (r *cssReader) eof() bool { return len(r.back) == 0 && r.pos >= len(r.css) }

func at(s string, i int) byte {
	if i >= 0 && i < len(s) {
		return s[i]
	}
	return 0
}

// closing finds the next unescaped end after pos.
func closing(css string, pos int, end byte) int {
	for next := pos; ; {
		k := strings.IndexByte(css[next+1:], end)
		if k < 0 {
			return -1
		}
		next += 1 + k
		slashes := 0
		for at(css, next-1-slashes) == '\\' {
			slashes++
		}
		if slashes%2 == 0 {
			return next
		}
	}
}

func (r *cssReader) next() (token, error) {
	if n := len(r.back); n > 0 {
		t := r.back[n-1]
		r.back = r.back[:n-1]
		return t, nil
	}
	css, pos := r.css, r.pos
	take := func(kind tokenKind, end int) (token, error) {
		r.pos = end
		return token{kind, css[pos:end]}, nil
	}
	switch c := css[pos]; {
	case strings.IndexByte(cssSpace, c) >= 0:
		return take(kindSpace, len(css)-len(strings.TrimLeft(css[pos:], cssSpace)))
	case strings.IndexByte("[]{}:;)", c) >= 0:
		return take(tokenKind(c), pos+1)
	case c == '(':
		previous := ""
		if n := len(r.words); n > 0 {
			previous, r.words = r.words[n-1], r.words[:n-1]
		}
		if n := at(css, pos+1); previous == "url" && (pos+1 >= len(css) || strings.IndexByte("'\""+cssSpace, n) < 0) {
			end := closing(css, pos, ')')
			if end < 0 {
				return token{}, errStyle
			}
			return take(kindBrackets, end+1)
		}
		if pos > r.badTill {
			k := strings.IndexByte(css[pos+1:], ')')
			if k >= 0 && !badBracket.MatchString(css[pos:pos+k+2]) {
				return take(kindBrackets, pos+k+2)
			}
			r.badTill = len(css)
			if k >= 0 {
				r.badTill = pos + 1 + k
			}
		}
		return take("(", pos+1)
	case c == '\'' || c == '"':
		end := closing(css, pos, c)
		if end < 0 {
			return token{}, errStyle
		}
		return take(kindString, end+1)
	case c == '@':
		if m := atEnd.FindStringIndex(css[pos+1:]); m != nil {
			return take(kindAt, pos+1+m[0])
		}
		return take(kindAt, len(css))
	case c == '\\':
		end, escape := pos, true
		for at(css, end+1) == '\\' {
			end++
			escape = !escape
		}
		if escape && (end+1 >= len(css) || strings.IndexByte("/"+cssSpace, css[end+1]) < 0) {
			end++
			if end < len(css) && hexDigit.MatchString(css[end:]) {
				for end+1 < len(css) && hexDigit.MatchString(css[end+1:]) {
					end++
				}
				if at(css, end+1) == ' ' {
					end++
				}
			} else if end < len(css) { // a whole character
				for end+1 < len(css) && css[end+1]&0xC0 == 0x80 {
					end++
				}
			}
		}
		return take(kindWord, min(end+1, len(css)))
	case strings.HasPrefix(css[pos:], "/*"):
		k := strings.Index(css[pos+2:], "*/")
		if k < 0 {
			return token{}, errStyle
		}
		return take(kindComment, pos+k+4)
	}
	end := len(css)
	first := 1
	for first < len(css)-pos && css[pos+first]&0xC0 == 0x80 {
		first++
	}
	if m := wordEnd.FindStringIndex(css[pos+first:]); m != nil {
		end = pos + first + m[0]
	}
	r.words = append(r.words, css[pos:end])
	return take(kindWord, end)
}

const notDeclared = "undefined:undefined" // how the source writes a comment, an at-rule or a nested rule

func style(tag, value string) (string, error) {
	r := &cssReader{css: tag + " {" + value + "}", badTill: -1}
	depth, first := 0, true // first: inside the first rule
	add := func(node string) {
		if depth == 1 && first {
			r.nodes = append(r.nodes, node)
		}
	}
	for !r.eof() {
		t, err := r.next()
		if err != nil {
			return "", err
		}
		switch t.kind {
		case kindSpace, ";":
		case "}":
			if depth--; depth < 0 {
				return "", errStyle
			}
			if depth == 0 {
				first = false
			}
		case kindComment:
			add(notDeclared)
		case kindAt:
			if t.text == "@" {
				return "", errStyle
			}
			add(notDeclared)
			opened, closed, err := r.atRule()
			if err != nil {
				return "", err
			}
			if opened {
				depth++
			}
			if closed {
				if depth--; depth < 0 {
					return "", errStyle
				}
				if depth == 0 {
					first = false
				}
			}
		case "{":
			add(notDeclared)
			depth++
		default:
			node, opened, err := r.other(t)
			if err != nil {
				return "", err
			}
			add(node)
			if opened {
				depth++
			}
		}
	}
	if depth > 0 {
		return "", errStyle
	}
	return strings.Join(r.nodes, ";"), nil
}

func (r *cssReader) atRule() (opened, closed bool, err error) {
	var brackets []tokenKind
	for !r.eof() {
		t, err := r.next()
		if err != nil {
			return false, false, err
		}
		n := len(brackets)
		switch {
		case t.kind == "(":
			brackets = append(brackets, ")")
		case t.kind == "[":
			brackets = append(brackets, "]")
		case t.kind == "{" && n > 0:
			brackets = append(brackets, "}")
		case n > 0 && t.kind == brackets[n-1]:
			brackets = brackets[:n-1]
		}
		if len(brackets) == 0 {
			switch t.kind {
			case ";":
				return false, false, nil
			case "{":
				return true, false, nil
			case "}":
				return false, true, nil
			}
		}
	}
	return false, false, nil
}

// other reads a declaration or the selector of a nested rule.
func (r *cssReader) other(t token) (node string, opened bool, err error) {
	custom := strings.HasPrefix(t.text, "--")
	var tokens []token
	var brackets []tokenKind
	colon, end := false, false
loop:
	for {
		tokens = append(tokens, t)
		n := len(brackets)
		switch {
		case t.kind == "(":
			brackets = append(brackets, ")")
		case t.kind == "[":
			brackets = append(brackets, "]")
		case custom && colon && t.kind == "{":
			brackets = append(brackets, "}")
		case n == 0:
			switch t.kind {
			case ";":
				if colon {
					node, err = declaration(tokens, custom)
					return node, false, err
				}
				break loop
			case "{":
				return notDeclared, true, nil
			case "}":
				r.back = append(r.back, t)
				tokens, end = tokens[:len(tokens)-1], true
				break loop
			case ":":
				colon = true
			}
		case t.kind == brackets[n-1]:
			brackets = brackets[:n-1]
		}
		if r.eof() {
			break
		}
		if t, err = r.next(); err != nil {
			return "", false, err
		}
	}
	if len(brackets) > 0 || !colon || !end && !r.eof() {
		return "", false, errStyle
	}
	if !custom {
		for len(tokens) > 0 && blank(tokens[len(tokens)-1]) {
			r.back = append(r.back, tokens[len(tokens)-1])
			tokens = tokens[:len(tokens)-1]
		}
	}
	node, err = declaration(tokens, custom)
	return node, false, err
}

func blank(t token) bool { return t.kind == kindSpace || t.kind == kindComment }

func join(tokens []token) string {
	var b strings.Builder
	for _, t := range tokens {
		b.WriteString(t.text)
	}
	return b.String()
}

func declaration(tokens []token, custom bool) (string, error) {
	if len(tokens) == 0 {
		return "", errStyle
	}
	if tokens[len(tokens)-1].kind == ";" {
		tokens = tokens[:len(tokens)-1]
	}
	start := slices.IndexFunc(tokens, func(t token) bool { return t.kind == kindWord })
	if start < 0 {
		return "", errStyle
	}
	from := start
	for start < len(tokens) && tokens[start].kind != ":" && !blank(tokens[start]) {
		start++
	}
	property := join(tokens[from:start])
	for start < len(tokens) {
		t := tokens[start]
		start++
		if t.kind == ":" {
			break
		}
		if t.kind == kindWord && wordChar.MatchString(t.text) {
			return "", errStyle
		}
	}
	if property != "" && (property[0] == '_' || property[0] == '*') {
		property = property[1:]
	}
	spaces := start
	for start < len(tokens) && blank(tokens[start]) {
		start++
	}
	firstSpaces := tokens[spaces:start]
	tokens = slices.Clone(tokens[start:])
	important := false
	for i := len(tokens) - 1; i >= 0; i-- {
		t := tokens[i]
		word := jsnum.Lower(t.text)
		if word == "!important" {
			important = true
			tokens = tokens[:i]
			for len(tokens) > 0 && tokens[len(tokens)-1].kind == kindSpace {
				tokens = tokens[:len(tokens)-1]
			}
			break
		}
		if word == "important" {
			cache, text := slices.Clone(tokens), ""
			for j := i; j > 0; j-- {
				if strings.HasPrefix(jsnum.Trim(text), "!") && cache[j].kind != kindSpace {
					break
				}
				text = cache[len(cache)-1].text + text
				cache = cache[:len(cache)-1]
			}
			if strings.HasPrefix(jsnum.Trim(text), "!") {
				important = true
				tokens = cache
			}
		}
		if !blank(t) {
			break
		}
	}
	if slices.ContainsFunc(tokens, func(t token) bool { return !blank(t) }) {
		firstSpaces = nil
	}
	value := raw(append(slices.Clone(firstSpaces), tokens...), custom)
	if strings.Contains(value, ":") && !custom {
		if err := missedSemicolon(tokens); err != nil {
			return "", err
		}
	}
	if important {
		value += " !important"
	}
	return property + ":" + value, nil
}

// raw joins a value and drops the comments that separate nothing.
func raw(tokens []token, custom bool) string {
	value, last := "", ""
	kind := func(i int) tokenKind {
		if i < 0 || i >= len(tokens) {
			return "" // the edge is as safe as a space
		}
		return tokens[i].kind
	}
	safe := func(k tokenKind) bool { return k == "" || k == kindSpace }
	for i, t := range tokens {
		if t.kind == kindSpace && i == len(tokens)-1 && !custom {
			continue
		}
		if t.kind == kindComment && (safe(kind(i-1)) || safe(kind(i+1)) || last == ",") {
			continue
		}
		value += t.text
		last = t.text[len(t.text)-1:]
	}
	return value
}

// missedSemicolon refuses "a: b c: d", which is two declarations run together.
func missedSemicolon(tokens []token) error {
	brackets, previous := 0, (*token)(nil)
	for i := range tokens {
		t := &tokens[i]
		switch t.kind {
		case "(":
			brackets++
		case ")":
			brackets--
		}
		if brackets == 0 && t.kind == ":" && (previous == nil || previous.kind != kindWord || previous.text != "progid") {
			return errStyle
		}
		if brackets == 0 && t.kind == ":" {
			continue
		}
		previous = t
	}
	return nil
}
