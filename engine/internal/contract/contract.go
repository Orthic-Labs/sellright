// Package contract compares the engine's answers with what openapi.json says about them (#647). Only tests import it.
package contract

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
)

type schema struct {
	Ref        string            `json:"$ref"`
	Type       string            `json:"type"`
	Nullable   bool              `json:"nullable"`
	Enum       []any             `json:"enum"`
	Properties map[string]schema `json:"properties"`
	Required   []string          `json:"required"`
	Additional json.RawMessage   `json:"additionalProperties"`
	Items      *schema           `json:"items"`
	AllOf      []schema          `json:"allOf"`
	AnyOf      []schema          `json:"anyOf"`
}

type operation struct {
	path      string
	pattern   *regexp.Regexp
	Responses map[string]struct {
		Content map[string]struct {
			Schema *schema `json:"schema"`
		} `json:"content"`
	} `json:"responses"`
}

// Contract is openapi.json, ready to compare answers with.
type Contract struct {
	operations map[string][]operation // by method
	schemas    map[string]schema
}

var parameter = regexp.MustCompile(`\\\{[^/]+?\\\}`)

// Parse reads an OpenAPI 3.0 document.
func Parse(raw []byte) (*Contract, error) {
	var doc struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]schema `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	c := &Contract{operations: map[string][]operation{}, schemas: doc.Components.Schemas}
	for path, item := range doc.Paths {
		for method, raw := range item {
			if !slices.Contains([]string{"get", "post", "put", "patch", "delete"}, method) {
				continue
			}
			op := operation{path: path, pattern: regexp.MustCompile("^" + parameter.ReplaceAllString(regexp.QuoteMeta(path), "[^/]+") + "$")}
			if err := json.Unmarshal(raw, &op); err != nil {
				return nil, fmt.Errorf("%s %s: %w", method, path, err)
			}
			c.operations[strings.ToUpper(method)] = append(c.operations[strings.ToUpper(method)], op)
		}
	}
	for _, ops := range c.operations { // a fixed path before one with a parameter in its place
		slices.SortFunc(ops, func(a, b operation) int {
			if n := strings.Count(a.path, "{") - strings.Count(b.path, "{"); n != 0 {
				return n
			}
			return strings.Compare(a.path, b.path)
		})
	}
	return c, nil
}

// Differences names what in a successful JSON answer is not as described. An undocumented route and an answer without a described body
// have none.
func (c *Contract) Differences(method, path string, status int, header http.Header, body []byte) []string {
	if status < 200 || status > 299 || !strings.HasPrefix(header.Get("Content-Type"), "application/json") {
		return nil
	}
	for _, op := range c.operations[method] {
		if !op.pattern.MatchString(path) {
			continue
		}
		where := method + " " + op.path + " " + strconv.Itoa(status)
		answer, ok := op.Responses[strconv.Itoa(status)]
		if !ok {
			return []string{where + ": this status is not described"}
		}
		s := answer.Content["application/json"].Schema
		if s == nil {
			return []string{where + ": it has a JSON body, and none is described"}
		}
		var v any
		if err := json.Unmarshal(body, &v); err != nil {
			return []string{where + ": " + err.Error()}
		}
		found := map[string]bool{}
		c.compare(*s, v, "", func(at, what string) { found[where+": "+strings.TrimPrefix(at+" ", " ")+what] = true })
		return slices.Sorted(maps.Keys(found))
	}
	return nil
}

func (c *Contract) compare(s schema, v any, at string, say func(at, what string)) {
	for s.Ref != "" {
		s = c.schemas[s.Ref[strings.LastIndex(s.Ref, "/")+1:]]
	}
	if v == nil {
		if !s.Nullable && (s.Type != "" || s.AllOf != nil || s.AnyOf != nil) {
			say(at, "is null")
		}
		return
	}
	for _, part := range s.AllOf {
		c.compare(part, v, at, say)
	}
	if s.AnyOf != nil && !slices.ContainsFunc(s.AnyOf, func(one schema) bool {
		fits := true
		c.compare(one, v, at, func(string, string) { fits = false })
		return fits
	}) {
		say(at, "is none of the kinds described")
	}
	kind := map[string]bool{}
	switch v := v.(type) {
	case string:
		kind["string"] = true
	case bool:
		kind["boolean"] = true
	case float64:
		kind["number"], kind["integer"] = true, v == float64(int64(v))
	case []any:
		kind["array"] = true
	case map[string]any:
		kind["object"] = true
	}
	if s.Type != "" && !kind[s.Type] {
		say(at, "is not of type "+s.Type)
		return
	}
	if s.Enum != nil && !slices.Contains(s.Enum, v) {
		say(at, fmt.Sprintf("is %v, which is not a value described", v))
	}
	switch v := v.(type) {
	case []any:
		if s.Items != nil {
			for _, one := range v {
				c.compare(*s.Items, one, at+"[]", say)
			}
		}
	case map[string]any:
		for _, name := range s.Required {
			if _, ok := v[name]; !ok {
				say(at+"."+name, "is missing")
			}
		}
		var rest *schema
		if len(s.Additional) > 0 && s.Additional[0] == '{' {
			rest = &schema{}
			if err := json.Unmarshal(s.Additional, rest); err != nil {
				say(at, err.Error())
			}
		}
		open := rest != nil || string(s.Additional) == "true" || len(s.Properties) == 0
		for name, one := range v {
			if p, ok := s.Properties[name]; ok {
				c.compare(p, one, at+"."+name, say)
			} else if rest != nil {
				c.compare(*rest, one, at+".*", say)
			} else if !open {
				say(at+"."+name, "is not described")
			}
		}
	}
}

var current = sync.OnceValues(func() (*Contract, error) {
	_, here, _, _ := runtime.Caller(0)
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(here), "..", "server", "openapi.json"))
	if err != nil {
		return nil, err
	}
	return Parse(raw)
})

// Checked passes every answer of a test's handler on, and answers 599 with the differences in place of one that is not as described: every
// test looks at the status or the body, so none can pass by it. except lists endings of differences that the test's own data causes.
func Checked(next http.Handler, except ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := current()
		if err != nil {
			panic(err)
		}
		method, path := r.Method, r.URL.Path
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		all := slices.DeleteFunc(c.Differences(method, path, rec.Code, rec.Header(), rec.Body.Bytes()), func(d string) bool {
			return slices.ContainsFunc(except, func(e string) bool { return strings.HasSuffix(d, e) })
		})
		if len(all) > 0 {
			http.Error(w, "not as openapi.json describes it:\n"+strings.Join(all, "\n"), 599)
			return
		}
		maps.Copy(w.Header(), rec.Header())
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	})
}
