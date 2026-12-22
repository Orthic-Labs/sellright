// Package jsvalue holds JSON the way JavaScript does: JSON.parse, JSON.stringify and String() with its numbers, key order
// and strings. Text that is hashed or compared with the other engine's goes through it.
package jsvalue

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

// A value is nil, bool, float64, string, []any or *Object.

// Object remembers the order JavaScript lists its keys in.
type Object struct {
	Keys   []string
	fields map[string]any
}

func NewObject() *Object { return &Object{fields: map[string]any{}} }

// Set keeps the place of a key that is there already. Call Order after the last one.
func (o *Object) Set(key string, v any) {
	if _, seen := o.fields[key]; !seen {
		o.Keys = append(o.Keys, key)
	}
	o.fields[key] = v
}

// Get tells an absent key from a null one.
func (o *Object) Get(key string) (v any, sent bool) {
	if o == nil {
		return nil, false
	}
	v, sent = o.fields[key]
	return v, sent
}

// Order puts array-index names first in ascending order, as every JavaScript object does.
func (o *Object) Order() {
	index := func(k string) (uint64, bool) {
		n, err := strconv.ParseUint(k, 10, 32)
		return n, err == nil && n < math.MaxUint32 && strconv.FormatUint(n, 10) == k
	}
	slices.SortStableFunc(o.Keys, func(a, b string) int {
		x, xi := index(a)
		y, yi := index(b)
		switch {
		case xi && yi:
			return int(int64(x) - int64(y))
		case xi:
			return -1
		case yi:
			return 1
		}
		return 0
	})
}

var errInvalidJSON = errors.New("invalid JSON")

// Parse is JSON.parse.
func Parse(raw []byte) (any, error) {
	if !json.Valid(raw) {
		return nil, errInvalidJSON
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return parseValue(d)
}

func parseValue(d *json.Decoder) (any, error) {
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t := t.(type) {
	case json.Number:
		f, _ := strconv.ParseFloat(string(t), 64) // out of range is ±Infinity, as in JavaScript
		return f, nil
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
		o := NewObject()
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, err
			}
			v, err := parseValue(d)
			if err != nil {
				return nil, err
			}
			o.Set(k.(string), v)
		}
		o.Order()
		_, err = d.Token()
		return o, err
	}
	return t, nil
}

func number(f float64) string {
	if f == 0 {
		return "0" // negative zero too
	}
	b, err := json.Marshal(f)
	if err != nil {
		return "null"
	}
	return string(b)
}

// Stringify is JSON.stringify.
func Stringify(v any) ([]byte, error) { return appendValue(nil, v) }

func appendValue(b []byte, v any) ([]byte, error) {
	var err error
	switch v := v.(type) {
	case float64:
		return append(b, number(v)...), nil
	case []any:
		b = append(b, '[')
		for i, x := range v {
			if i > 0 {
				b = append(b, ',')
			}
			if b, err = appendValue(b, x); err != nil {
				return nil, err
			}
		}
		return append(b, ']'), nil
	case *Object:
		b = append(b, '{')
		for i, k := range v.Keys {
			if i > 0 {
				b = append(b, ',')
			}
			if b, err = appendValue(b, k); err != nil {
				return nil, err
			}
			if b, err = appendValue(append(b, ':'), v.fields[k]); err != nil {
				return nil, err
			}
		}
		return append(b, '}'), nil
	}
	text, err := jsonx.Marshal(v)
	return append(b, text...), err
}

// Text is String(v).
func Text(v any) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case string:
		return v
	case bool:
		return strconv.FormatBool(v)
	case float64:
		switch {
		case math.IsInf(v, 1):
			return "Infinity"
		case math.IsInf(v, -1):
			return "-Infinity"
		}
		return number(v)
	case []any:
		parts := make([]string, len(v))
		for i, x := range v {
			if x != nil {
				parts[i] = Text(x)
			}
		}
		return strings.Join(parts, ",")
	}
	return "[object Object]"
}

// Plain is v in the form encoding/json decodes to, for the packages that take a claim as any.
func Plain(v any) any {
	switch v := v.(type) {
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = Plain(x)
		}
		return out
	case *Object:
		out := make(map[string]any, len(v.Keys))
		for k, x := range v.fields {
			out[k] = Plain(x)
		}
		return out
	}
	return v
}

// Comparer returns String.prototype.localeCompare. A collator is not safe for concurrent use, hence one per call.
func Comparer() func(a, b string) int {
	var c *collate.Collator
	return func(a, b string) int {
		if word(a) && word(b) {
			return jsnum.CompareKeys(a, b)
		}
		if c == nil {
			c = collate.New(language.Und)
		}
		return c.CompareString(a, b)
	}
}

func word(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') }) < 0
}

// Stable sorts the keys of every object, so that a client which serialises a claim in another order still replays.
func Stable(v any, compare func(a, b string) int) any {
	switch v := v.(type) {
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = Stable(x, compare)
		}
		return out
	case *Object:
		out := NewObject()
		keys := slices.Clone(v.Keys)
		slices.SortStableFunc(keys, compare)
		for _, k := range keys {
			out.Set(k, Stable(v.fields[k], compare))
		}
		out.Order()
		return out
	}
	return v
}
