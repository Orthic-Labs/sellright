package warehouse

import (
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

const (
	maxAnswer = 32 << 20 // bytes; a longer answer is not read at all
	maxDepth  = 100      // elements inside one another
)

// answer is what a reply of the warehouse says, read as XML. Elements are known by their local name, whatever the prefix.
type answer struct {
	whole   bool // read to its end with every element closed
	garbled bool // not XML, as opposed to XML that only breaks off

	fault, orderID   *string // the first faultstring and OrderID
	added, held      bool    // there is an AddOrderResponse, an OrdHead
	packages, levels []map[string]string
	levelsSeen       bool // stock levels began, whether or not they ended
}

// The elements whose text is read, and those whose texts belong together.
var (
	textElements  = map[string]bool{"faultstring": true, "OrderID": true, "TrackingId": true, "Carrier": true, "DateShipped": true, "DateVoided": true, "OnHand": true, "Available": true}
	blockElements = map[string]bool{"PackagesType": true, "WarehouseLevels": true}
)

// reading is an element whose text is being read.
type reading struct {
	name  string
	depth int
	from  int64 // where its content begins
	mixed bool  // it holds elements, so its content is taken as written
	text  strings.Builder
}

func readAnswer(body string) (a answer) {
	body = legalXML(body)
	d := xml.NewDecoder(strings.NewReader(body))
	// The bytes are taken as they are, whatever encoding the answer names.
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	var texts []*reading
	blocks := map[string]map[string]string{}
	for depth := 0; ; {
		at := d.InputOffset()
		token, err := d.Token()
		if err != nil {
			var syntax *xml.SyntaxError
			a.whole = err == io.EOF
			a.garbled = !a.whole && !(errors.As(err, &syntax) && syntax.Msg == "unexpected EOF")
			return a
		}
		switch t := token.(type) {
		case xml.StartElement:
			if depth++; depth > maxDepth {
				a.garbled = true
				return a
			}
			name, end := t.Name.Local, d.InputOffset()
			if len(texts) > 0 {
				texts[len(texts)-1].mixed = true
			}
			empty := strings.HasSuffix(body[:end], "/>") // <name/> says nothing
			switch {
			case name == "AddOrderResponse":
				a.added = true
			case name == "OrdHead":
				a.held = a.held || !strings.HasSuffix(body[:end], "OrdHead/>")
			case empty:
			case textElements[name]:
				texts = append(texts, &reading{name: name, depth: depth, from: end})
			case blockElements[name] && blocks[name] == nil:
				blocks[name] = map[string]string{}
				a.levelsSeen = a.levelsSeen || name == "WarehouseLevels"
			}
		case xml.CharData:
			if n := len(texts); n > 0 && texts[n-1].depth == depth {
				texts[n-1].text.Write(t)
			}
		case xml.EndElement:
			if n := len(texts); n > 0 && texts[n-1].depth == depth {
				a.keep(texts[n-1], body[texts[n-1].from:max(at, texts[n-1].from)], blocks)
				texts = texts[:n-1]
			}
			if name := t.Name.Local; blocks[name] != nil {
				if name == "PackagesType" {
					a.packages = append(a.packages, blocks[name])
				} else {
					a.levels = append(a.levels, blocks[name])
				}
				delete(blocks, name)
			}
			depth--
		}
	}
}

// keep files the text of an element that has ended. The first of a name counts.
func (a *answer) keep(e *reading, written string, blocks map[string]map[string]string) {
	s := jsnum.Trim(e.text.String())
	if e.mixed {
		s = unescape(jsnum.Trim(written))
	}
	switch e.name {
	case "faultstring":
		if a.fault == nil {
			a.fault = &s
		}
	case "OrderID":
		if a.orderID == nil {
			a.orderID = &s
		}
	default:
		for _, block := range blocks {
			if _, found := block[e.name]; !found {
				block[e.name] = s
			}
		}
	}
}

func unescape(s string) string {
	for _, e := range [][2]string{{"&lt;", "<"}, {"&gt;", ">"}, {"&quot;", `"`}, {"&apos;", "'"}, {"&amp;", "&"}} {
		s = strings.ReplaceAll(s, e[0], e[1])
	}
	return s
}

// xmlChar tells whether XML 1.0 can carry a character.
func xmlChar(r rune) bool {
	return !(r < 0x20 && r != '\t' && r != '\n' && r != '\r' || r >= 0xD800 && r <= 0xDFFF || r == 0xFFFE || r == 0xFFFF || r > 0x10FFFF)
}

var charRef = regexp.MustCompile(`&#(x[0-9A-Fa-f]+|[0-9]+);`)

// legalXML replaces what XML forbids, so that a stray character in one field of an order does not make the whole answer
// unreadable.
func legalXML(body string) string {
	body = strings.Map(func(r rune) rune {
		if !xmlChar(r) {
			return '\uFFFD'
		}
		return r
	}, strings.ToValidUTF8(body, "\uFFFD"))
	return charRef.ReplaceAllStringFunc(body, func(ref string) string {
		digits, base := ref[2:len(ref)-1], 10
		if digits[0] == 'x' {
			digits, base = digits[1:], 16
		}
		if n, err := strconv.ParseUint(digits, base, 32); err != nil || n > 0x10FFFF || !xmlChar(rune(n)) {
			return "\uFFFD"
		}
		return ref
	})
}
