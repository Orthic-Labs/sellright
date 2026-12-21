package checkoutrules

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

type corpusRow struct {
	Kind string
	In   json.RawMessage
	Out  json.RawMessage
}

func jsonText(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	var plain any
	_ = json.Unmarshal(raw, &plain)
	raw, _ = json.Marshal(plain) // sorted keys
	return string(raw)
}

// The corpus is produced by the TypeScript functions: scripts/oracle/checkout-rules.vec.ts, seed 3 for the sample.
func TestMatchesTypeScriptCorpus(t *testing.T) {
	path := os.Getenv("ENGINE_CHECKOUT_RULES_CORPUS")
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
	n, bad, halves := map[string]int{}, 0, 0
	for sc.Scan() {
		var r corpusRow
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		n[r.Kind]++
		if strings.Contains(string(r.Out), `\ud83d"`) {
			halves++ // TypeScript cut a surrogate pair in two; Go drops the whole character
			r.Out = json.RawMessage(strings.ReplaceAll(string(r.Out), `\ud83d"`, `"`))
		}
		got := runRow(t, r)
		if want := jsonText(r.Out); jsonText(got) != want {
			if bad++; bad <= 10 {
				t.Errorf("%s\n in: %.1500s\n got: %.1500s\nwant: %.1500s", r.Kind, r.In, jsonText(got), want)
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"country", "fields", "check", "single", "policy", "attribution", "attributionIn", "stored", "match", "trackingIn", "email"} {
		if n[k] == 0 {
			t.Errorf("the corpus holds no %s case", k)
		}
	}
	t.Logf("%v, %d mismatches, %d halved characters", n, bad, halves)
}

func parse[T any](t *testing.T, raw json.RawMessage) (v T) {
	t.Helper()
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("%v in %s", err, raw)
	}
	return v
}

func pairs(e FieldErrors) [][2]string {
	out := [][2]string{}
	for _, f := range e {
		out = append(out, [2]string{f.Field, f.Message})
	}
	return out
}

func runRow(t *testing.T, r corpusRow) any {
	switch r.Kind {
	case "country":
		c := parse[string](t, r.In)
		return []any{PostcodeRequired(c), RegionRequired(c), PostcodeLabel(c), PostcodeNoun(c)}
	case "fields":
		in := parse[struct {
			A                    Address
			RequireName, Lenient bool
		}](t, r.In)
		return pairs(AddressFieldErrors(in.A, in.RequireName, in.Lenient))
	case "check":
		in := parse[struct{ Shipping, Billing Address }](t, r.In)
		errs := CheckAddresses(in.Shipping, in.Billing)
		if errs == nil {
			return nil
		}
		ordered, err := json.Marshal(errs)
		if err != nil {
			t.Fatal(err)
		}
		param, message := errs.First()
		return map[string]any{"errors": string(ordered), "first": map[string]string{"param": param, "message": message}}
	case "single":
		in := parse[struct {
			Country             string
			Region, Code, Phone any
			Required            bool
		}](t, r.In)
		return []string{Region(in.Region, in.Country, "State/Province", false), Postcode(in.Code, in.Country), Phone(in.Phone, in.Required), PersonName(in.Region, "N"), City(in.Region)}
	case "policy":
		in := parse[struct {
			Config json.RawMessage
			To     any
		}](t, r.In)
		to, _ := in.To.(string)
		return []any{PhoneRequiredOutside(in.Config), PhoneRequired(in.Config, to)}
	case "attribution":
		return NormalizeAttribution(parse[any](t, r.In))
	case "stored":
		return OrderAttribution(parse[any](t, r.In))
	case "attributionIn", "trackingIn":
		in := parse[struct {
			Raw  any
			Keys []string
		}](t, r.In)
		issues := ValidateAttribution(in.Raw, in.Keys)
		if r.Kind == "trackingIn" {
			issues = ValidateTracking(in.Raw, in.Keys)
		}
		if issues == nil {
			return []Issue{}
		}
		return issues
	case "match":
		in := parse[struct {
			Tracking any
			IP, UA   string
		}](t, r.In)
		return AdMatchFor(in.Tracking, in.IP, in.UA)
	case "email":
		return NormalizeEmail(parse[string](t, r.In))
	}
	t.Fatalf("unknown kind %q", r.Kind)
	return nil
}
