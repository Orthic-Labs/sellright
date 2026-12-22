package reqin

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

// InvalidError is the 400 for a request that fails its schema.
type InvalidError struct{ issues []issue }

func (*InvalidError) Error() string { return "invalid request" }

// AdminError turns an InvalidError into the admin API's envelope, which names the first wrong field and shows no issue list.
func AdminError(err error) error {
	var invalid *InvalidError
	if !errors.As(err, &invalid) {
		return err
	}
	var param []string
	for _, p := range invalid.issues[0].path {
		switch x := p.(type) {
		case string:
			param = append(param, x)
		case int:
			param = append(param, strconv.Itoa(x))
		}
	}
	e := httpx.NewError(http.StatusBadRequest, "VALIDATION_ERROR", "invalid request")
	e.Param = strings.Join(param, ".")
	return e
}

// Answer writes an InvalidError and returns every other error for the server to map.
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

func check(v any, t Type) (*Object, error) {
	out, list := t.parse(v)
	if len(list) > 0 {
		return nil, &InvalidError{issues: list}
	}
	return out.(*Object), nil
}

// Param checks one path parameter and returns it decoded.
func Param(r *http.Request, name string, t Type) (string, error) {
	o := newObject()
	o.set(name, shopreq.Param(r, name))
	out, err := check(o, Shape(Field{name, t}))
	if err != nil {
		return "", err
	}
	return out.Text(name), nil
}

// Query checks the query string. A repeated name is a list.
func Query(r *http.Request, t Type) (*Object, error) {
	o := newObject()
	for part := range strings.SplitSeq(r.URL.RawQuery, "&") {
		for name, value := range shopreq.ReadQuery(&http.Request{URL: &url.URL{RawQuery: part}}) { // one name at most
			switch old := o.fields[name].(type) {
			case nil:
				o.set(name, value[0])
			case []any:
				o.set(name, append(old, value[0]))
			default:
				o.set(name, []any{old, value[0]})
			}
		}
	}
	return check(o, t)
}

var jsonType = regexp.MustCompile(`(?i)^application/([a-z.-]+\+)?json(;[` + jsval.SpaceClass + `]*[a-zA-Z0-9-]+=([^;]+))*$`)

// Body decodes a JSON request body and checks it. A request with neither a content type nor a body reads as an empty
// object, so that the issues name what is missing.
func Body(r *http.Request, t Type) (*Object, error) {
	v, err := readBody(r)
	if err != nil {
		return nil, err
	}
	return check(v, t)
}

func readBody(r *http.Request) (any, error) {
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
		return newObject(), nil
	}
	v, err := Decode(bytes.TrimPrefix(raw, []byte("\xEF\xBB\xBF")))
	if err != nil {
		return nil, httpx.NewError(http.StatusBadRequest, "INVALID_JSON", "request body is not valid JSON")
	}
	return v, nil
}

// Decode is JSON.parse: objects are *Object, numbers float64, and one out of range is an infinity.
func Decode(raw []byte) (any, error) {
	if !json.Valid(raw) {
		return nil, errors.New("invalid JSON")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return decodeValue(d)
}

func decodeValue(d *json.Decoder) (any, error) {
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t := t.(type) {
	case json.Number:
		n, _ := strconv.ParseFloat(string(t), 64)
		return n, nil
	case json.Delim:
		if t == '[' {
			out := []any{}
			for d.More() {
				v, err := decodeValue(d)
				if err != nil {
					return nil, err
				}
				out = append(out, v)
			}
			_, err = d.Token()
			return out, err
		}
		o := newObject()
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, err
			}
			v, err := decodeValue(d)
			if err != nil {
				return nil, err
			}
			o.set(k.(string), v)
		}
		_, err = d.Token()
		return o, err
	}
	return t, nil
}

// Parse checks a decoded value outside a request body.
func Parse(v any, t Type) (*Object, bool) {
	out, err := check(v, t)
	return out, err == nil
}

// jsKeyOrder puts array-index names first in ascending order, as JavaScript objects list them.
func jsKeyOrder(keys []string) []string {
	index := func(k string) (uint64, bool) {
		n, err := strconv.ParseUint(k, 10, 32)
		return n, err == nil && n < math.MaxUint32 && strconv.FormatUint(n, 10) == k
	}
	out := slices.Clone(keys)
	slices.SortStableFunc(out, func(a, b string) int {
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
	return out
}
