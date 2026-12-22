// Package schema checks the JSON bodies of the licensing, StoreKit and subscription routes. A malformed request is
// answered in one of two ways, and shipped apps read both: routes declared with a schema send the schema library's own
// issue list, byte for byte; the others, and the admin API, send the error envelope with the field that failed first.
//
// Packages cart and catalog/shopreq hold private versions of the same rules for their own fields.
package schema

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

const jsSpace = `\t\n\v\f\r \x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`

var jsonType = regexp.MustCompile(`(?i)^application/([a-z.-]+\+)?json(;[` + jsSpace + `]*[a-zA-Z0-9-]+=([^;]+))*$`)

func errInvalidJSON() error {
	return httpx.NewError(http.StatusBadRequest, "INVALID_JSON", "request body is not valid JSON")
}

func parse(raw []byte) (json.RawMessage, error) {
	raw = bytes.TrimPrefix(raw, []byte("\xEF\xBB\xBF"))
	if !json.Valid(raw) {
		return nil, errInvalidJSON()
	}
	return raw, nil
}

func read(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	return io.ReadAll(r.Body)
}

// Parsed reads a body whatever its content type says, as a handler that parses it itself does.
func Parsed(r *http.Request) (json.RawMessage, error) {
	raw, err := read(r)
	if err != nil {
		return nil, err
	}
	return parse(raw)
}

// Declared reads the body of a route with a declared schema. A request with neither a content type nor a body reads as an
// empty object, so that the checks name what is missing.
func Declared(r *http.Request) (json.RawMessage, error) {
	contentType, _ := auth.Header(r, "Content-Type")
	unsupported := httpx.NewError(http.StatusUnsupportedMediaType, "BAD_REQUEST", "bad request")
	if contentType != "" && !jsonType.MatchString(contentType) {
		return nil, unsupported
	}
	raw, err := read(r)
	if err != nil {
		return nil, err
	}
	if contentType == "" {
		if len(raw) > 0 {
			return nil, unsupported
		}
		return json.RawMessage("{}"), nil
	}
	return parse(raw)
}

// Checker collects the issues of one schema in the order its fields are checked.
type Checker struct {
	issues []json.RawMessage
	first  string
}

type pair struct {
	key   string
	value any
}

func (c *Checker) add(path []string, pairs ...pair) {
	b := []byte{'{'}
	for i, p := range pairs {
		if i > 0 {
			b = append(b, ',')
		}
		k, _ := jsonx.Marshal(p.key)
		v, _ := jsonx.Marshal(p.value) // strings, integers and lists of them always encode
		b = append(append(append(b, k...), ':'), v...)
	}
	if len(c.issues) == 0 {
		c.first = strings.Join(path, ".")
	}
	c.issues = append(c.issues, append(b, '}'))
}

// InvalidError is a request that fails its schema.
type InvalidError struct {
	issues []json.RawMessage
	param  string
}

func (*InvalidError) Error() string { return "invalid request" }

// Err is nil when nothing was wrong.
func (c *Checker) Err() error {
	if len(c.issues) == 0 {
		return nil
	}
	return &InvalidError{c.issues, c.first}
}

// Envelope turns a failed check into the error envelope. Other errors pass through.
func Envelope(err error) error {
	var invalid *InvalidError
	if errors.As(err, &invalid) {
		return &httpx.Error{Status: http.StatusBadRequest, Code: "VALIDATION_ERROR", Message: "invalid request", Param: invalid.param}
	}
	return err
}

// Answer writes a failed check as the issue list. Other errors are returned for the server to map.
func Answer(w http.ResponseWriter, err error) error {
	var invalid *InvalidError
	if !errors.As(err, &invalid) {
		return err
	}
	list, err := jsonx.Marshal(invalid.issues)
	if err != nil {
		return err
	}
	var text bytes.Buffer
	if err := json.Indent(&text, list, "", "  "); err != nil {
		return err
	}
	type body struct {
		Name    string `json:"name"`
		Message string `json:"message"`
	}
	return httpx.WriteJSON(w, http.StatusBadRequest, struct {
		Success bool `json:"success"`
		Error   body `json:"error"`
	}{false, body{"ZodError", text.String()}})
}

// Object is a JSON object under check.
type Object struct {
	c      *Checker
	fields map[string]json.RawMessage
}

// Object checks that raw is an object. If it is not, that is the only issue: its fields are not looked at.
func (c *Checker) Object(raw json.RawMessage) *Object {
	o := &Object{c: c}
	if json.Unmarshal(raw, &o.fields) != nil || o.fields == nil {
		c.wrongType(nil, "object", raw)
		o.c = &Checker{}
	}
	return o
}

// Raw returns a field unchecked; nil when it is absent.
func (o *Object) Raw(name string) json.RawMessage { return o.fields[name] }

func typeName(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "undefined"
	}
	switch raw = bytes.TrimLeft(raw, " \t\r\n"); raw[0] {
	case 'n':
		return "null"
	case '"':
		return "string"
	case 't', 'f':
		return "boolean"
	case '[':
		return "array"
	case '{':
		return "object"
	}
	if f, _ := number(raw); math.IsInf(f, 1) {
		return "Infinity"
	} else if math.IsInf(f, -1) {
		return "-Infinity"
	}
	return "number"
}

func number(raw json.RawMessage) (f float64, ok bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') {
		return 0, false
	}
	f, _ = strconv.ParseFloat(string(raw), 64) // out of range is ±Infinity, as in JavaScript
	return f, true
}

func list(path []string) []string {
	if path == nil {
		return []string{}
	}
	return path
}

func (c *Checker) wrongType(path []string, expected string, raw json.RawMessage) {
	pairs := []pair{{"expected", expected}, {"code", "invalid_type"}}
	name := typeName(raw)
	if strings.HasSuffix(name, "Infinity") {
		pairs = append(pairs, pair{"received", name})
	}
	c.add(path, append(pairs, pair{"path", list(path)}, pair{"message", "Invalid input: expected " + expected + ", received " + name})...)
}

func (c *Checker) size(path []string, small bool, origin, unit string, limit int64) {
	code, bound, sign, word := "too_big", "maximum", "<=", "Too big: expected "
	if small {
		code, bound, sign, word = "too_small", "minimum", ">=", "Too small: expected "
	}
	verb := " to be "
	if unit != "" {
		verb, unit = " to have ", " "+unit
	}
	c.add(path, pair{"origin", origin}, pair{"code", code}, pair{bound, limit}, pair{"inclusive", true}, pair{"path", path},
		pair{"message", word + origin + verb + sign + strconv.FormatInt(limit, 10) + unit})
}

// Format is a string format: the name and pattern shown in the issue list, and the Go equivalent.
type Format struct {
	name, pattern, message string
	re                     *regexp.Regexp
}

const (
	emailSource = `^(?:[A-Za-z0-9_'+\-]+\.)*[A-Za-z0-9_'+\-]*[A-Za-z0-9_+-]@(?:[A-Za-z0-9][A-Za-z0-9\-]*\.)+[A-Za-z]{2,}$`
	uuidSource  = `^([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}|00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff)$`
	guidSource  = `^([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})$`
)

var (
	Email = &Format{"email", "/" + emailSource + "/", "Invalid email address", regexp.MustCompile(emailSource)}
	UUID  = &Format{"uuid", "/" + uuidSource + "/", "Invalid UUID", regexp.MustCompile(uuidSource)}
	GUID  = &Format{"guid", "/" + guidSource + "/", "Invalid GUID", regexp.MustCompile(guidSource)}
)

// None turns a length bound off.
const None = -1

// length checks whatever has a length, as the library does: a list sent for a string is told its type and its size.
func (c *Checker) length(path []string, raw json.RawMessage, lo, hi int64) (ok bool) {
	var n int64
	origin, unit := "string", "characters"
	switch typeName(raw) {
	case "string":
		var s string
		_ = json.Unmarshal(raw, &s)
		n = int64(utf8.RuneCountInString(s)) // the library counts characters, not UTF-16 units
	case "array":
		var a []json.RawMessage
		_ = json.Unmarshal(raw, &a)
		n, origin, unit = int64(len(a)), "array", "items"
	default:
		return true
	}
	ok = true
	if lo >= 0 && n < lo {
		c.size(path, true, origin, unit, lo)
		ok = false
	}
	if hi >= 0 && n > hi {
		c.size(path, false, origin, unit, hi)
		ok = false
	}
	return ok
}

func (c *Checker) text(path []string, raw json.RawMessage, trim bool, lo, hi int64, f *Format) *string {
	var s *string
	if json.Unmarshal(raw, &s) != nil || s == nil {
		c.wrongType(path, "string", raw)
		c.length(path, raw, lo, hi)
		return nil
	}
	if trim {
		*s = jsnum.Trim(*s)
		raw, _ = jsonx.Marshal(*s)
	}
	c.length(path, raw, lo, hi)
	c.Format(path[0], *s, f)
	return s
}

// Format checks a string that did not come from a JSON body, such as a path parameter. A nil format accepts all.
func (c *Checker) Format(name, s string, f *Format) {
	if f != nil && !f.re.MatchString(s) {
		c.add([]string{name}, pair{"origin", "string"}, pair{"code", "invalid_format"}, pair{"format", f.name}, pair{"pattern", f.pattern}, pair{"path", []string{name}},
			pair{"message", f.message})
	}
}

// Length checks a string that did not come from a JSON body.
func (c *Checker) Length(name, s string, lo, hi int64) {
	raw, _ := jsonx.Marshal(s)
	c.length([]string{name}, raw, lo, hi)
}

// Text checks a required string.
func (o *Object) Text(name string, lo, hi int64, f *Format) string {
	if s := o.c.text([]string{name}, o.fields[name], false, lo, hi, f); s != nil {
		return *s
	}
	return ""
}

// TrimmedText is Text on the trimmed value, which it returns.
func (o *Object) TrimmedText(name string, lo, hi int64) string {
	if s := o.c.text([]string{name}, o.fields[name], true, lo, hi, nil); s != nil {
		return *s
	}
	return ""
}

// Optional is nil for an absent field. A null is not absent: it fails.
func (o *Object) Optional(name string, trim bool, lo, hi int64, f *Format) *string {
	raw, ok := o.fields[name]
	if !ok {
		return nil
	}
	return o.c.text([]string{name}, raw, trim, lo, hi, f)
}

// Enum checks a member of a closed list that must be there.
func (o *Object) Enum(name string, options ...string) string {
	if _, ok := o.fields[name]; ok {
		return o.Choice(name, options...)
	}
	o.invalidChoice(name, options)
	return ""
}

func (o *Object) invalidChoice(name string, options []string) {
	o.c.add([]string{name}, pair{"code", "invalid_value"}, pair{"values", options}, pair{"path", []string{name}}, pair{"message", `Invalid option: expected one of "` + strings.Join(options, `"|"`) + `"`})
}

// Choice checks an optional member of a closed list.
func (o *Object) Choice(name string, options ...string) string {
	raw, ok := o.fields[name]
	if !ok {
		return ""
	}
	var s *string
	if json.Unmarshal(raw, &s) == nil && s != nil && slices.Contains(options, *s) {
		return *s
	}
	o.invalidChoice(name, options)
	return ""
}

// Positive checks an optional integer above zero. nullable accepts null, which reads as absent. Only the admin API uses
// it, and that shows the field's name alone.
func (o *Object) Positive(name string, nullable bool) *int64 {
	raw, ok := o.fields[name]
	if !ok || nullable && typeName(raw) == "null" {
		return nil
	}
	f, isNumber := number(raw)
	n, whole := jsnum.SafeInteger(f)
	if !isNumber || !whole || n < 1 {
		o.c.wrongType([]string{name}, "int", raw)
		return nil
	}
	return &n
}

// Record checks an optional object with any fields.
func (o *Object) Record(name string) json.RawMessage {
	raw, ok := o.fields[name]
	if ok && typeName(raw) != "object" {
		o.c.wrongType([]string{name}, "record", raw)
	}
	return raw
}
