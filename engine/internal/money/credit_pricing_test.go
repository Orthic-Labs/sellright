package money

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

type creditCall struct {
	op    string
	input *jsObject
}

// run is the operation as the TypeScript corpus called it, on unconverted input.
func (c creditCall) run(input *jsObject) (out string, err error) {
	defer catchMalformed(&err)
	switch c.op {
	case "read":
		v := readPricingGraph(input.get("raw"), input.get("context").(*jsObject), nil)
		if v == nil {
			return "null", nil
		}
		return plainJSON(v), nil
	case "build":
		return plainJSON(buildPricing(input, false, nil)), nil
	case "targets":
		options, _ := input.get("options").(*jsObject)
		if options == nil {
			options = newObject()
		}
		return plainJSON(fundingTargets(input.get("ordinary"), input.get("indexes"), input.get("basis"), input.get("producer"), options)), nil
	case "shipping":
		return plainJSON(sourceShipping(input.get("predecessor").(*jsObject), input.get("evidence"), each(orElse(input.get("sources"), list()), "sources"), input.get("orderContext")).value()), nil
	}
	return "", errors.New("unknown operation " + c.op)
}

// change replaces or removes the field at path in a copy of root.
func change(root *jsObject, path []any, value any, remove bool) *jsObject {
	c := clone(root).(*jsObject)
	var at any = c
	for _, k := range path[:len(path)-1] {
		at = get(at, text(k))
	}
	last := path[len(path)-1]
	switch o := at.(type) {
	case *jsArray:
		i := intOf(last)
		if remove {
			o.items = slices.Delete(o.items, i, i+1)
		} else {
			o.items[i] = value
		}
	case *jsObject:
		if remove {
			delete(o.fields, text(last))
			o.names = slices.DeleteFunc(o.names, func(k string) bool { return k == last })
		} else {
			o.set(text(last), value)
		}
	}
	return c
}

func isTypeError(s string) bool {
	return strings.HasPrefix(s, "Cannot ") || strings.HasSuffix(s, " is not a function") || strings.Contains(s, " is not iterable") || strings.HasPrefix(s, "Invalid array length")
}

// Sample: scripts/oracle/credit-pricing.vec.ts, FUZZ_SEED=6 FUZZ_N=110 FUZZ_MUTATIONS=4
// FUZZ_FORGERIES=1. A base row is a real call, or a forgery whose hashes were made right again.
func TestCreditPricingCorpus(t *testing.T) {
	path := os.Getenv("ENGINE_CREDIT_CORPUS")
	if path == "" {
		path = "testdata/credit-pricing.jsonl"
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<26)
	bases := map[int]creditCall{}
	n, bad, typeErrors := map[string]int{}, map[string]int{}, 0
	for sc.Scan() {
		v, err := parseValue(sc.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		row := v.(*jsObject)
		kind, in := row.get("kind").(string), row.get("in").(*jsObject)
		if kind == "base" {
			id := intOf(in.get("id"))
			delete(bases, id-1) // a base is used only until the next one
			bases[id] = creditCall{in.get("op").(string), in.get("input").(*jsObject)}
			continue
		}
		if where := plainJSON(in.get("path")); slices.Contains([]string{`["context"]`, `["context","orderLines"]`, `["sources"]`, `["options"]`, `["pricingSources"]`}, where) {
			continue // the typed functions cannot pass a value of another type here
		}
		n[kind]++
		c := bases[intOf(in.get("base"))]
		input, changed := clone(c.input).(*jsObject), in.has("path")
		if changed {
			input = change(c.input, in.get("path").(*jsArray).items, in.get("value"), !in.has("value"))
		}
		got, gotErr := c.run(input)
		want := row.get("error")
		where := plainJSON(in.get("path")) + " = " + plainJSON(in.get("value"))
		var msg string
		switch {
		case isUndefined(want) && gotErr != nil:
			msg = "refused: " + gotErr.Error()
		case isUndefined(want) && changed:
			if sha(got) != row.get("out") {
				msg = "result differs: " + got[:min(len(got), 1500)]
			}
		case isUndefined(want):
			if w := plainJSON(row.get("out")); got != w {
				msg = "result differs\n got: " + got + "\nwant: " + w
			}
		default:
			n[kind+" errors"]++
			var coded *StackError
			code := any(undefinedValue{})
			if errors.As(gotErr, &coded) {
				code = coded.Code
			}
			switch {
			case gotErr == nil:
				msg = "accepted, want " + text(want)
			case gotErr.Error() == want && code == row.get("code"):
			case isTypeError(text(want)):
				typeErrors++ // both refuse a value of the wrong type; V8's wording names its own expressions
				if isTypeError(gotErr.Error()) || gotErr == errMalformedPricing {
					continue
				}
				msg = "got " + gotErr.Error() + ", want " + text(want)
			default:
				msg = "got " + gotErr.Error() + ", want " + text(want)
			}
		}
		if msg != "" {
			if bad[kind]++; bad[kind] <= 8 {
				t.Errorf("%s at %s: %s", kind, where, msg)
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"read", "build", "targets", "shipping", "read errors", "build errors", "targets errors", "shipping errors"} {
		if n[k] == 0 {
			t.Errorf("the corpus holds no %s case", k)
		}
	}
	t.Logf("%v, mismatches %v, %d wrong-type refusals worded differently", n, bad, typeErrors)
}

// The typed functions convert to the same values the corpus proves.
func TestCreditPricingTypedCalls(t *testing.T) {
	f, err := os.Open("testdata/credit-pricing.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<26)
	n := map[string]int{}
	type context struct {
		Currency       string
		OrderLines     []LineQuantity
		Mode           string
		Totals         *MoneyTotals
		CreditEvidence *CreditEvidence
		PricingSources []PricingSource
	}
	view := func(raw json.RawMessage) *CurrentOrderPricing {
		if len(raw) == 0 {
			return nil
		}
		v, err := viewOf(toValue(raw).(*jsObject))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for sc.Scan() {
		var row struct {
			Kind string
			In   struct {
				Op     string
				Forged bool
				Input  json.RawMessage
			}
		}
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		if row.Kind != "base" || row.In.Forged {
			continue
		}
		want, wantErr := creditCall{op: row.In.Op}.run(toValue(row.In.Input).(*jsObject))
		var got any
		var gotErr error
		parse := func(v any) {
			if err := json.Unmarshal(row.In.Input, v); err != nil {
				t.Fatal(err)
			}
		}
		switch row.In.Op {
		case "read":
			var in struct {
				Raw     json.RawMessage
				Context context
			}
			parse(&in)
			c := in.Context
			v, err := ReadCurrentOrderPricingSnapshot(in.Raw, CurrentPricingContext{SnapshotContext{c.Currency, c.OrderLines, c.Mode, c.Totals}, c.CreditEvidence, c.PricingSources})
			if gotErr = err; v != nil {
				got = v.JSON
			}
		case "build":
			var in struct {
				Origin, Ordinary, Predecessor, SourceCustody json.RawMessage
				CouponCodes                                  []string
				Evidence                                     CreditEvidence
				OriginalUnitIndexes                          map[string][]*int64
				OrdinaryUnitFacts                            map[string]OrdinaryUnitFact
				UnitIDs                                      map[string][]string
				Lineage                                      CreditLineage
				PricingSources                               []PricingSource
			}
			parse(&in)
			got, gotErr = BuildCurrentCreditPricingSnapshot(BuildCreditPricingInput{in.Origin, in.Ordinary, in.CouponCodes, in.Evidence, in.OriginalUnitIndexes, in.OrdinaryUnitFacts, in.UnitIDs, view(in.Predecessor), in.Lineage, in.SourceCustody, in.PricingSources})
		case "targets":
			var in struct {
				Ordinary json.RawMessage
				Indexes  map[string][]*int64
				Basis    string
				Producer map[string]OrdinaryUnitFact
				Options  struct {
					ConsumedPositions, LiveDetachedAllocation map[string][]int64
					SourceCustody                             json.RawMessage
					ConsumedUnitIDs                           []string
				}
			}
			parse(&in)
			got, gotErr = CurrentCreditFundingTargets(FundingTargetsInput{in.Ordinary, in.Indexes, in.Basis, in.Producer, in.Options.ConsumedPositions, in.Options.SourceCustody, in.Options.LiveDetachedAllocation, in.Options.ConsumedUnitIDs})
		case "shipping":
			var in struct {
				Predecessor  json.RawMessage
				Evidence     *CreditEvidence
				Sources      []PricingSource
				OrderContext *ShippingOrderContext
			}
			parse(&in)
			got, gotErr = CurrentShippingSourceFacts(view(in.Predecessor), in.Evidence, in.Sources, in.OrderContext)
		}
		n[row.In.Op]++
		if errText(gotErr) != errText(wantErr) {
			t.Errorf("%s: got %v, want %v", row.In.Op, gotErr, wantErr)
			continue
		}
		if wantErr == nil {
			w, _ := parseValue([]byte(want))
			if g := serial(toValue(got)); g != serial(w) {
				t.Errorf("%s\n got: %s\nwant: %s", row.In.Op, g, serial(w))
			}
		}
	}
	for _, op := range []string{"read", "build", "targets", "shipping"} {
		if n[op] == 0 {
			t.Errorf("no %s case", op)
		}
	}
	t.Log(n)
}
