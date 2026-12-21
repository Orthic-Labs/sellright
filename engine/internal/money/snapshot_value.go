package money

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

// Stored snapshots are JSON written by another program, and what makes one acceptable is decided on the raw values: an
// absent field, null and 0 differ, unknown fields take part in the hash, and keys keep their order. A Go struct loses
// all of that before the first check runs. So the snapshot readers work on these values, which behave as JavaScript's:
// nil is null, undefinedValue{} is undefined, numbers are float64, objects keep insertion order.

type undefinedValue struct{}

type jsArray struct{ items []any }

type jsObject struct {
	names  []string
	fields map[string]any
}

func newObject(pairs ...any) *jsObject {
	o := &jsObject{fields: map[string]any{}}
	for i := 0; i < len(pairs); i += 2 {
		o.set(pairs[i].(string), pairs[i+1])
	}
	return o
}

func list(items ...any) *jsArray { return &jsArray{items} }

func (o *jsObject) set(key string, v any) {
	if _, ok := o.fields[key]; !ok {
		o.names = append(o.names, key)
	}
	o.fields[key] = v
}

func (o *jsObject) get(key string) any {
	if v, ok := o.fields[key]; ok {
		return v
	}
	return undefinedValue{}
}

func (o *jsObject) has(key string) bool { _, ok := o.fields[key]; return ok }

// keys is Object.keys: names that are array indexes come first, in numeric order, then the rest as inserted.
func (o *jsObject) keys() []string {
	if !slices.ContainsFunc(o.names, isIndexKey) {
		return o.names
	}
	return indexKeysFirst(slices.Clone(o.names))
}

func isIndexKey(k string) bool {
	if k == "" || len(k) > 10 || (k[0] == '0' && k != "0") {
		return false
	}
	n := uint64(0)
	for i := range len(k) {
		if k[i] < '0' || k[i] > '9' {
			return false
		}
		n = n*10 + uint64(k[i]-'0')
	}
	return n < math.MaxUint32
}

func indexKeysFirst(keys []string) []string {
	slices.SortStableFunc(keys, func(a, b string) int {
		x, y := isIndexKey(a), isIndexKey(b)
		switch {
		case x && y:
			return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b))
		case x:
			return -1
		case y:
			return 1
		}
		return 0
	})
	return keys
}

// with is { ...o, pairs }.
func (o *jsObject) with(pairs ...any) *jsObject {
	c := newObject()
	for _, k := range o.keys() {
		c.set(k, o.fields[k])
	}
	for i := 0; i < len(pairs); i += 2 {
		c.set(pairs[i].(string), pairs[i+1])
	}
	return c
}

// omit is a rest pattern: { a, b, ...rest }.
func (o *jsObject) omit(names ...string) *jsObject {
	c := newObject()
	for _, k := range o.keys() {
		if !slices.Contains(names, k) {
			c.set(k, o.fields[k])
		}
	}
	return c
}

// ---- parsing and serialising ----

var errJSON = errors.New("Unreadable JSON")

func parseValue(raw []byte) (any, error) {
	if !json.Valid(raw) {
		return nil, errJSON
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return readValue(d)
}

func readValue(d *json.Decoder) (any, error) {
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
			a := list()
			for d.More() {
				v, err := readValue(d)
				if err != nil {
					return nil, err
				}
				a.items = append(a.items, v)
			}
			_, err = d.Token()
			return a, err
		}
		o := newObject()
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, err
			}
			v, err := readValue(d)
			if err != nil {
				return nil, err
			}
			o.set(k.(string), v)
		}
		_, err = d.Token()
		return o, err
	}
	return t, nil // string, bool, nil
}

// parsed is JSON.parse for text found inside a value. V8's syntax message quotes the text, which can hold shopper data;
// it is not reproduced.
func parsed(text string) any {
	v, err := parseValue([]byte(text))
	if err != nil {
		throwErr(err)
	}
	return v
}

// toValue converts a Go value through its JSON form. An empty raw message is undefined.
func toValue(v any) any {
	raw, ok := v.(json.RawMessage)
	if ok && len(raw) == 0 {
		return undefinedValue{}
	}
	if !ok {
		var err error
		if raw, err = jsonx.Marshal(v); err != nil {
			throwErr(err)
		}
	}
	return parsed(string(raw))
}

// writeValue is JSON.stringify. order arranges each object's keys; nil keeps them as they are.
func writeValue(b []byte, v any, order func(a, b string) int) []byte {
	switch v := v.(type) {
	case nil, undefinedValue:
		return append(b, "null"...)
	case bool:
		return strconv.AppendBool(b, v)
	case float64:
		return append(b, numberText(v, "null")...)
	case string:
		return appendString(b, v)
	case *jsArray:
		b = append(b, '[')
		for i, x := range v.items {
			if i > 0 {
				b = append(b, ',')
			}
			b = writeValue(b, x, order)
		}
		return append(b, ']')
	case *jsObject:
		keys := v.keys()
		if order != nil {
			keys = slices.Clone(v.keys())
			slices.SortStableFunc(keys, order)
			if slices.ContainsFunc(keys, isIndexKey) { // rebuilt as an object, so index names still come first
				keys = indexKeysFirst(keys)
			}
		}
		b = append(b, '{')
		first := true
		for _, k := range keys {
			x := v.fields[k]
			if x == (undefinedValue{}) {
				continue
			}
			if !first {
				b = append(b, ',')
			}
			first = false
			b = appendString(b, k)
			b = append(b, ':')
			b = writeValue(b, x, order)
		}
		return append(b, '}')
	}
	throw("unsupported value")
	return nil
}

func appendString(b []byte, s string) []byte {
	for i := range len(s) {
		if c := s[i]; c < 0x20 || c >= 0x80 || c == '"' || c == '\\' {
			raw, err := jsonx.Marshal(s)
			if err != nil {
				throwErr(err)
			}
			return append(b, raw...)
		}
	}
	b = append(b, '"')
	b = append(b, s...)
	return append(b, '"')
}

// numberText is String(number); notFinite is the text for NaN and the infinities in JSON.
func numberText(f float64, notFinite string) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return notFinite
	}
	if f == 0 {
		return "0" // also -0
	}
	if f == math.Trunc(f) && math.Abs(f) < 1e15 {
		return strconv.FormatInt(int64(f), 10)
	}
	raw, err := json.Marshal(f) // encoding/json follows the ECMAScript number format
	if err != nil {
		throwErr(err)
	}
	return string(raw)
}

func plainJSON(v any) string { return string(writeValue(nil, v, nil)) }

// serial is the form every pricing hash and comparison uses: keys in localeCompare order.
func serial(v any) string {
	if v == (undefinedValue{}) {
		return "undefined" // distinct from null, which serialises to "null"
	}
	return string(writeValue(nil, v, localeCompare))
}

// serialUTF16 orders keys as Array.prototype.sort does. Credit digests use it.
func serialUTF16(v any) string { return string(writeValue(nil, v, compareUTF16)) }

func sha(text string) string {
	d := sha256.Sum256([]byte(text))
	return hex.EncodeToString(d[:])
}

func compareUTF16(a, b string) int {
	for i := range min(len(a), len(b)) {
		if a[i] >= 0x80 || b[i] >= 0x80 {
			return slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b)))
		}
		if a[i] != b[i] {
			return cmp.Compare(a[i], b[i])
		}
	}
	return cmp.Compare(len(a), len(b))
}

// collation is the ICU root order of the printable ASCII characters and the five ASCII white-space controls. The other
// controls carry no weight at all.
const collation = "\t\n\v\f\r _-,;:!?.'\"()[]{}@*/\\&#%`^+<=>|~$0123456789aAbBcCdDeEfFgGhHiIjJkKlLmMnNoOpPqQrRsStTuUvVwWxXyYzZ"

const (
	replacement = '\uFFFD'
	last        = "\U0010FFFD" // unassigned, so it sorts after every real character
)

// localeCompare is a.localeCompare(b) under the engine's English locale. jsnum.CompareKeys covers letters and digits
// only; field names and ids found in stored data can hold anything.
func localeCompare(a, b string) int {
	if a == b {
		return 0
	}
	for _, s := range []string{a, b} {
		for i := range len(s) {
			if s[i] >= 0x80 {
				// A Collator is not safe for concurrent use. ICU sorts U+FFFD, which stands for unreadable text, after
				// everything; the Go tables ignore it.
				if strings.ContainsRune(a+b, replacement) {
					a, b = strings.ReplaceAll(a, string(replacement), last), strings.ReplaceAll(b, string(replacement), last)
				}
				return collate.New(language.English).CompareString(a, b)
			}
		}
	}
	i, j, tie := 0, 0, 0
	for {
		x, y := nextWeight(a, &i), nextWeight(b, &j)
		if x < 0 || y < 0 {
			return cmp.Or(cmp.Compare(x, y), tie)
		}
		p, q := primaryWeight(x), primaryWeight(y)
		if p != q {
			return cmp.Compare(p, q)
		}
		if tie == 0 {
			tie = cmp.Compare(x, y) // case only: lowercase first, decided after every letter
		}
	}
}

func nextWeight(s string, i *int) int {
	for *i < len(s) {
		w := strings.IndexByte(collation, s[*i])
		*i++
		if w >= 0 {
			return w
		}
	}
	return -1
}

func primaryWeight(w int) int {
	if c := collation[w]; c >= 'A' && c <= 'Z' {
		return w - 1
	}
	return w
}

// ---- language semantics ----

func typeError(message string) { throwErr(errors.New(message)) }

func isNullish(v any) bool { return v == nil || v == undefinedValue{} }

func isObject(v any) bool { _, ok := v.(*jsObject); return ok }

func isArray(v any) bool { _, ok := v.(*jsArray); return ok }

// isObjectType is typeof v === 'object' && v.
func isObjectType(v any) bool { return isObject(v) || isArray(v) }

func isString(v any) bool { _, ok := v.(string); return ok }

func isBool(v any) bool { _, ok := v.(bool); return ok }

func isUndefined(v any) bool { return v == undefinedValue{} }

func filled(v any) bool { s, ok := v.(string); return ok && s != "" }

func truthy(v any) bool {
	switch v := v.(type) {
	case nil, undefinedValue:
		return false
	case bool:
		return v
	case float64:
		return v != 0 && !math.IsNaN(v)
	case string:
		return v != ""
	}
	return true
}

func nullishName(v any) string {
	if v == nil {
		return "null"
	}
	return "undefined"
}

// get is v[key], including the exception for null and undefined.
func get(v any, key string) any {
	switch v := v.(type) {
	case nil, undefinedValue:
		typeError("Cannot read properties of " + nullishName(v) + " (reading '" + key + "')")
	case *jsObject:
		return v.get(key)
	case *jsArray:
		if key == "length" {
			return float64(len(v.items))
		}
		if isIndexKey(key) {
			if n, _ := strconv.Atoi(key); n < len(v.items) {
				return v.items[n]
			}
		}
	case string:
		if key == "length" {
			return float64(jsnum.Len(v))
		}
		if isIndexKey(key) {
			if n, _ := strconv.Atoi(key); n < jsnum.Len(v) {
				return string(utf16.Decode(utf16.Encode([]rune(v))[n : n+1]))
			}
		}
	}
	return undefinedValue{}
}

func path(v any, keys ...string) any {
	for _, k := range keys {
		v = get(v, k)
	}
	return v
}

// maybe is v?.[key].
func maybe(v any, key string) any {
	if isNullish(v) {
		return undefinedValue{}
	}
	return get(v, key)
}

func at(v any, i int) any { return get(v, strconv.Itoa(i)) }

func orElse(v, fallback any) any {
	if isNullish(v) {
		return fallback
	}
	return v
}

// items is the receiver of an array method. expr is the call as written in the TypeScript source, which is what the
// exception for a wrong type names.
func items(v any, expr string) []any {
	if a, ok := v.(*jsArray); ok {
		return a.items
	}
	if isNullish(v) {
		typeError("Cannot read properties of " + nullishName(v) + " (reading '" + expr[strings.LastIndexByte(expr, '.')+1:] + "')")
	}
	typeError(expr + " is not a function")
	return nil
}

// each is for (const x of v). name is the source expression, or "" when it is not a plain property path.
func each(v any, name string) []any {
	switch v := v.(type) {
	case *jsArray:
		return v.items
	case string:
		out := []any{}
		for _, r := range v {
			out = append(out, string(r))
		}
		return out
	}
	if name == "" {
		t := "object"
		switch v := v.(type) {
		case float64:
			t = "number " + numberText(v, "Infinity")
		case bool:
			t = "boolean " + strconv.FormatBool(v)
		case nil:
			t = "object null"
		case undefinedValue:
			t = "undefined"
		}
		typeError(t + " is not iterable (cannot read property Symbol(Symbol.iterator))")
	}
	typeError(name + " is not iterable")
	return nil
}

// text is String(v).
func text(v any) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case undefinedValue:
		return "undefined"
	case bool:
		return strconv.FormatBool(v)
	case string:
		return v
	case float64:
		switch {
		case math.IsInf(v, 1):
			return "Infinity"
		case math.IsInf(v, -1):
			return "-Infinity"
		}
		return numberText(v, "NaN")
	case *jsArray:
		parts := make([]string, len(v.items))
		for i, x := range v.items {
			if !isNullish(x) {
				parts[i] = text(x)
			}
		}
		return strings.Join(parts, ",")
	}
	return "[object Object]"
}

// number is the numeric conversion of an arithmetic operand.
func number(v any) float64 {
	switch v := v.(type) {
	case float64:
		return v
	case nil:
		return 0
	case undefinedValue:
		return math.NaN()
	case bool:
		if v {
			return 1
		}
		return 0
	}
	if n, ok := jsnum.Number(text(v)); ok {
		return n
	}
	return math.NaN()
}

// plus is a + b: a string or an object on either side makes it a concatenation.
func plus(a, b any) any {
	joins := func(v any) bool { return isString(v) || isObjectType(v) }
	if joins(a) || joins(b) {
		return text(a) + text(b)
	}
	return number(a) + number(b)
}

// total is items.reduce((n, x) => n + x[key], 0); an empty key adds the items themselves.
func total(xs []any, key string) any {
	var n any = 0.0
	for _, x := range xs {
		if key != "" {
			x = get(x, key)
		}
		n = plus(n, x)
	}
	return n
}

func isSafeInteger(v any) bool {
	f, ok := v.(float64)
	if !ok {
		return false
	}
	_, ok = jsnum.SafeInteger(f)
	return ok
}

// isCents reports an integer within the money range.
func isCents(v any, negative bool) bool {
	f, ok := v.(float64)
	return ok && isSafeInteger(v) && f <= MaxCents && (f >= 0 || negative && f >= -MaxCents)
}

// clone is structuredClone for JSON values.
func clone(v any) any {
	switch v := v.(type) {
	case *jsArray:
		c := &jsArray{make([]any, len(v.items))}
		for i, x := range v.items {
			c.items[i] = clone(x)
		}
		return c
	case *jsObject:
		c := &jsObject{names: slices.Clone(v.keys()), fields: make(map[string]any, len(v.fields))}
		for k, x := range v.fields {
			c.fields[k] = clone(x)
		}
		return c
	}
	return v
}

func oneOf(v any, options ...string) bool {
	s, ok := v.(string)
	return ok && slices.Contains(options, s)
}

// ordered is a JavaScript Map with string keys: iteration follows insertion.
type ordered[V any] struct {
	keys []string
	m    map[string]V
}

func newOrdered[V any]() *ordered[V] { return &ordered[V]{m: map[string]V{}} }

func (o *ordered[V]) set(k string, v V) {
	if _, ok := o.m[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.m[k] = v
}

func (o *ordered[V]) has(k string) bool { _, ok := o.m[k]; return ok }

type stringSet = ordered[struct{}]

func newSet(keys ...string) *stringSet {
	s := newOrdered[struct{}]()
	for _, k := range keys {
		s.set(k, struct{}{})
	}
	return s
}

func (o *ordered[V]) sorted() *jsArray {
	keys := slices.Clone(o.keys)
	slices.SortStableFunc(keys, compareUTF16)
	return textList(keys)
}

func textList(keys []string) *jsArray {
	a := &jsArray{make([]any, len(keys))}
	for i, k := range keys {
		a.items[i] = k
	}
	return a
}

// distinct is new Set(items).size. Objects count by identity.
func distinct(xs []any) int {
	seen := map[any]bool{}
	for _, x := range xs {
		seen[x] = true
	}
	return len(seen)
}
