package money

import (
	"bufio"
	"encoding/json"
	"os"
	"sync"
	"sync/atomic"
	"testing"
)

// eachRow runs check on every line of a corpus the TypeScript functions produced. env names a larger generated file.
// check returns what differs, or "".
func eachRow(t *testing.T, sample, env string, need []string, check func(corpusRow) string) {
	t.Helper()
	path := os.Getenv(env)
	if path == "" {
		path = "testdata/" + sample
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<26)
	n, bad := map[string]int{}, 0
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for sc.Scan() {
		var r corpusRow
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		n[r.Kind]++
		if r.Error != "" {
			n[r.Kind+" errors"]++
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			if msg := check(r); msg != "" {
				mu.Lock()
				defer mu.Unlock()
				if bad++; bad <= 8 {
					in := string(r.In)
					t.Errorf("%s: %s\n in: %s", r.Kind, msg, in[:min(len(in), 6000)])
				}
			}
		})
	}
	wg.Wait()
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	for _, k := range need {
		if n[k] == 0 {
			t.Errorf("the corpus holds no %s case", k)
		}
	}
	t.Logf("%v, %d mismatches", n, bad)
}

func sameResult(r corpusRow, got string, err error) string {
	if r.Error != "" || err != nil {
		if errText(err) != r.Error {
			return "error: got " + errText(err) + ", want " + r.Error
		}
		return ""
	}
	if want := string(r.Out); got != want {
		return "result\n got: " + got + "\nwant: " + want
	}
	return ""
}

// Sample: scripts/oracle/snapshot.vec.ts, FUZZ_SEED=1 FUZZ_N=380 FUZZ_FULL=0. By default the generator also takes one
// snapshot in twenty and replaces every field with every wrong value.
func TestSnapshotCorpus(t *testing.T) {
	var unusual atomic.Int64
	defer func() { t.Logf("%d rehashed snapshots hold a field type only TypeScript carries", unusual.Load()) }()
	eachRow(t, "snapshot.jsonl", "ENGINE_SNAPSHOT_CORPUS", []string{"build", "genuine", "read", "read errors", "build errors"}, func(r corpusRow) string {
		if r.Kind == "build" {
			var in struct {
				Input  StackInput
				Result StackTotals
				IDs    map[string]string
			}
			if err := json.Unmarshal(r.In, &in); err != nil {
				return err.Error()
			}
			s, err := BuildOrderPricingSnapshot(in.Input, &in.Result, in.IDs)
			if err != nil || r.Error != "" {
				return sameResult(r, "", err)
			}
			want, _ := parseValue(r.Out)
			r.Out = json.RawMessage(serial(want)) // the build order of keys follows the caller's objects in TypeScript
			return sameResult(r, serial(s.value), nil)
		}
		var in struct {
			Raw     json.RawMessage
			Context struct {
				Currency   string
				OrderLines []LineQuantity
				Mode       string
				Totals     *MoneyTotals
			}
		}
		if err := json.Unmarshal(r.In, &in); err != nil {
			return err.Error()
		}
		s, err := ReadOrderPricingSnapshot(in.Raw, SnapshotContext(in.Context))
		if err != nil || r.Error != "" {
			if err == errUnusualSnapshot && r.Error == "" {
				unusual.Add(1)
				return "" // TypeScript returns the value unread; the typed view cannot hold it and refuses
			}
			return sameResult(r, "", err)
		}
		if s == nil {
			if string(in.Raw) != "null" {
				return "read as no snapshot"
			}
			return ""
		}
		got, _ := json.Marshal(string(s.JSON))
		if string(r.Out) == `"same"` {
			raw, _ := parseValue(in.Raw)
			r.Out = json.RawMessage(plainJSON(raw))
			return sameResult(r, string(s.JSON), nil)
		}
		var want string
		_ = json.Unmarshal(r.Out, &want)
		r.Out, _ = json.Marshal(want)
		return sameResult(r, string(got), nil)
	})
}
