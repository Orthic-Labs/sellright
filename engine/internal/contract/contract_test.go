package contract

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

const small = `{"paths": {
	"/v1/things/{id}": {"parameters": [], "get": {"responses": {"200": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/Thing"}}}}}}},
	"/v1/things/new": {"get": {"responses": {"200": {"description": "no body"}}}}},
	"components": {"schemas": {
		"Thing": {"type": "object", "required": ["id", "size"], "properties": {"id": {"type": "string"}, "size": {"type": "integer"}, "kind": {"type": "string", "enum": ["a", "b"]},
			"note": {"type": "string", "nullable": true}, "tags": {"type": "array", "items": {"type": "string"}}, "more": {"type": "object", "additionalProperties": {"type": "number"}},
			"either": {"anyOf": [{"type": "string"}, {"type": "boolean"}]}, "both": {"allOf": [{"$ref": "#/components/schemas/Named"}]}, "any": {}}},
		"Named": {"type": "object", "required": ["name"], "properties": {"name": {"type": "string"}}}}}}`

func TestDifferences(t *testing.T) {
	c, err := Parse([]byte(small))
	if err != nil {
		t.Fatal(err)
	}
	asJSON := http.Header{"Content-Type": {"application/json"}}
	for body, want := range map[string]string{
		`{"id":"x","size":1}`: "",
		`{"id":"x","size":1,"kind":"a","note":null,"tags":["t"],"more":{"x":1.5},"either":true,"both":{"name":"n"},"any":[1]}`: "",
		`{"id":"x"}`:                               ".size is missing",
		`{"id":null,"size":1.5}`:                   ".id is null|.size is not of type integer",
		`{"id":"x","size":1,"kind":"c"}`:           ".kind is c, which is not a value described",
		`{"id":"x","size":1,"extra":1}`:            ".extra is not described",
		`{"id":"x","size":1,"tags":["t",2,3]}`:     ".tags[] is not of type string",
		`{"id":"x","size":1,"more":{"x":"y"}}`:     ".more.* is not of type number",
		`{"id":"x","size":1,"either":3}`:           ".either is none of the kinds described",
		`{"id":"x","size":1,"both":{"name":null}}`: ".both.name is null",
		`[]`: "is not of type object",
	} {
		var expect []string
		for _, w := range strings.Split(want, "|") {
			if w != "" {
				expect = append(expect, "GET /v1/things/{id} 200: "+w)
			}
		}
		if got := c.Differences("GET", "/v1/things/7", 200, asJSON, []byte(body)); !slices.Equal(got, expect) {
			t.Errorf("%s\n got %q\nwant %q", body, got, expect)
		}
	}
	for name, got := range map[string][]string{
		"a status": c.Differences("GET", "/v1/things/7", 201, asJSON, []byte(`{}`)),
		"a body":   c.Differences("GET", "/v1/things/new", 200, asJSON, []byte(`{}`)),
	} {
		if len(got) != 1 {
			t.Errorf("%s that is not described: %q", name, got)
		}
	}
	for name, got := range map[string][]string{
		"an error":     c.Differences("GET", "/v1/things/7", 404, asJSON, []byte(`{}`)),
		"another path": c.Differences("GET", "/v1/none", 200, asJSON, []byte(`{}`)),
		"a file":       c.Differences("GET", "/v1/things/7", 200, http.Header{"Content-Type": {"text/csv"}}, []byte(`a,b`)),
	} {
		if got != nil {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// The real contract, with an answer no engine gives.
func TestCheckedReplacesAWrongAnswer(t *testing.T) {
	h := Checked(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"wrong":1}`)
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/admin/preferences/x", nil))
	if w.Code != 599 || !strings.Contains(w.Body.String(), "GET /v1/admin/preferences/{key} 200: .wrong is not described") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}
