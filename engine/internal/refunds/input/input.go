// Package input checks admin request bodies. The admin API answers a malformed one with the field that failed first, in
// the schema's order, so the checks here run in that order and stop at the first failure.
package input

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

const jsSpace = `\t\n\v\f\r \x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`

var (
	jsonType = regexp.MustCompile(`(?i)^application/([a-z.-]+\+)?json(;[` + jsSpace + `]*[a-zA-Z0-9-]+=([^;]+))*$`)
	// UUID is the schema library's uuid(): versions 1-8 and the nil and max ids.
	UUID = regexp.MustCompile(`^(?:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}|00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff)$`)
)

// ErrNoBody is a request with neither a content type nor a body. The other engine skips its checks then and fails on the
// missing value with a 500; so does this one.
var ErrNoBody = errors.New("the request has no body")

// Invalid is the admin API's answer to a value that fails its schema.
func Invalid(param string) error {
	return &httpx.Error{Status: http.StatusBadRequest, Code: "VALIDATION_ERROR", Message: "invalid request", Param: param}
}

// Raw reads a JSON body.
func Raw(r *http.Request) (json.RawMessage, error) {
	contentType, _ := auth.Header(r, "Content-Type")
	unsupported := httpx.NewError(http.StatusUnsupportedMediaType, "BAD_REQUEST", "bad request")
	if contentType != "" && !jsonType.MatchString(contentType) {
		return nil, unsupported
	}
	raw := []byte{}
	if r.Body != nil {
		var err error
		if raw, err = io.ReadAll(r.Body); err != nil {
			return nil, err
		}
	}
	if contentType == "" {
		if len(raw) > 0 {
			return nil, unsupported
		}
		return nil, ErrNoBody
	}
	raw = bytes.TrimPrefix(raw, []byte("\xEF\xBB\xBF"))
	if !json.Valid(raw) {
		return nil, httpx.NewError(http.StatusBadRequest, "INVALID_JSON", "request body is not valid JSON")
	}
	return raw, nil
}

// Object is one JSON object of a body. Its first failed field is kept; later checks do nothing.
type Object struct {
	fields map[string]json.RawMessage
	at     string
	failed *string
}

// Body reads the request body as an object.
func Body(r *http.Request) (*Object, error) {
	raw, err := Raw(r)
	if err != nil {
		return nil, err
	}
	o := &Object{failed: new(string)}
	if json.Unmarshal(raw, &o.fields) != nil || o.fields == nil {
		return nil, Invalid("")
	}
	return o, nil
}

func (o *Object) fail(name string) {
	if *o.failed == "" {
		*o.failed = o.at + name
	}
}

// Err is the first failure.
func (o *Object) Err() error {
	if *o.failed == "" {
		return nil
	}
	return Invalid(*o.failed)
}

// Text returns nil for an absent field. Bounds are UTF-16 lengths; hi 0 is unbounded.
func (o *Object) Text(name string, required bool, lo, hi int, shape *regexp.Regexp) *string {
	raw, ok := o.fields[name]
	if !ok {
		if required {
			o.fail(name)
		}
		return nil
	}
	var s *string
	if json.Unmarshal(raw, &s) != nil || s == nil || jsnum.Len(*s) < lo || hi > 0 && jsnum.Len(*s) > hi || shape != nil && !shape.MatchString(*s) {
		o.fail(name)
		return nil
	}
	return s
}

// Integer returns nil for an absent field.
func (o *Object) Integer(name string, required bool, atLeast int64) *int64 {
	raw, ok := o.fields[name]
	if !ok {
		if required {
			o.fail(name)
		}
		return nil
	}
	var f *float64
	if json.Unmarshal(raw, &f) == nil && f != nil {
		if n, ok := jsnum.SafeInteger(*f); ok && n >= atLeast {
			return &n
		}
	}
	o.fail(name)
	return nil
}

// Flag returns nil for an absent field.
func (o *Object) Flag(name string) *bool {
	raw, ok := o.fields[name]
	if !ok {
		return nil
	}
	var b *bool
	if json.Unmarshal(raw, &b) != nil || b == nil {
		o.fail(name)
	}
	return b
}

// List calls each for the objects of an array. present is false for an absent field.
func (o *Object) List(name string, required bool, atLeast int, each func(*Object)) (present bool) {
	raw, ok := o.fields[name]
	if !ok {
		if required {
			o.fail(name)
		}
		return false
	}
	var rows []json.RawMessage
	if json.Unmarshal(raw, &rows) != nil || rows == nil {
		o.fail(name)
		return false
	}
	if len(rows) < atLeast {
		o.fail(name)
	}
	for i, r := range rows {
		item := &Object{at: o.at + name + "." + strconv.Itoa(i), failed: o.failed}
		if json.Unmarshal(r, &item.fields) != nil || item.fields == nil {
			item.fail("")
			continue
		}
		item.at += "."
		each(item)
	}
	return true
}

// Query checks an integer query parameter. An absent one is def; hi 0 is unbounded.
func Query(q url.Values, name string, def, lo, hi int64) (int64, error) {
	if !q.Has(name) {
		return def, nil
	}
	v, ok := jsnum.Number(q.Get(name))
	n, whole := jsnum.SafeInteger(v)
	if !ok || !whole || n < lo || hi > 0 && n > hi {
		return 0, Invalid(name)
	}
	return n, nil
}
