package demo

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

// The wrapper parses a visitor's JSON, judges it, sometimes rewrites it and writes it out again, as the original does
// with JSON.parse and JSON.stringify. A value is nil, bool, float64, string, []any or *object; key order is kept.

type object struct {
	keys []string
	m    map[string]any
}

func newObject(pairs ...any) *object {
	o := &object{m: map[string]any{}}
	for i := 0; i+1 < len(pairs); i += 2 {
		o.set(pairs[i].(string), pairs[i+1])
	}
	return o
}

// set keeps the position of a key that is already there, as assignment in an object spread does.
func (o *object) set(k string, v any) {
	if _, ok := o.m[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.m[k] = v
}

func (o *object) clone() *object {
	c := &object{keys: slices.Clone(o.keys), m: make(map[string]any, len(o.m))}
	for k, v := range o.m {
		c.m[k] = v
	}
	return c
}

// absent stands for JavaScript's undefined: a key that is not there.
type absent struct{}

// get reads a member of anything; only an object has any.
func get(v any, k string) any {
	if o, ok := v.(*object); ok {
		if m, ok := o.m[k]; ok {
			return m
		}
	}
	return absent{}
}

// loose is `v == null`.
func loose(v any) bool {
	if _, ok := v.(absent); ok {
		return true
	}
	return v == nil
}

var errJSON = errors.New("invalid JSON")

func parseJSON(data []byte) (any, error) {
	if !json.Valid(data) {
		return nil, errJSON
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	return parseValue(d)
}

func parseValue(d *json.Decoder) (any, error) {
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t := t.(type) {
	case json.Delim:
		if t == '[' {
			list := []any{}
			for d.More() {
				v, err := parseValue(d)
				if err != nil {
					return nil, err
				}
				list = append(list, v)
			}
			_, err = d.Token()
			return list, err
		}
		o := newObject()
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, err
			}
			v, err := parseValue(d)
			if err != nil {
				return nil, err
			}
			name, ok := k.(string)
			if !ok {
				return nil, errJSON
			}
			o.set(name, v)
		}
		_, err = d.Token()
		return o, err
	case json.Number:
		n, _ := strconv.ParseFloat(string(t), 64) // out of range is ±Infinity there and here
		return n, nil
	default:
		return t, nil
	}
}

// stringify is JSON.stringify. A member that is absent is left out.
func stringify(v any) []byte {
	var b bytes.Buffer
	write(&b, v)
	return b.Bytes()
}

func write(b *bytes.Buffer, v any) {
	switch v := v.(type) {
	case nil, absent:
		b.WriteString("null")
	case *object:
		b.WriteByte('{')
		n := 0
		for _, k := range v.order() {
			if _, gone := v.m[k].(absent); gone {
				continue
			}
			if n > 0 {
				b.WriteByte(',')
			}
			n++
			write(b, k)
			b.WriteByte(':')
			write(b, v.m[k])
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, x := range v {
			if i > 0 {
				b.WriteByte(',')
			}
			write(b, x)
		}
		b.WriteByte(']')
	case float64:
		if math.IsInf(v, 0) || math.IsNaN(v) {
			b.WriteString("null")
			return
		}
		if v == 0 {
			v = 0 // -0 is written "0"
		}
		out, _ := jsonx.Marshal(v) // a finite number always encodes
		b.Write(out)
	default:
		out, _ := jsonx.Marshal(v)
		b.Write(out)
	}
}

// order is JavaScript's: array indices ascending, then the other keys as they arrived.
func (o *object) order() []string {
	var idx, rest []string
	for _, k := range o.keys {
		if n, err := strconv.ParseUint(k, 10, 32); err == nil && n < math.MaxUint32 && strconv.FormatUint(n, 10) == k {
			idx = append(idx, k)
		} else {
			rest = append(rest, k)
		}
	}
	if idx == nil {
		return o.keys
	}
	slices.SortFunc(idx, jsnum.CompareKeys)
	slices.SortStableFunc(idx, func(a, b string) int { return len(a) - len(b) })
	return append(idx, rest...)
}

// jsString is String(v). RegExp.test coerces its argument, so the original's checks see this text.
func jsString(v any) string {
	switch v := v.(type) {
	case absent:
		return "undefined"
	case nil:
		return "null"
	case string:
		return v
	case *object:
		return "[object Object]"
	case []any:
		parts := make([]string, len(v))
		for i, x := range v {
			if x != nil {
				parts[i] = jsString(x)
			}
		}
		return strings.Join(parts, ",")
	case float64:
		if math.IsInf(v, 1) {
			return "Infinity"
		}
		if math.IsInf(v, -1) {
			return "-Infinity"
		}
		return string(stringify(v))
	default:
		return string(stringify(v))
	}
}
