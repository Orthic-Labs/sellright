package shipping

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

type corpusRow struct {
	Kind  string
	In    json.RawMessage
	Out   any
	Error string
}

type cart struct {
	Country                   *string
	Subtotal                  int64
	DiscountedSubtotalWithTax *int64
}

func (c cart) context() Context {
	out := Context{Subtotal: c.Subtotal, DiscountedSubtotalWithTax: c.DiscountedSubtotalWithTax}
	if c.Country != nil {
		out.Country = *c.Country
	}
	return out
}

// The corpus is produced by the TypeScript functions: scripts/oracle/shipping.vec.ts, seed 3 for the sample.
func eachRow(t *testing.T, run func(corpusRow) (any, error)) map[string]int {
	path := os.Getenv("ENGINE_SHIPPING_CORPUS")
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
		got, err := run(r)
		if err == errSkip {
			continue
		}
		n[r.Kind]++
		if r.Error != "" {
			n[r.Kind+" errors"]++
			if errors.Is(err, ErrMalformed) { // JavaScript fails calling a string method on another type
				continue
			}
		} else if err == nil {
			raw, _ := json.Marshal(got)
			var plain any
			_ = json.Unmarshal(raw, &plain)
			if reflect.DeepEqual(plain, r.Out) {
				continue
			}
		}
		if bad++; bad <= 10 {
			t.Errorf("%s\n in: %.1500s\n got: %+v, %v\nwant: %v, %s", r.Kind, r.In, got, err, r.Out, r.Error)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	t.Logf("%v, %d mismatches", n, bad)
	return n
}

var errSkip = errors.New("another test's row")

func parse(t *testing.T, r corpusRow, v any) {
	if err := json.Unmarshal(r.In, v); err != nil {
		t.Fatalf("%v in %s", err, r.In)
	}
}

func TestCalculatorCorpus(t *testing.T) {
	n := eachRow(t, func(r corpusRow) (any, error) {
		switch r.Kind {
		case "evaluate":
			var in struct {
				Calculator json.RawMessage
				Ctx        cart
			}
			parse(t, r, &in)
			ok, err := Eligible(in.Calculator, in.Ctx.context())
			if err != nil {
				return nil, err
			}
			rate, err := Rate(in.Calculator)
			if err != nil {
				return map[string]any{"eligible": ok, "rate": "not finite"}, nil
			}
			return map[string]any{"eligible": ok, "rate": rate}, nil
		case "threshold":
			var in struct {
				Calculators []json.RawMessage
				Ctx         cart
			}
			parse(t, r, &in)
			tier, err := FreeShippingThreshold(in.Calculators, in.Ctx.context())
			if tier == nil {
				return nil, err
			}
			return tier, err
		case "reason":
			var reason string
			parse(t, r, &reason)
			return (&UnavailableError{reason}).Error(), nil
		}
		return nil, errSkip
	})
	for _, k := range []string{"evaluate", "threshold", "evaluate errors", "threshold errors", "reason"} {
		if n[k] == 0 {
			t.Errorf("the corpus holds no %s case", k)
		}
	}
}

// Both engines list the same rows for the same stored methods, and no store sees another's.
func TestEnabledMethodsCorpus(t *testing.T) {
	owner, db := testdb.Owner(t), testdb.Open(t, "2")
	if _, err := owner.Exec(t.Context(), "TRUNCATE store CASCADE"); err != nil {
		t.Fatal(err)
	}
	n := eachRow(t, func(r corpusRow) (any, error) {
		if r.Kind != "methods" {
			return nil, errSkip
		}
		var in struct {
			Stores []string
			Seed   [][]string
		}
		parse(t, r, &in)
		for _, statements := range in.Seed {
			for _, q := range statements {
				if _, err := owner.Exec(t.Context(), q); err != nil {
					t.Fatal(err)
				}
			}
		}
		var out [][]Method
		for _, store := range append(in.Stores, "00000000-0000-4000-8000-000000000000") {
			err := db.WithStore(t.Context(), store, func(ctx context.Context, tx *tenancy.Tx) error {
				methods, err := EnabledMethods(ctx, tx)
				slices.SortFunc(methods, func(a, b Method) int { return strings.Compare(a.ID, b.ID) })
				out = append(out, methods)
				return err
			})
			if err != nil {
				return nil, err
			}
		}
		return out, nil
	})
	if n["methods"] == 0 {
		t.Error("the corpus holds no stored method")
	}
}

func TestChoose(t *testing.T) {
	methods := []Method{{Code: "ground", Calculator: json.RawMessage(`{"flat":500}`)}, {Code: "broken", Calculator: json.RawMessage(`{"flat":"x"}`)}}
	for _, c := range []struct {
		methods []Method
		code    string
		rate    int64
		err     string
	}{
		{methods, "ground", 500, ""},
		{methods, "GROUND", 0, "shipping unavailable: method_not_found"},
		{nil, "ground", 0, "shipping unavailable: method_not_found"},
		{methods, "", 0, "shipping unavailable: method_required"},
		{nil, "", 0, "shipping unavailable: not_configured"},
		{methods, "broken", 0, ErrMalformed.Error()},
	} {
		m, rate, err := Choose(c.methods, c.code)
		if got := ""; err != nil {
			got = err.Error()
			if got != c.err || m != nil {
				t.Errorf("%q: got %v, want %q", c.code, err, c.err)
			}
		} else if c.err != "" || rate != c.rate || m.Code != c.code {
			t.Errorf("%q: got %v at %d", c.code, m, rate)
		}
	}
}
