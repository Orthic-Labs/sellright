// Package reqin reads a shop request against a declared schema and answers a malformed one with the issue list of the
// TypeScript engine's schema library, byte for byte. A schema here is written as the route's own is, check by check, and
// runs in the same order. Packages cart and catalog/shopreq hold older copies of parts of these rules.
package reqin

import (
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// Object is a JSON object that remembers the order of its keys. After a schema accepted it, it holds only declared fields,
// each a string, float64, int64, bool, []any or *Object, or nil for null.
type Object struct {
	keys   []string
	fields map[string]any
}

func newObject() *Object { return &Object{fields: map[string]any{}} }

func (o *Object) set(k string, v any) {
	if _, seen := o.fields[k]; !seen {
		o.keys = append(o.keys, k)
	}
	o.fields[k] = v
}

func (o *Object) get(k string) any {
	if v, ok := o.fields[k]; ok {
		return v
	}
	return missing{}
}

// Has reports whether the field was sent, null included.
func (o *Object) Has(k string) bool { _, ok := o.fields[k]; return ok }

// Text is the string in k, or "".
func (o *Object) Text(k string) string { s, _ := o.fields[k].(string); return s }

// Ptr is nil when k is absent or null.
func (o *Object) Ptr(k string) *string {
	if s, ok := o.fields[k].(string); ok {
		return &s
	}
	return nil
}

func (o *Object) Int(k string) int64  { n, _ := o.fields[k].(int64); return n }
func (o *Object) Flag(k string) bool  { b, _ := o.fields[k].(bool); return b }
func (o *Object) List(k string) []any { l, _ := o.fields[k].([]any); return l }
func (o *Object) Value(k string) any  { return o.fields[k] }
func (o *Object) Object(k string) *Object {
	if x, ok := o.fields[k].(*Object); ok {
		return x
	}
	return newObject()
}

// Keys are the names in the order JavaScript lists them.
func (o *Object) Keys() []string { return jsKeyOrder(o.keys) }

func (o *Object) MarshalJSON() ([]byte, error) {
	out := jsval.Fields{}
	for _, k := range o.Keys() {
		out.Add(k, o.fields[k])
	}
	return out.MarshalJSON()
}

type missing struct{}

// issue is one complaint. fatal stops the checks that need a usable value; a string of the wrong length is still a string.
type issue struct {
	fields  jsval.Fields
	path    []any
	message string
	fatal   bool
}

func (i issue) MarshalJSON() ([]byte, error) {
	path := i.path
	if path == nil {
		path = []any{}
	}
	return append(slices.Clone(i.fields), jsval.Field{Key: "path", Value: path}, jsval.Field{Key: "message", Value: i.message}).MarshalJSON()
}

func under(key any, list []issue) []issue {
	for i := range list {
		list[i].path = append([]any{key}, list[i].path...)
	}
	return list
}

func anyFatal(list []issue) bool {
	return slices.ContainsFunc(list, func(i issue) bool { return i.fatal })
}

func f(key string, value any) jsval.Field { return jsval.Field{Key: key, Value: value} }

// Type is one schema.
type Type interface {
	parse(v any) (any, []issue)
}

type typeFunc func(v any) (any, []issue)

func (t typeFunc) parse(v any) (any, []issue) { return t(v) }

func typeName(v any) string {
	switch x := v.(type) {
	case missing:
		return "undefined"
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "boolean"
	case []any:
		return "array"
	case float64:
		switch {
		case math.IsNaN(x):
			return "NaN"
		case math.IsInf(x, 1):
			return "Infinity"
		case math.IsInf(x, -1):
			return "-Infinity"
		}
		return "number"
	}
	return "object"
}

func wrongType(expected string, v any) issue {
	name := typeName(v)
	i := issue{fields: jsval.Fields{f("expected", expected), f("code", "invalid_type")}, message: "Invalid input: expected " + expected + ", received " + name, fatal: true}
	if x, ok := v.(float64); ok && (math.IsNaN(x) || math.IsInf(x, 0)) {
		i.fields.Add("received", name)
	}
	return i
}

func size(small, inclusive bool, origin, unit string, limit int64) issue {
	code, bound, sign, word := "too_big", "maximum", "<", "Too big: expected "
	if small {
		code, bound, sign, word = "too_small", "minimum", ">", "Too small: expected "
	}
	if inclusive {
		sign += "="
	}
	verb := " to be "
	if unit != "" {
		verb, unit = " to have ", " "+unit
	}
	return issue{fields: jsval.Fields{f("origin", origin), f("code", code), f(bound, limit), f("inclusive", inclusive)}, message: word + origin + verb + sign + strconv.FormatInt(limit, 10) + unit}
}

// Check is one rule of a string.
type Check struct {
	run    func(v any) (any, *issue)
	always bool // runs on a value of the wrong type too, as the library's length rules do
}

func length(v any) (n float64, origin, unit string, ok bool) {
	switch x := v.(type) {
	case string:
		return float64(utf8.RuneCountInString(x)), "string", "characters", true
	case []any:
		return float64(len(x)), "array", "items", true
	case *Object:
		if l := x.get("length"); l != (missing{}) {
			return lengthNumber(l), "unknown", "", true
		}
	}
	return 0, "", "", false
}

// lengthNumber is the number JavaScript compares when a field named "length" holds v.
func lengthNumber(v any) float64 {
	switch x := v.(type) {
	case nil:
		return 0
	case float64:
		return x
	case bool:
		if x {
			return 1
		}
		return 0
	case string:
		if n, ok := jsnum.Number(x); ok {
			return n
		}
	case []any: // a list compares as its joined text
		switch len(x) {
		case 0:
			return 0
		case 1:
			if _, isFlag := x[0].(bool); !isFlag {
				return lengthNumber(x[0])
			}
		}
	}
	return math.NaN()
}

func Min(limit int64) Check {
	return Check{always: true, run: func(v any) (any, *issue) {
		if n, origin, unit, ok := length(v); ok && !(n >= float64(limit)) {
			i := size(true, true, origin, unit, limit)
			return v, &i
		}
		return v, nil
	}}
}

func Max(limit int64) Check {
	return Check{always: true, run: func(v any) (any, *issue) {
		if n, origin, unit, ok := length(v); ok && !(n <= float64(limit)) {
			i := size(false, true, origin, unit, limit)
			return v, &i
		}
		return v, nil
	}}
}

// Exactly is the library's length(n).
func Exactly(limit int64) Check {
	return Check{always: true, run: func(v any) (any, *issue) {
		n, origin, unit, ok := length(v)
		if !ok || n == float64(limit) {
			return v, nil
		}
		code, bound, word := "too_small", "minimum", "Too small: expected "
		if n > float64(limit) {
			code, bound, word = "too_big", "maximum", "Too big: expected "
		}
		return v, &issue{fields: jsval.Fields{f("origin", origin), f("code", code), f(bound, limit), f("inclusive", true), f("exact", true)},
			message: word + origin + " to have exactly " + strconv.FormatInt(limit, 10) + " " + unit}
	}}
}

// Trim replaces the value for the checks after it.
func Trim() Check {
	return Check{run: func(v any) (any, *issue) { return jsnum.Trim(v.(string)), nil }}
}

func format(name, source, message string, re *regexp.Regexp) Check {
	return Check{run: func(v any) (any, *issue) {
		if re.MatchString(v.(string)) {
			return v, nil
		}
		return v, &issue{fields: jsval.Fields{f("origin", "string"), f("code", "invalid_format"), f("format", name), f("pattern", source)}, message: message}
	}}
}

const (
	emailSource = `^(?:[A-Za-z0-9_'+\-]+\.)*[A-Za-z0-9_'+\-]*[A-Za-z0-9_+-]@(?:[A-Za-z0-9][A-Za-z0-9\-]*\.)+[A-Za-z]{2,}$`
	uuidSource  = `^([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}|00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff)$`
	guidSource  = `^([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})$`
)

var (
	emailShape = regexp.MustCompile(emailSource)
	uuidShape  = regexp.MustCompile(uuidSource)
	guidShape  = regexp.MustCompile(guidSource)
)

func Email() Check { return format("email", "/"+emailSource+"/", "Invalid email address", emailShape) }
func UUID() Check  { return format("uuid", "/"+uuidSource+"/", "Invalid UUID", uuidShape) }
func GUID() Check  { return format("guid", "/"+guidSource+"/", "Invalid GUID", guidShape) }

// IsUUID is the uuid format on its own.
func IsUUID(s string) bool { return uuidShape.MatchString(s) }

// Pattern is regex(/source/). The source must mean the same in Go.
func Pattern(source string) Check {
	return format("regex", "/"+source+"/", "Invalid string: must match pattern /"+source+"/", regexp.MustCompile(source))
}

// URL accepts what new URL accepts for the hierarchical schemes operators type; the value is trimmed.
func URL() Check {
	return Check{run: func(v any) (any, *issue) {
		s := jsnum.Trim(v.(string))
		if u, err := url.Parse(s); err == nil && u.Scheme != "" && (u.Host != "" || u.Opaque != "") {
			return s, nil
		}
		return v, &issue{fields: jsval.Fields{f("code", "invalid_format"), f("format", "url")}, message: "Invalid URL"}
	}}
}

func run(v any, list []issue, checks []Check) (any, []issue) {
	stopped := anyFatal(list)
	for _, c := range checks {
		if stopped && !c.always {
			continue
		}
		var i *issue
		if v, i = c.run(v); i != nil {
			list = append(list, *i)
		}
	}
	return v, list
}

func String(checks ...Check) Type {
	return typeFunc(func(v any) (any, []issue) {
		var list []issue
		if _, ok := v.(string); !ok {
			list = append(list, wrongType("string", v))
		}
		return run(v, list, checks)
	})
}

// Pipe gives each schema the result of the one before, and stops at the first that complains.
func Pipe(types ...Type) Type {
	return typeFunc(func(v any) (any, []issue) {
		var list []issue
		for _, t := range types {
			if v, list = t.parse(v); len(list) > 0 {
				break
			}
		}
		return v, list
	})
}

func Optional(t Type) Type {
	return typeFunc(func(v any) (any, []issue) {
		if v == (missing{}) {
			return v, nil
		}
		return t.parse(v)
	})
}

func Nullable(t Type) Type {
	return typeFunc(func(v any) (any, []issue) {
		if v == nil {
			return v, nil
		}
		return t.parse(v)
	})
}

func Nullish(t Type) Type { return Optional(Nullable(t)) }

// Default supplies the value of an absent field.
func Default(t Type, value any) Type {
	return typeFunc(func(v any) (any, []issue) {
		if v == (missing{}) {
			return value, nil
		}
		return t.parse(v)
	})
}

func Bool() Type {
	return typeFunc(func(v any) (any, []issue) {
		if _, ok := v.(bool); !ok {
			return v, []issue{wrongType("boolean", v)}
		}
		return v, nil
	})
}

func Number() Type {
	return typeFunc(func(v any) (any, []issue) {
		if n, ok := v.(float64); !ok || math.IsNaN(n) || math.IsInf(n, 0) {
			return v, []issue{wrongType("number", v)}
		}
		return v, nil
	})
}

// Any accepts everything, absence included.
func Any() Type { return typeFunc(func(v any) (any, []issue) { return v, nil }) }

// Bound is one limit of an integer.
type Bound struct {
	small, inclusive bool
	limit            int64
}

func AtLeast(n int64) Bound { return Bound{true, true, n} }
func AtMost(n int64) Bound  { return Bound{false, true, n} }
func Positive() Bound       { return Bound{true, false, 0} }

func (b Bound) holds(n float64) bool {
	l := float64(b.limit)
	switch {
	case b.small && b.inclusive:
		return n >= l
	case b.small:
		return n > l
	}
	return n <= l
}

func Int(bounds ...Bound) Type {
	return typeFunc(func(v any) (any, []issue) {
		if _, list := Number().parse(v); list != nil {
			return v, list
		}
		n := v.(float64)
		if n != math.Trunc(n) {
			return v, []issue{{fields: jsval.Fields{f("expected", "int"), f("format", "safeint"), f("code", "invalid_type")}, message: "Invalid input: expected int, received number", fatal: true}}
		}
		var list []issue
		const note = "Integers must be within the safe integer range."
		if n > jsnum.MaxSafeInteger {
			list = append(list, issue{fields: jsval.Fields{f("code", "too_big"), f("maximum", int64(jsnum.MaxSafeInteger)), f("note", note), f("origin", "int"), f("inclusive", true)},
				message: "Too big: expected int to be <=9007199254740991"})
		} else if n < -jsnum.MaxSafeInteger {
			list = append(list, issue{fields: jsval.Fields{f("code", "too_small"), f("minimum", int64(-jsnum.MaxSafeInteger)), f("note", note), f("origin", "int"), f("inclusive", true)},
				message: "Too small: expected int to be >=-9007199254740991"})
		}
		for _, b := range bounds {
			if !b.holds(n) {
				list = append(list, size(b.small, b.inclusive, "number", "", b.limit))
			}
		}
		if len(list) > 0 {
			return v, list
		}
		return int64(n), nil
	})
}

// Coerced is Number(v) of a query value before t.
func Coerced(t Type) Type {
	return typeFunc(func(v any) (any, []issue) {
		n := math.NaN()
		if s, ok := v.(string); ok {
			if x, ok := jsnum.Number(s); ok {
				n = x
			}
		}
		return t.parse(n)
	})
}

func Enum(values ...string) Type {
	return typeFunc(func(v any) (any, []issue) {
		if s, ok := v.(string); ok && slices.Contains(values, s) {
			return v, nil
		}
		return v, []issue{{fields: jsval.Fields{f("code", "invalid_value"), f("values", values)}, message: `Invalid option: expected one of "` + strings.Join(values, `"|"`) + `"`, fatal: true}}
	})
}

func Literal(value string) Type {
	return typeFunc(func(v any) (any, []issue) {
		if v == any(value) {
			return v, nil
		}
		return v, []issue{{fields: jsval.Fields{f("code", "invalid_value"), f("values", []string{value})}, message: `Invalid input: expected "` + value + `"`, fatal: true}}
	})
}

// Array looks at its elements only when the length is right.
func Array(t Type, checks ...Check) Type {
	return typeFunc(func(v any) (any, []issue) {
		a, ok := v.([]any)
		if !ok {
			return run(v, []issue{wrongType("array", v)}, checks)
		}
		if _, list := run(a, nil, checks); len(list) > 0 {
			return v, list
		}
		out, list := make([]any, len(a)), []issue(nil)
		for i, x := range a {
			y, bad := t.parse(x)
			out[i] = y
			list = append(list, under(i, bad)...)
		}
		return out, list
	})
}

func Union(types ...Type) Type {
	return typeFunc(func(v any) (any, []issue) {
		errors := make([][]issue, len(types))
		usable, at := 0, 0
		for i, t := range types {
			x, list := t.parse(v)
			if len(list) == 0 {
				return x, nil
			}
			if errors[i] = list; !anyFatal(list) {
				usable, at = usable+1, i
			}
		}
		if usable == 1 { // the value has this type and is only out of bounds
			return v, errors[at]
		}
		return v, []issue{{fields: jsval.Fields{f("code", "invalid_union"), f("errors", errors)}, message: "Invalid input", fatal: true}}
	})
}

func Record(key, value Type, checks ...Check) Type {
	return typeFunc(func(v any) (any, []issue) {
		o, ok := v.(*Object)
		if !ok {
			return v, []issue{wrongType("record", v)}
		}
		out, list := newObject(), []issue(nil)
		for _, k := range o.Keys() {
			if k == "__proto__" {
				continue
			}
			if _, bad := key.parse(k); len(bad) > 0 {
				list = append(list, issue{fields: jsval.Fields{f("code", "invalid_key"), f("origin", "record"), f("issues", bad)}, path: []any{k}, message: "Invalid key in record", fatal: true})
				continue
			}
			x, bad := value.parse(o.fields[k])
			list = append(list, under(k, bad)...)
			out.set(k, x)
		}
		_, list = run(out, list, checks)
		return out, list
	})
}

// Refine is a rule on the whole value. It runs unless the value is unusable.
func Refine(holds func(v any) bool, message string, path ...any) Check {
	return Check{run: func(v any) (any, *issue) {
		if holds(v) {
			return v, nil
		}
		return v, &issue{fields: jsval.Fields{f("code", "custom")}, path: path, message: message}
	}}
}

// Field is one declared field.
type Field struct {
	Name string
	Type Type
}

type object struct {
	fields []Field
	strict bool
	checks []Check
}

func Shape(fields ...Field) object { return object{fields: fields} }

// Strict refuses undeclared fields.
func (t object) Strict() object { t.strict = true; return t }

func (t object) With(checks ...Check) object {
	t.checks = append(slices.Clone(t.checks), checks...)
	return t
}

// Partial makes every field optional.
func (t object) Partial() object {
	t.fields = slices.Clone(t.fields)
	for i := range t.fields {
		t.fields[i].Type = Optional(t.fields[i].Type)
	}
	return t
}

func (t object) parse(v any) (any, []issue) {
	o, ok := v.(*Object)
	if !ok {
		return v, []issue{wrongType("object", v)}
	}
	out, list := newObject(), []issue(nil)
	for _, d := range t.fields {
		x, bad := d.Type.parse(o.get(d.Name))
		list = append(list, under(d.Name, bad)...)
		if x != (missing{}) {
			out.set(d.Name, x)
		}
	}
	if t.strict {
		var extra []string
		for _, k := range o.Keys() {
			if !slices.ContainsFunc(t.fields, func(d Field) bool { return d.Name == k }) {
				extra = append(extra, k)
			}
		}
		if len(extra) > 0 {
			word, quoted := "Unrecognized key: ", make([]string, len(extra))
			if len(extra) > 1 {
				word = "Unrecognized keys: "
			}
			for i, k := range extra {
				quoted[i] = `"` + k + `"`
			}
			list = append(list, issue{fields: jsval.Fields{f("code", "unrecognized_keys"), f("keys", extra)}, message: word + strings.Join(quoted, ", ")})
		}
	}
	_, list = run(out, list, t.checks)
	return out, list
}
