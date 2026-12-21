package legal

import (
	"bufio"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

type corpusRow struct {
	Kind  string
	In    json.RawMessage
	Out   any
	Error string
}

// The corpus is produced by the TypeScript functions: scripts/oracle/legal.vec.ts, seed 3 for the sample.
func TestMatchesTypeScriptCorpus(t *testing.T) {
	path := os.Getenv("ENGINE_LEGAL_CORPUS")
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
	n, bad, wrongType := map[string]int{}, 0, 0
	for sc.Scan() {
		var r corpusRow
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		n[r.Kind]++
		got, err := runRow(t, r)
		switch {
		case r.Error != "":
			n[r.Kind+" refused"]++
			if err != nil && err.Error() == r.Error {
				continue
			}
			if err != nil && strings.HasSuffix(r.Error, "is not iterable (cannot read property Symbol(Symbol.iterator))") {
				wrongType++ // appendices of the wrong type: both refuse
				continue
			}
		case err == nil:
			raw, _ := json.Marshal(got)
			var plain any
			_ = json.Unmarshal(raw, &plain)
			if reflect.DeepEqual(plain, r.Out) {
				continue
			}
		}
		if bad++; bad <= 10 {
			t.Errorf("%s\n in: %.2500s\n got: %+v, %v\nwant: %v, %s", r.Kind, r.In, got, err, r.Out, r.Error)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"manifest", "manifest refused", "receipt", "receipt refused"} {
		if n[k] == 0 {
			t.Errorf("the corpus holds no %s case", k)
		}
	}
	t.Logf("%v, %d mismatches, %d wrong-type refusals worded differently", n, bad, wrongType)
}

func runRow(t *testing.T, r corpusRow) (any, error) {
	parse := func(v any) {
		if err := json.Unmarshal(r.In, v); err != nil {
			t.Fatalf("%v in %s", err, r.In)
		}
	}
	if r.Kind == "manifest" {
		var in struct {
			Config json.RawMessage
			AppKey string
		}
		parse(&in)
		m, err := ManifestForApp(in.Config, in.AppKey)
		if m == nil {
			return nil, err
		}
		roles := []string{}
		for _, d := range m.Documents {
			roles = append(roles, d.Role)
		}
		return map[string]any{"suite": m.Suite, "appKey": m.AppKey, "acceptanceVersion": m.AcceptanceVersion, "roles": roles}, err
	}
	var in struct {
		Manifest Manifest
		Claim    any
		At       time.Time
	}
	parse(&in)
	receipt, err := ReceiptForOrder(&in.Manifest, in.Claim, in.At)
	if receipt == nil {
		return nil, err
	}
	return receipt, err
}
