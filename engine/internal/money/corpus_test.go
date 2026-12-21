package money

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"
)

type corpusRow struct {
	Kind  string          `json:"kind"`
	In    json.RawMessage `json:"in"`
	Out   json.RawMessage `json:"out"`
	Error string          `json:"error"`
	Code  string          `json:"code"`
}

// The corpus is produced by the TypeScript pricing functions (testdata/README.md). Every amount, allocation, status,
// hash and error text must match. ENGINE_MONEY_CORPUS points at a larger generated file.
func TestMatchesTypeScriptCorpus(t *testing.T) {
	path := os.Getenv("ENGINE_MONEY_CORPUS")
	if path == "" {
		path = "testdata/corpus.jsonl"
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<24)
	n, bad := map[string]int{}, 0
	for sc.Scan() {
		var r corpusRow
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		n[r.Kind]++
		got, gotErr := runRow(t, r)
		if r.Error != "" || gotErr != nil {
			n["errors"]++
		}
		if msg := compareRow(r, got, gotErr); msg != "" {
			if bad++; bad <= 5 {
				t.Errorf("%s\n in: %s", msg, r.In)
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"stack", "totals", "conditions", "tax", "errors"} {
		if n[k] == 0 {
			t.Errorf("the corpus holds no %s case", k)
		}
	}
	t.Logf("%v, %d mismatches", n, bad)
}

func runRow(t *testing.T, r corpusRow) (any, error) {
	parse := func(v any) {
		if err := json.Unmarshal(r.In, v); err != nil {
			t.Fatalf("%v in %s", err, r.In)
		}
	}
	switch r.Kind {
	case "stack":
		var in StackInput
		parse(&in)
		return CalculatePromotionStack(in)
	case "totals":
		var in TotalsInput
		parse(&in)
		return CalculateOrderTotals(in), nil
	case "conditions":
		var in struct {
			Conditions json.RawMessage
			Ctx        CouponContext
		}
		parse(&in)
		return EvaluateConditions(in.Conditions, in.Ctx), nil
	case "tax":
		var in struct {
			Zones    []TaxZone
			Country  string
			Fallback int64
		}
		parse(&in)
		return ResolveTaxRate(in.Zones, in.Country, in.Fallback), nil
	}
	t.Fatalf("unknown kind %q", r.Kind)
	return nil, nil
}

func compareRow(r corpusRow, got any, gotErr error) string {
	if r.Error != "" || gotErr != nil {
		if gotErr == nil || gotErr.Error() != r.Error {
			return "error: got " + errText(gotErr) + ", want " + r.Error
		}
		var se *StackError
		if code := ""; errors.As(gotErr, &se) {
			code = se.Code
			if code != r.Code {
				return "error code: got " + code + ", want " + r.Code
			}
		} else if r.Code != "" {
			return "error code missing, want " + r.Code
		}
		return ""
	}
	raw, err := json.Marshal(got)
	if err != nil {
		return err.Error()
	}
	var a, b any
	if json.Unmarshal(raw, &a) != nil || json.Unmarshal(r.Out, &b) != nil {
		return "unreadable result"
	}
	if !reflect.DeepEqual(a, b) {
		return "result differs\n got: " + string(raw) + "\nwant: " + string(r.Out)
	}
	return ""
}

func errText(err error) string {
	if err == nil {
		return "none"
	}
	return err.Error()
}
