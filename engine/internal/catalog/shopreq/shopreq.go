// Package shopreq reads the path and query of a shop request as the TypeScript router does, and answers a malformed one
// with its schema library's own issue list, byte for byte. Package cart holds an older private copy of the same rules.
package shopreq

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

var escapes = regexp.MustCompile(`(?:%[0-9A-Fa-f]{2})+`)

// decodeComponent is decodeURIComponent; where that would throw, each run of escapes is decoded on its own or kept.
func decodeComponent(s string) string {
	strict := func(s string) (string, bool) {
		u, err := url.PathUnescape(s)
		return u, err == nil && utf8.ValidString(u)
	}
	if u, ok := strict(s); ok {
		return u
	}
	return escapes.ReplaceAllStringFunc(s, func(run string) string {
		if u, ok := strict(run); ok {
			return u
		}
		return run
	})
}

// Param returns a decoded path parameter.
func Param(r *http.Request, name string) string {
	v := r.PathValue(name)
	if r.URL.RawPath == "" { // the router matched the decoded path, which has lost the spelling of a bad escape
		if utf8.ValidString(v) {
			return v
		}
		v = url.PathEscape(v)
	}
	return decodeComponent(v)
}

// Query holds the values of each name in the order sent.
type Query map[string][]string

func ReadQuery(r *http.Request) Query {
	q := Query{}
	for part := range strings.SplitSeq(r.URL.RawQuery, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		k, v = decodeComponent(strings.ReplaceAll(k, "+", " ")), decodeComponent(strings.ReplaceAll(v, "+", " "))
		if k != "" {
			q[k] = append(q[k], v)
		}
	}
	return q
}

// First returns the first value of name, or "".
func (q Query) First(name string) string {
	if v := q[name]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// InvalidError is the 400 for a request that fails its schema.
type InvalidError struct{ issues []json.RawMessage }

func (*InvalidError) Error() string { return "invalid request" }

func (e *InvalidError) write(w http.ResponseWriter) error {
	list, err := jsonx.Marshal(e.issues)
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

// Answer writes an InvalidError and returns every other error for the server to map.
func Answer(w http.ResponseWriter, err error) error {
	var invalid *InvalidError
	if errors.As(err, &invalid) {
		return invalid.write(w)
	}
	return err
}

// Checker collects the issues of one schema, in the order its fields are checked.
type Checker struct{ issues []json.RawMessage }

func (c *Checker) add(f jsval.Fields) {
	b, _ := f.MarshalJSON() // strings, integers and lists of them always encode
	c.issues = append(c.issues, b)
}

// Err is nil when nothing was wrong.
func (c *Checker) Err() error {
	if len(c.issues) == 0 {
		return nil
	}
	return &InvalidError{c.issues}
}

func (c *Checker) wrongType(field, expected, received string) {
	c.add(jsval.Fields{{Key: "expected", Value: expected}, {Key: "code", Value: "invalid_type"}, {Key: "path", Value: []string{field}},
		{Key: "message", Value: "Invalid input: expected " + expected + ", received " + received}})
}

func (c *Checker) size(field string, small bool, origin, unit string, limit int64) {
	code, bound, sign, word := "too_big", "maximum", "<=", "Too big: expected "
	if small {
		code, bound, sign, word = "too_small", "minimum", ">=", "Too small: expected "
	}
	verb := " to be "
	if unit != "" {
		verb, unit = " to have ", " "+unit
	}
	c.add(jsval.Fields{{Key: "origin", Value: origin}, {Key: "code", Value: code}, {Key: bound, Value: limit}, {Key: "inclusive", Value: true},
		{Key: "path", Value: []string{field}}, {Key: "message", Value: word + origin + verb + sign + strconv.FormatInt(limit, 10) + unit}})
}

// Pattern is a string format: its name in the issue list, the JavaScript source shown there, and the Go equivalent.
type Pattern struct {
	Name, Source, Message string
	Match                 *regexp.Regexp
}

// NoLimit turns a bound off.
const NoLimit = math.MinInt64

// Text checks a required string of lo to hi characters.
func (c *Checker) Text(q Query, field string, lo, hi int64, p *Pattern) string {
	values := q[field]
	if len(values) == 0 {
		c.wrongType(field, "string", "undefined")
		return ""
	}
	s, n, origin, unit := values[0], int64(utf8.RuneCountInString(values[0])), "string", "characters"
	if len(values) > 1 { // a repeated name is a list, which is told its type and its length
		c.wrongType(field, "string", "array")
		n, origin, unit = int64(len(values)), "array", "items"
	}
	if lo != NoLimit && n < lo {
		c.size(field, true, origin, unit, lo)
	}
	if hi != NoLimit && n > hi {
		c.size(field, false, origin, unit, hi)
	}
	if p != nil && len(values) == 1 && !p.Match.MatchString(s) {
		c.add(jsval.Fields{{Key: "origin", Value: "string"}, {Key: "code", Value: "invalid_format"}, {Key: "format", Value: p.Name}, {Key: "pattern", Value: p.Source},
			{Key: "path", Value: []string{field}}, {Key: "message", Value: p.Message}})
	}
	return s
}

// OptionalText is nil when the field is absent.
func (c *Checker) OptionalText(q Query, field string, lo, hi int64) *string {
	if len(q[field]) == 0 {
		return nil
	}
	s := c.Text(q, field, lo, hi, nil)
	return &s
}

// Integer checks a coerced integer within lo and hi. ok is false when the field is absent or wrong.
func (c *Checker) Integer(q Query, field string, lo, hi int64) (n int64, ok bool) {
	values := q[field]
	if len(values) == 0 {
		return 0, false
	}
	f, numeric := jsnum.Number(values[0])
	if !numeric || len(values) > 1 {
		f = math.NaN()
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		name := jsval.Number(f)
		c.add(jsval.Fields{{Key: "expected", Value: "number"}, {Key: "code", Value: "invalid_type"}, {Key: "received", Value: name}, {Key: "path", Value: []string{field}},
			{Key: "message", Value: "Invalid input: expected number, received " + name}})
		return 0, false
	}
	if f != math.Trunc(f) {
		c.add(jsval.Fields{{Key: "expected", Value: "int"}, {Key: "format", Value: "safeint"}, {Key: "code", Value: "invalid_type"}, {Key: "path", Value: []string{field}},
			{Key: "message", Value: "Invalid input: expected int, received number"}})
		return 0, false
	}
	before := len(c.issues)
	unsafe := func(code, bound, sign, word string, limit int64) {
		c.add(jsval.Fields{{Key: "code", Value: code}, {Key: bound, Value: limit}, {Key: "note", Value: "Integers must be within the safe integer range."}, {Key: "origin", Value: "int"},
			{Key: "inclusive", Value: true}, {Key: "path", Value: []string{field}}, {Key: "message", Value: word + ": expected int to be " + sign + strconv.FormatInt(limit, 10)}})
	}
	if f > jsnum.MaxSafeInteger {
		unsafe("too_big", "maximum", "<=", "Too big", jsnum.MaxSafeInteger)
	} else if f < -jsnum.MaxSafeInteger {
		unsafe("too_small", "minimum", ">=", "Too small", -jsnum.MaxSafeInteger)
	}
	if lo != NoLimit && f < float64(lo) {
		c.size(field, true, "number", "", lo)
	}
	if hi != NoLimit && f > float64(hi) {
		c.size(field, false, "number", "", hi)
	}
	if len(c.issues) > before {
		return 0, false
	}
	return int64(f), true
}

// IntegerOr is Integer with a default for an absent field.
func (c *Checker) IntegerOr(q Query, field string, def, lo, hi int64) int64 {
	if len(q[field]) == 0 {
		return def
	}
	n, _ := c.Integer(q, field, lo, hi)
	return n
}

// Choice checks a closed list. It returns "" for an absent field.
func (c *Checker) Choice(q Query, field string, options ...string) string {
	values := q[field]
	if len(values) == 0 {
		return ""
	}
	if len(values) == 1 && slices.Contains(options, values[0]) {
		return values[0]
	}
	c.add(jsval.Fields{{Key: "code", Value: "invalid_value"}, {Key: "values", Value: options}, {Key: "path", Value: []string{field}},
		{Key: "message", Value: `Invalid option: expected one of "` + strings.Join(options, `"|"`) + `"`}})
	return ""
}

// NoRoute answers a path the TypeScript router does not match, such as one with an empty parameter.
func NoRoute(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
	w.WriteHeader(http.StatusNotFound)
	_, err := w.Write([]byte("404 Not Found"))
	return err
}
