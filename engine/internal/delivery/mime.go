package delivery

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Orthic-Labs/sellright/engine/internal/delivery/idna"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// The message is composed byte for byte as the TypeScript engine's mail library composes it. A mail that waits in the
// outbox may be sent by either engine, and spam filters learn the shape of a sender's mail.

const (
	lineLength = 76
	wordLength = 52        // of an encoded word, delimiters included
	sliceSize  = 64 * 1024 // the source encodes this much at a time; where a slice ends shows in the soft line breaks
)

// Mail is one message. HTML "" sends plain text only.
type Mail struct {
	To, From, ReplyTo   string
	Subject, Text, HTML string
}

// composed is a message ready to send. envelope addresses have no name.
type composed struct {
	from, to  string
	messageID string
	data      []byte
}

// random makes what must be unique. Tests replace it.
type random func(bytes int) string

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var errAddress = errors.New("the address has a form this engine does not send to or from")

func compose(m Mail, now time.Time, rnd random) (*composed, error) {
	from, err := parseAddress(m.From)
	if err != nil {
		return nil, err
	}
	to, err := parseAddress(m.To)
	if err != nil {
		return nil, err
	}
	host := from.address[strings.LastIndexByte(from.address, '@')+1:]
	out := &composed{from: from.address, to: to.address}
	boundary := "--_NmP-" + rnd(8) + "-Part_1"
	out.messageID = "<" + rnd(4) + "-" + rnd(2) + "-" + rnd(2) + "-" + rnd(2) + "-" + rnd(6) + "@" + host + ">"

	var b strings.Builder
	header := func(name, value string) {
		if jsnum.Trim(value) != "" {
			b.WriteString(fold(name + ": " + value))
			b.WriteString("\r\n")
		}
	}
	header("From", from.header())
	header("To", to.header())
	if m.ReplyTo != "" {
		reply, err := parseAddress(m.ReplyTo)
		if err != nil {
			return nil, err
		}
		header("Reply-To", reply.header())
	}
	header("Subject", headerText(m.Subject))
	header("Message-ID", out.messageID)
	date := func() {
		header("Date", now.UTC().Format("Mon, 02 Jan 2006 15:04:05")+" +0000")
		header("MIME-Version", "1.0")
	}
	switch {
	case m.Text != "" && m.HTML != "":
		date()
		header("Content-Type", `multipart/alternative; boundary="`+boundary+`"`)
		b.WriteString("\r\n")
		for i, part := range [][2]string{{"text/plain", m.Text}, {"text/html", m.HTML}} {
			if i > 0 {
				b.WriteString("\r\n")
			}
			encoding := transferEncoding(part[1])
			b.WriteString("--" + boundary + "\r\n")
			header("Content-Type", part[0]+"; charset=utf-8")
			header("Content-Transfer-Encoding", encoding)
			b.WriteString("\r\n")
			b.WriteString(encodeBody(part[1], encoding))
		}
		b.WriteString("\r\n--" + boundary + "--\r\n")
	default:
		kind, body := "text/plain", m.Text
		if body == "" && m.HTML != "" {
			kind, body = "text/html", m.HTML
		}
		encoding := transferEncoding(body)
		if body == "" { // an empty message has no encoding
			date()
			header("Content-Type", "text/plain")
			b.WriteString("\r\n")
			break
		}
		header("Content-Transfer-Encoding", encoding)
		date()
		header("Content-Type", kind+"; charset=utf-8")
		b.WriteString("\r\n" + encodeBody(body, encoding))
	}
	text := b.String()
	if !strings.HasSuffix(text, "\n") {
		text = strings.TrimSuffix(text, "\r") + "\r\n"
	}
	out.data = []byte(text)
	return out, nil
}

// ── addresses ──

type mailbox struct{ name, address string }

var (
	wordName  = regexp.MustCompile(`^[A-Za-z0-9_ ]*$`)
	asciiName = regexp.MustCompile(`^[\x20-\x7e]*$`)
	plainAddr = regexp.MustCompile(`^[^\s"(),:;<>@\[\\\]]+@[^\s"(),:;<>@\[\\\]]+$`)
	dotAtom   = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+\\-/=?^_`{|}~\u0080-\U0010FFFF]+(?:\\.[A-Za-z0-9!#$%&'*+\\-/=?^_`{|}~\u0080-\U0010FFFF]+)*$")
)

func (m mailbox) header() string {
	switch {
	case m.name == "":
		return m.address
	case wordName.MatchString(m.name):
		return m.name + " <" + m.address + ">"
	case asciiName.MatchString(m.name):
		return `"` + strings.NewReplacer(`"`, `\"`, `\`, `\\`).Replace(m.name) + `" <` + m.address + ">"
	}
	return encodeWord(m.name) + " <" + m.address + ">"
}

// parseAddress reads "a@b", "<a@b>", "Name <a@b>" and "\"Quoted, name\" <a@b>": what staff and customers may enter. Lists,
// groups, comments and quoted local parts are refused, never guessed at: a guess could mail somebody else.
func parseAddress(raw string) (mailbox, error) {
	s := jsnum.Trim(raw)
	name, addr := "", s
	if i := strings.IndexByte(s, '<'); i >= 0 {
		if !strings.HasSuffix(s, ">") || strings.Count(s, "<") != 1 || strings.Count(s, ">") != 1 {
			return mailbox{}, errAddress
		}
		name, addr = jsnum.Trim(s[:i]), jsnum.Trim(s[i+1:len(s)-1])
	}
	if strings.HasPrefix(name, `"`) {
		inner, ok := unquote(name)
		if !ok {
			return mailbox{}, errAddress
		}
		name = inner
	} else if strings.ContainsAny(name, `"():;\@`) { // a comma may stand in a shop's name
		return mailbox{}, errAddress
	}
	name = strings.Join(strings.FieldsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }), " ")
	if !plainAddr.MatchString(addr) {
		return mailbox{}, errAddress
	}
	at := strings.LastIndexByte(addr, '@')
	user, domain := addr[:at], addr[at+1:]
	if !dotAtom.MatchString(user) {
		return mailbox{}, errAddress
	}
	domain = strings.ToLower(domain)
	for i := range len(domain) {
		if domain[i] >= 0x80 {
			ascii, err := idna.ToASCII(domain)
			if err != nil {
				return mailbox{}, errAddress
			}
			if isASCII(user) {
				domain = ascii
			}
			break
		}
	}
	return mailbox{name: name, address: user + "@" + domain}, nil
}

func unquote(s string) (string, bool) {
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if i++; i >= len(s)-1 {
				return "", false
			}
			b.WriteByte(s[i])
		case '"':
			return jsnum.Trim(b.String()), i == len(s)-1
		default:
			b.WriteByte(s[i])
		}
	}
	return "", false
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// ── header values ──

func headerText(s string) string {
	s = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(s)
	for _, r := range s {
		if r == '"' || r >= 0x80 || r == 0x7f || r < 0x20 && r != '\t' {
			return encodeWord(s)
		}
	}
	return s
}

// quotedReadable says that most letters stay readable in quoted-printable, which then beats base64. Lengths count
// UTF-16 units, as the source counts.
func quotedReadable(s string) bool {
	other, latin := 0, 0
	for _, r := range s {
		switch {
		case r >= 0x80:
			other += max(1, utf16.RuneLen(r))
		case r < 0x20 && r != '\t' && r != '\n' && r != '\r':
			other++
		case r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z':
			latin++
		}
	}
	return other < latin
}

func encodeWord(s string) string {
	const open, limit = "=?UTF-8?", wordLength - 12
	if quotedReadable(s) {
		var b strings.Builder
		quoted := quote([]byte(s), 0, false)
		for i := range len(quoted) {
			switch c := quoted[i]; {
			case c == ' ':
				b.WriteByte('_')
			case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!*+-/=", c) >= 0:
				b.WriteByte(c)
			default:
				b.WriteString("=" + hexByte(c))
			}
		}
		text := b.String()
		if len(text) > limit {
			text = strings.Join(splitWord(text, limit), "?= "+open+"Q?")
		}
		return open + "Q?" + text + "?="
	}
	const room = limit / 4 * 3
	b64 := base64.StdEncoding.EncodeToString([]byte(s))
	if len(b64) > room {
		var parts []string
		part := ""
		for i, r := range s {
			if c := string(r); i == 0 || len(part)+len(c) <= room {
				part += c
			} else {
				parts, part = append(parts, base64.StdEncoding.EncodeToString([]byte(part))), c
			}
		}
		b64 = strings.Join(append(parts, base64.StdEncoding.EncodeToString([]byte(part))), "?= "+open+"B?")
	}
	return open + "B?" + b64 + "?="
}

// splitWord cuts quoted text without cutting an escape or a UTF-8 sequence.
func splitWord(s string, limit int) (out []string) {
	for s != "" {
		cut := min(limit, len(s))
		for i := max(0, cut-2); i < cut; i++ {
			if s[i] == '=' {
				cut = i
			}
		}
		whole := cut
		for cut > 0 && cut+2 < len(s) && s[cut] == '=' {
			if c := unhex(s[cut+1 : cut+3]); c < 0x80 || c >= 0xc2 {
				break
			}
			cut -= 3
		}
		if cut <= 0 {
			cut = whole
		}
		out, s = append(out, s[:cut]), s[cut:]
	}
	return out
}

// fold breaks a header at whitespace.
func fold(s string) string {
	r, out := []rune(s), strings.Builder{}
	space := func(c rune) bool { return c == ' ' || c == '\t' || c == 0xa0 }
	for pos := 0; pos < len(r); {
		if len(r)-pos < lineLength {
			out.WriteString(string(r[pos:]))
			break
		}
		end := pos + lineLength
		last := end
		for last > pos && !space(r[last-1]) {
			last--
		}
		for last > pos && space(r[last-1]) {
			last--
		}
		if last > pos {
			end = last
		} else {
			for end < len(r) && !space(r[end]) {
				end++
			}
		}
		out.WriteString(string(r[pos:end]))
		if pos = end; pos < len(r) {
			out.WriteString("\r\n")
		}
	}
	return out.String()
}

// ── bodies ──

func transferEncoding(s string) string {
	plain := true
	for _, r := range s {
		if r >= 0x80 || r < 0x20 && r != '\t' && r != '\n' && r != '\r' {
			plain = false
			break
		}
	}
	if plain && !longLines(s) {
		return "7bit"
	}
	if quotedReadable(s) {
		return "quoted-printable"
	}
	return "base64"
}

func longLines(s string) bool {
	if len(s) > 128*1024 {
		return true
	}
	n := 0
	for i := range len(s) {
		if n++; s[i] == '\n' || s[i] == '\r' {
			n = 0
		}
		if n > lineLength {
			return true
		}
	}
	return false
}

func encodeBody(s, encoding string) string {
	switch encoding {
	case "quoted-printable":
		return quotedPrintable(s)
	case "base64":
		var b strings.Builder
		text := base64.StdEncoding.EncodeToString([]byte(s))
		for len(text) > lineLength {
			b.WriteString(text[:lineLength] + "\r\n")
			text = text[lineLength:]
		}
		return b.String() + text
	}
	return s
}

const hexDigits = "0123456789ABCDEF"

func hexByte(c byte) string { return string([]byte{hexDigits[c>>4], hexDigits[c&15]}) }

func unhex(s string) byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		return 0
	}
	return b[0]
}

// quote escapes a slice. next is the byte after it, when more follows.
func quote(b []byte, next byte, more bool) string {
	var out strings.Builder
	for i, c := range b {
		literal := c == '\t' || c == '\n' || c == '\r' || c >= 0x20 && c <= 0x7e && c != '='
		if literal && (c == ' ' || c == '\t') {
			switch {
			case i+1 < len(b):
				literal = b[i+1] != '\n' && b[i+1] != '\r'
			case more:
				literal = next != '\n' && next != '\r'
			default:
				literal = false
			}
		}
		if literal {
			out.WriteByte(c)
		} else {
			out.WriteString("=" + hexByte(c))
		}
	}
	return out.String()
}

func quotedPrintable(s string) string {
	var out strings.Builder
	line := ""
	encode := func(b []byte) {
		for len(b) > 0 {
			n := min(sliceSize, len(b))
			var next byte
			if n < len(b) {
				next = b[n]
			}
			text := softWrap(line + quote(b[:n], next, n < len(b)))
			last := strings.LastIndexByte(text, '\n') + 1
			out.WriteString(text[:last])
			line, b = text[last:], b[n:]
		}
	}
	// Whitespace at the very end is encoded by itself, once nothing can follow it.
	end := len(s)
	for end > 0 && (s[end-1] == ' ' || s[end-1] == '\t') {
		end--
	}
	if len(s)-end > sliceSize {
		end = len(s)
	}
	encode([]byte(s[:end]))
	encode([]byte(s[end:]))
	return out.String() + line
}

// softWrap inserts soft line breaks, by preference after a space or a punctuation mark near the end of the line.
func softWrap(s string) string {
	if len(s) <= lineLength {
		return s
	}
	const margin = lineLength / 3
	var out strings.Builder
	for pos := 0; pos < len(s); {
		line := s[pos:min(pos+lineLength, len(s))]
		tail := max(0, len(line)-margin)
		if i := strings.Index(line, "\r\n"); i >= 0 {
			line = line[:i+2]
		} else if strings.HasSuffix(line, "\n") {
			// a complete line
		} else if i := strings.LastIndexByte(line, '\n'); i >= tail && !strings.Contains(line[i:], "\r") {
			line = line[:i+1]
		} else {
			if i := strings.LastIndexAny(line, " \t.,!?"); len(line) > lineLength-margin && i >= tail {
				line = line[:i+1]
			} else if n := openEscape(line); n > 0 {
				if n < 3 {
					line = line[:len(line)-n]
				}
				for len(line) > 3 && len(line) < len(s)-pos && !onlyEscapes(line) && openEscape(line) == 3 {
					c := unhex(line[len(line)-2:])
					if c < 0x80 {
						break
					}
					line = line[:len(line)-3]
					if c >= 0xc0 {
						break
					}
				}
			}
			if line == "" {
				line = s[pos:min(pos+lineLength, len(s))]
			}
			if pos+len(line) < len(s) && !strings.HasSuffix(line, "\n") {
				if len(line) == lineLength {
					if openEscape(line) == 3 {
						line = line[:len(line)-3]
					} else {
						line = line[:len(line)-1]
					}
				}
				pos += len(line)
				out.WriteString(line + "=\r\n")
				continue
			}
		}
		pos += len(line)
		out.WriteString(line)
	}
	return out.String()
}

func hexDigit(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// openEscape is the length of the escape, complete or cut, that line ends with; 0 for none.
func openEscape(line string) int {
	for n := 1; n <= 3 && n <= len(line); n++ {
		c := line[len(line)-n]
		if c == '=' {
			return n
		}
		if !hexDigit(c) {
			return 0
		}
	}
	return 0
}

func onlyEscapes(line string) bool {
	if len(line)%3 != 0 || len(line) > 12 {
		return false
	}
	for i := 0; i < len(line); i += 3 {
		if line[i] != '=' || !hexDigit(line[i+1]) || !hexDigit(line[i+2]) {
			return false
		}
	}
	return utf8.ValidString(line)
}
