// Package jsval reads stored JSON, such as a store's config, the way the TypeScript engine does, and holds the string
// rules its text output depends on.
package jsval

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

// Parse decodes stored JSON. SQL NULL and unreadable text are nil. Numbers are float64.
func Parse(raw json.RawMessage) any {
	var v any
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil {
		return nil
	}
	return v
}

// Get follows keys through objects. Anything missing on the way is nil.
func Get(v any, keys ...string) any {
	for _, k := range keys {
		o, _ := v.(map[string]any)
		v = o[k]
	}
	return v
}

// Text returns v when it is a string.
func Text(v any) (string, bool) { s, ok := v.(string); return s, ok }

// Trimmed returns v trimmed when it is a string with visible content.
func Trimmed(v any) (string, bool) {
	s, _ := v.(string)
	s = jsnum.Trim(s)
	return s, s != ""
}

// Truthy is Boolean(v).
func Truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0 && !math.IsNaN(x)
	case string:
		return x != ""
	}
	return true
}

// String is String(v) for decoded JSON.
func String(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return Number(x)
	case string:
		return x
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			if e != nil {
				parts[i] = String(e)
			}
		}
		return strings.Join(parts, ",")
	}
	return "[object Object]"
}

// Number is String(f).
func Number(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case f == 0:
		return "0"
	}
	if a := math.Abs(f); a >= 1e21 || a < 1e-6 {
		m, e, _ := strings.Cut(strconv.FormatFloat(f, 'e', -1, 64), "e")
		return m + "e" + e[:1] + strings.TrimLeft(e[1:], "0")
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// Fixed2 is f.toFixed(2) for a finite f below 1e21. A tie goes up: strconv rounds it to even.
func Fixed2(f float64) string {
	r := new(big.Rat).SetFloat64(math.Abs(f))
	r.Add(r.Mul(r, big.NewRat(100, 1)), big.NewRat(1, 2))
	n := new(big.Int).Quo(r.Num(), r.Denom()).String()
	for len(n) < 3 {
		n = "0" + n
	}
	sign := ""
	if f < 0 {
		sign = "-"
	}
	return sign + n[:len(n)-2] + "." + n[len(n)-2:]
}

// Upper is String.prototype.toUpperCase.
func Upper(s string) string {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return cases.Upper(language.Und).String(s)
		}
	}
	return strings.ToUpper(s)
}

// IsSpace is \s of a JavaScript regular expression. SpaceClass is the same set inside a Go one.
func IsSpace(r rune) bool { return jsnum.Trim(string(r)) == "" }

const SpaceClass = `\t\n\v\f\r \x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`

// CollapseSpace is s.replace(/\s+/g, ' ').trim().
func CollapseSpace(s string) string { return strings.Join(strings.FieldsFunc(s, IsSpace), " ") }

// Slice is s.slice(0, n), in UTF-16 units. A pair cut in half becomes U+FFFD, which is what the source writes out.
func Slice(s string, n int) string {
	if len(s) <= n {
		return s
	}
	u := utf16.Encode([]rune(s))
	return string(utf16.Decode(u[:min(n, len(u))]))
}

// EncodeComponent is encodeURIComponent.
func EncodeComponent(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-_.!~*'()", c) >= 0 {
			b.WriteByte(c)
		} else {
			b.Write([]byte{'%', hex[c>>4], hex[c&15]})
		}
	}
	return b.String()
}

const isoTime = "2006-01-02T15:04:05.000Z"

// ISO is Date.toISOString.
func ISO(t time.Time) string { return t.UTC().Format(isoTime) }

// ISOOrNil is ISO for a nullable column.
func ISOOrNil(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := ISO(*t)
	return &s
}

// Fields is a JSON object with its keys in the order given.
type Fields []Field

type Field struct {
	Key   string
	Value any
}

func (f *Fields) Add(key string, value any) { *f = append(*f, Field{key, value}) }

func (f Fields) MarshalJSON() ([]byte, error) {
	b := []byte{'{'}
	for i, x := range f {
		if i > 0 {
			b = append(b, ',')
		}
		k, err := jsonx.Marshal(x.Key)
		if err != nil {
			return nil, err
		}
		v, err := jsonx.Marshal(x.Value)
		if err != nil {
			return nil, err
		}
		b = append(append(append(b, k...), ':'), v...)
	}
	return append(b, '}'), nil
}

// Canonical re-encodes a jsonb column as JSON.stringify(JSON.parse(text)) does: numbers in their shortest form and
// integer keys first. A stored string that itself holds JSON is decoded once more, because the source's column mapping does.
func Canonical(raw *string) (json.RawMessage, error) {
	if raw == nil {
		return json.RawMessage("null"), nil
	}
	text := *raw
	var s string
	if strings.HasPrefix(text, `"`) && json.Unmarshal([]byte(text), &s) == nil && json.Valid([]byte(s)) {
		text = s
	}
	d := json.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	return canonical(nil, d)
}

func canonical(b []byte, d *json.Decoder) ([]byte, error) {
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t := t.(type) {
	case json.Number:
		f, _ := strconv.ParseFloat(string(t), 64)
		if math.IsInf(f, 0) {
			return append(b, "null"...), nil
		}
		return append(b, Number(f)...), nil
	case json.Delim:
		if t == '[' {
			b = append(b, '[')
			for i := 0; d.More(); i++ {
				if i > 0 {
					b = append(b, ',')
				}
				if b, err = canonical(b, d); err != nil {
					return nil, err
				}
			}
			_, err = d.Token()
			return append(b, ']'), err
		}
		var keys []string
		fields := map[string][]byte{}
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, err
			}
			key, _ := k.(string)
			v, err := canonical(nil, d)
			if err != nil {
				return nil, err
			}
			if _, seen := fields[key]; !seen {
				keys = append(keys, key)
			}
			fields[key] = v
		}
		slices.SortStableFunc(keys, func(a, b string) int { return arrayIndex(a) - arrayIndex(b) })
		b = append(b, '{')
		for i, k := range keys {
			if i > 0 {
				b = append(b, ',')
			}
			name, err := jsonx.Marshal(k)
			if err != nil {
				return nil, err
			}
			b = append(append(append(b, name...), ':'), fields[k]...)
		}
		_, err = d.Token()
		return append(b, '}'), err
	}
	v, err := jsonx.Marshal(t)
	if err != nil {
		return nil, fmt.Errorf("stored JSON: %w", err)
	}
	return append(b, v...), nil
}

// arrayIndex is the position class JavaScript gives a property name: integer names first, in order, then the rest.
func arrayIndex(k string) int {
	if n, err := strconv.ParseUint(k, 10, 32); err == nil && n < math.MaxUint32 && strconv.FormatUint(n, 10) == k {
		return int(n)
	}
	return math.MaxUint32
}
