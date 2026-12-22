package fulfilment

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"reflect"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
)

// eachRow reads the corpus that scripts/oracle/fulfilment-rules.vec.ts made. RULES_CORPUS names a larger one.
func eachRow(t *testing.T, run func(fn string, in json.RawMessage) any) {
	path := "testdata/rules.jsonl.gz"
	if p := os.Getenv("RULES_CORPUS"); p != "" {
		path = p
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	n, bad := 0, 0
	lines := bufio.NewReader(z)
	for {
		b, err := lines.ReadBytes('\n')
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		var row struct {
			Fn      string
			In, Out json.RawMessage
		}
		if err := json.Unmarshal(b, &row); err != nil {
			t.Fatal(err)
		}
		n++
		got, err := json.Marshal(run(row.Fn, row.In))
		if err != nil {
			t.Fatal(err)
		}
		var g, w any
		if json.Unmarshal(got, &g) != nil || json.Unmarshal(row.Out, &w) != nil || !reflect.DeepEqual(g, w) {
			if bad++; bad <= 10 {
				t.Errorf("%s %s\n got %s\nwant %s", row.Fn, row.In, got, row.Out)
			}
		}
	}
	t.Logf("%d rows, %d mismatches", n, bad)
	if n < 1000 {
		t.Fatal("the corpus is too small")
	}
}

func decode[T any](t *testing.T, in json.RawMessage) (v T) {
	if err := json.Unmarshal(in, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestRulesMatchTypeScript(t *testing.T) {
	type tracked struct {
		Code     string  `json:"code"`
		Tracking string  `json:"tracking"`
		Carrier  *string `json:"carrier,omitempty"`
	}
	eachRow(t, func(fn string, in json.RawMessage) any {
		switch fn {
		case "file":
			rows, info := parseTrackingFile(decode[string](t, in))
			out := []tracked{}
			for _, r := range rows {
				out = append(out, tracked(r))
			}
			return map[string]any{"rows": out, "info": info}
		case "code":
			return normalCode(decode[string](t, in))
		case "carrier":
			q := decode[tracked](t, in)
			c, source := resolveCarrier(q.Tracking, q.Carrier)
			return map[string]any{"tracking": normalTracking(q.Tracking), "carrier": c, "source": source}
		case "suggest":
			q := decode[struct {
				Code  string
				Known []string
			}](t, in)
			if s := suggestCode(q.Code, q.Known); s != "" {
				return s
			}
			return nil
		case "judge":
			q := decode[struct {
				Tracking string
				Facts    struct {
					State   string
					Deleted bool
					Lines   []struct {
						SKU                                  string
						Quantity, FulfilledQty, CancelledQty int64
					}
					Fulfillments []struct {
						State        string
						TrackingCode *string
					}
				}
			}](t, in)
			lines, shipments := []line{}, []past{}
			for _, l := range q.Facts.Lines {
				lines = append(lines, line{sku: l.SKU, name: "N", quantity: l.Quantity, fulfilled: l.FulfilledQty, cancelled: l.CancelledQty})
			}
			for _, f := range q.Facts.Fulfillments {
				shipments = append(shipments, past{state: f.State, tracking: f.TrackingCode})
			}
			v, message, items := judge(q.Tracking, orderstate.State(q.Facts.State), q.Facts.Deleted, left(lines), shipments)
			return map[string]any{"status": v, "message": message, "items": items, "left": left(lines)}
		}
		t.Fatalf("unknown function %q", fn)
		return nil
	})
}
