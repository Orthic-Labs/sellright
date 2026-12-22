// Package bloghtml sanitises the HTML of a blog post before it is stored and served to every visitor. It gives the bytes the
// TypeScript engine's libraries give (sanitize-html over htmlparser2, and postcss for style attributes), because a post must
// survive an edit in either engine unchanged. Only the allow-list of the blog is supported.
package bloghtml

import (
	"html"
	"math"
	"strings"
	"unicode/utf8"
)

type state int

const (
	inText state = iota
	beforeTagName
	inTagName
	inSelfClosingTag
	beforeClosingTagName
	inClosingTagName
	afterClosingTagName
	beforeAttributeName
	inAttributeName
	afterAttributeName
	beforeAttributeValue
	inAttributeValueDq
	inAttributeValueSq
	inAttributeValueNq
	beforeDeclaration
	inDeclaration
	declarationSequence
	beforeComment
	cdataSequence
	inSpecialComment
	inCommentLike
	specialStartSequence
	inSpecialTag
	inPlainText
)

// Elements whose content is not markup. The part after "</" is matched against tag names too.
const (
	seqCdata     = "CDATA["
	seqCdataEnd  = "]]>"
	seqComment   = "--!>"
	seqDoctype   = "doctype"
	seqIframe    = "</iframe"
	seqNoembed   = "</noembed"
	seqNoframes  = "</noframes"
	seqPlaintext = "</plaintext"
	seqScript    = "</script"
	seqStyle     = "</style"
	seqTitle     = "</title"
	seqTextarea  = "</textarea"
	seqXmp       = "</xmp"
)

func specialStart(c byte) string {
	switch c | 0x20 {
	case 'i':
		return seqIframe
	case 'n':
		return seqNoembed
	case 'p':
		return seqPlaintext
	case 's':
		return seqScript
	case 't':
		return seqTitle
	case 'x':
		return seqXmp
	}
	return ""
}

func isSpace(c byte) bool  { return c == ' ' || c == '\n' || c == '\t' || c == '\f' || c == '\r' }
func endsName(c byte) bool { return c == '/' || c == '>' || isSpace(c) }
func isLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }
func isAlnum(c byte) bool  { return isLetter(c) || c >= '0' && c <= '9' }

// events is what the tokenizer reports. Comments and declarations are dropped by every caller, so they are not reported.
type events interface {
	text(s string)
	openTagName(name string)
	openTagEnd()
	selfClosing()
	closeTag(name string)
	attributeName(name string)
	attributeData(s string)
	attributeEnd()
	cdata(s string)
	inForeign() bool
}

type tokenizer struct {
	src      string
	out      events
	state    state
	start, i int
	special  bool
	seq      string
	n        int // matched part of seq
}

func (t *tokenizer) run() {
	for ; t.i < len(t.src); t.i++ {
		t.step(t.src[t.i])
	}
	t.finish()
}

// seek moves to the next c, or to the last byte when there is none.
func (t *tokenizer) seek(c byte) bool {
	if t.i+1 < len(t.src) {
		if k := strings.IndexByte(t.src[t.i+1:], c); k >= 0 {
			t.i += 1 + k
			return true
		}
	}
	t.i = len(t.src) - 1
	return false
}

func (t *tokenizer) comment() { t.n, t.start, t.state = 0, t.i+1, inText }

func (t *tokenizer) step(c byte) {
	switch t.state {
	case inText:
		if c == '<' {
			t.flush(t.i)
			t.state, t.start = beforeTagName, t.i
		} else if c == '&' {
			t.entity(false)
		}
	case inPlainText:
		t.i = len(t.src) - 1
	case beforeTagName:
		switch {
		case c == '!':
			t.state, t.start = beforeDeclaration, t.i+1
		case c == '?':
			t.state, t.start = inSpecialComment, t.i
		case isLetter(c):
			t.start, t.state = t.i, inTagName
			if !t.out.inForeign() {
				if seq := specialStart(c); seq != "" {
					t.special, t.seq, t.n, t.state = true, seq, 3, specialStartSequence
				}
			}
		case c == '/':
			t.state = beforeClosingTagName
		default:
			t.state = inText
			t.step(c)
		}
	case specialStartSequence:
		t.matchSpecial(c)
	case inTagName:
		if endsName(c) {
			t.out.openTagName(t.src[t.start:t.i])
			t.start, t.state = -1, beforeAttributeName
			t.step(c)
		}
	case beforeClosingTagName:
		switch {
		case c == '>':
			t.state, t.start = inText, t.i+1
		case isLetter(c):
			t.state, t.start = inClosingTagName, t.i
		default:
			t.state, t.start = inSpecialComment, t.i
		}
	case inClosingTagName:
		t.closing(c)
	case afterClosingTagName:
		if c == '>' || t.seek('>') {
			t.state, t.start = inText, t.i+1
		}
	case beforeAttributeName:
		switch {
		case c == '>':
			t.out.openTagEnd()
			t.enterBody()
			t.start = t.i + 1
		case c == '/':
			t.state = inSelfClosingTag
		case !isSpace(c):
			t.state, t.start = inAttributeName, t.i
		}
	case inSelfClosingTag:
		if c == '>' {
			t.out.selfClosing()
			t.start = t.i + 1
			t.enterBody() // "<title/>" still opens a title in HTML
		} else if !isSpace(c) {
			t.state = beforeAttributeName
			t.step(c)
		}
	case inAttributeName:
		if c == '=' || endsName(c) {
			t.out.attributeName(t.src[t.start:t.i])
			t.start, t.state = t.i, afterAttributeName
			t.step(c)
		}
	case afterAttributeName:
		switch {
		case c == '=':
			t.state = beforeAttributeValue
		case c == '/' || c == '>':
			t.out.attributeEnd()
			t.start, t.state = -1, beforeAttributeName
			t.step(c)
		case !isSpace(c):
			t.out.attributeEnd()
			t.state, t.start = inAttributeName, t.i
		}
	case beforeAttributeValue:
		switch {
		case c == '"':
			t.state, t.start = inAttributeValueDq, t.i+1
		case c == '\'':
			t.state, t.start = inAttributeValueSq, t.i+1
		case !isSpace(c):
			t.start, t.state = t.i, inAttributeValueNq
			t.step(c)
		}
	case inAttributeValueDq, inAttributeValueSq:
		quote := byte('"')
		if t.state == inAttributeValueSq {
			quote = '\''
		}
		if c == quote {
			t.out.attributeData(t.src[t.start:t.i])
			t.out.attributeEnd()
			t.start, t.state = -1, beforeAttributeName
		} else if c == '&' {
			t.entity(true)
		}
	case inAttributeValueNq:
		if isSpace(c) || c == '>' {
			t.out.attributeData(t.src[t.start:t.i])
			t.out.attributeEnd()
			t.start, t.state = -1, beforeAttributeName
			t.step(c)
		} else if c == '&' {
			t.entity(true)
		}
	case beforeDeclaration:
		switch {
		case c == '[':
			t.state, t.n = cdataSequence, 0
		case c|0x20 == 'd':
			t.state, t.n = declarationSequence, 1
		case c == '>':
			t.comment()
		case c == '-':
			t.state = beforeComment
		default:
			t.state = inSpecialComment
		}
	case declarationSequence:
		switch {
		case t.n == len(seqDoctype):
			t.state = inDeclaration
			t.step(c)
		case c|0x20 == seqDoctype[t.n]:
			t.n++
		case c == '>':
			t.comment()
		default:
			t.state = inSpecialComment
		}
	case inDeclaration, inSpecialComment:
		if c == '>' || t.seek('>') {
			t.state, t.start = inText, t.i+1
		}
	case beforeComment:
		switch c {
		case '-':
			t.state, t.seq, t.n, t.start = inCommentLike, seqComment, 0, t.i+1
		case '>':
			t.comment()
		default:
			t.state = inSpecialComment
		}
	case cdataSequence:
		if c != seqCdata[t.n] {
			t.n, t.state = 0, inSpecialComment
			t.step(c)
		} else if t.n++; t.n == len(seqCdata) {
			t.state, t.seq, t.n, t.start = inCommentLike, seqCdataEnd, 0, t.i+1
		}
	case inCommentLike:
		t.commentLike(c)
	case inSpecialTag:
		t.specialTag(c)
	}
}

func (t *tokenizer) closing(c byte) {
	if endsName(c) {
		t.out.closeTag(t.src[t.start:t.i])
		t.start, t.state = -1, afterClosingTagName
		t.step(c)
	}
}

func (t *tokenizer) enterBody() {
	switch {
	case t.seq == seqPlaintext:
		t.seq, t.state = "", inPlainText
	case t.special:
		t.state, t.n = inSpecialTag, 0
	default:
		t.state = inText
	}
}

// matchSpecial compares a tag name with the special elements. Some share a beginning, so it can switch between them.
func (t *tokenizer) matchSpecial(c byte) {
	if t.n < len(t.seq) {
		if c|0x20 == t.seq[t.n] {
			t.n++
			return
		}
		for _, alt := range []struct {
			at       int
			from, to string
		}{{3, seqScript, seqStyle}, {3, seqTitle, seqTextarea}, {4, seqNoembed, seqNoframes}} {
			if t.n == alt.at && t.seq == alt.from && c|0x20 == alt.to[alt.at] {
				t.seq, t.n = alt.to, alt.at+1
				return
			}
		}
	} else if endsName(c) {
		t.n, t.state = 0, inTagName
		t.step(c)
		return
	}
	t.special, t.seq, t.n, t.state = false, "", 0, inTagName
	t.step(c)
}

// commentLike runs to the end of a comment ("-->", "--!>", or ">" right after "<!--") or a CDATA section.
func (t *tokenizer) commentLike(c byte) {
	isComment := t.seq == seqComment
	switch {
	case isComment && t.n <= 1 && t.i == t.start+t.n && c == '>', isComment && t.n == 2 && c == '>':
		t.comment()
	case isComment && t.n == len(t.seq)-1 && c != '>':
		t.n = 0
		if c == '-' {
			t.n = 1
		}
	case c == t.seq[t.n]:
		if t.n++; t.n == len(t.seq) {
			if !isComment {
				t.out.cdata(t.src[t.start : t.i-2])
			}
			t.comment()
		}
	case t.n == 0:
		if t.seek(t.seq[0]) {
			t.n = 1
		}
	case c != t.seq[t.n-1]:
		t.n = 0
	}
}

func (t *tokenizer) specialTag(c byte) {
	if t.n == len(t.seq) {
		if endsName(c) {
			end := t.i - len(t.seq)
			if t.start < end {
				t.out.text(t.src[t.start:end])
			}
			t.special, t.start = false, end+2
			t.closing(c)
			return
		}
		t.n = 0
	}
	switch {
	case c|0x20 == t.seq[t.n]:
		t.n++
	case t.n != 0:
		t.n = 0
		if c == '<' {
			t.n = 1
		}
	case t.seq == seqTitle || t.seq == seqTextarea: // text with entities
		if c == '&' {
			t.entity(false)
		}
	case t.seek('<'):
		t.n = 1
	}
}

func (t *tokenizer) flush(end int) {
	if end > t.start {
		t.out.text(t.src[t.start:end])
	}
}

// entity decodes the reference at t.i, or leaves the "&" as text.
func (t *tokenizer) entity(attribute bool) {
	value, n := reference(t.src[t.i:], attribute)
	if n == 0 {
		return
	}
	if attribute {
		if t.i > t.start {
			t.out.attributeData(t.src[t.start:t.i])
		}
		t.out.attributeData(value)
	} else {
		t.flush(t.i)
		t.out.text(value)
	}
	t.start = t.i + n
	t.i = t.start - 1
}

// reference decodes a character reference at the start of s and returns the bytes it took, or 0. Without a semicolon only
// the old names count, and in an attribute not even those when a letter, a digit or "=" follows.
func reference(s string, attribute bool) (string, int) {
	if strings.HasPrefix(s, "&#") {
		return numeric(s)
	}
	end := 1
	for end < len(s) && isAlnum(s[end]) {
		end++
	}
	if end < len(s) && s[end] == ';' {
		if v, ok := named(s[1:end], true); ok {
			return v, end + 1
		}
	}
	if attribute {
		v, ok := named(s[1:end], false)
		if !ok || end < len(s) && s[end] == '=' {
			return "", 0
		}
		return v, end
	}
	for k := end; k > 1; k-- {
		if v, ok := named(s[1:k], false); ok {
			return v, k
		}
	}
	return "", 0
}

const longestName = 40 // no entity name is longer

func named(name string, semicolon bool) (string, bool) {
	if name == "" || len(name) > longestName {
		return "", false
	}
	closed := html.UnescapeString("&" + name + ";")
	if semicolon {
		// An unknown name is unchanged, or keeps the rest of itself after an old name it starts with.
		return closed, !strings.HasSuffix(closed, ";") || name == "semi"
	}
	open := html.UnescapeString("&" + name)
	return open, open == closed && !strings.HasPrefix(open, "&"+name) && !strings.HasSuffix(closed, ";")
}

func numeric(s string) (string, int) {
	k, base := 2, 10
	if k < len(s) && s[k]|0x20 == 'x' {
		k, base = 3, 16
	}
	first, n := k, 0
	for ; k < len(s); k++ {
		c, digit := s[k], -1
		switch {
		case c >= '0' && c <= '9':
			digit = int(c - '0')
		case base == 16 && c|0x20 >= 'a' && c|0x20 <= 'f':
			digit = int(c|0x20-'a') + 10
		}
		if digit < 0 {
			break
		}
		n = min(n*base+digit, math.MaxInt32)
	}
	if k == first {
		return "", 0
	}
	if k < len(s) && s[k] == ';' {
		k++
	}
	switch {
	case n == 0 || n > utf8.MaxRune || n >= 0xD800 && n <= 0xDFFF:
		return string(utf8.RuneError), k
	case n >= 0x80 && n <= 0x9F: // read as Windows-1252
		return html.UnescapeString("&#x" + string("89"[n>>4-8]) + string("0123456789abcdef"[n&15]) + ";"), k
	}
	return string(rune(n)), k
}

func (t *tokenizer) finish() {
	end := len(t.src)
	switch t.state {
	case inCommentLike, beforeDeclaration, inSpecialComment, beforeComment, cdataSequence, declarationSequence, inDeclaration:
		return // an unfinished comment
	case inTagName, beforeAttributeName, beforeAttributeValue, afterAttributeName, inAttributeName, inAttributeValueSq, inAttributeValueDq, inAttributeValueNq, inClosingTagName:
		return // an unfinished tag is dropped
	}
	if t.start < 0 { // cut off after a "/" or a closing tag: the source keeps the last character as text
		r, size := utf8.DecodeLastRuneInString(t.src)
		if r > 0xFFFF {
			t.out.text(string(utf8.RuneError)) // half of a surrogate pair
		} else {
			t.out.text(t.src[end-size:])
		}
	} else if t.start < end {
		t.out.text(t.src[t.start:end])
	}
}
