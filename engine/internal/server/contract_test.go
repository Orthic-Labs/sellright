package server

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// The contract and the route table are two files that must name the same routes: a route left out of the contract is missing
// from every generated client, and one only the contract has answers 404.
func TestContractNamesTheDocumentedRoutes(t *testing.T) {
	raw, err := contract()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var table []Route
	if err := json.Unmarshal(routesJSON, &table); err != nil {
		t.Fatal(err)
	}
	methods := []string{"get", "post", "put", "patch", "delete"}
	documented := map[string]bool{}
	for path, item := range doc.Paths {
		for key := range item {
			if slices.Contains(methods, key) {
				documented[strings.ToUpper(key)+" "+path] = true
			}
		}
	}
	marked := 0
	for _, r := range table {
		if !r.OpenAPI {
			continue
		}
		marked++
		if name := r.Method + " " + colonParam.ReplaceAllString(r.Path, "{$1}"); !documented[name] {
			t.Errorf("%s is marked as documented, and openapi.json does not have it", name)
		}
		delete(documented, r.Method+" "+colonParam.ReplaceAllString(r.Path, "{$1}"))
	}
	for name := range documented {
		t.Errorf("openapi.json has %s, and the route table does not mark it", name)
	}
	if marked == 0 {
		t.Fatal("the route table marks no route")
	}
}
