package warehouse

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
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

// canned answers every request the same.
type canned struct {
	status int
	body   string
}

func (c canned) Do(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: c.status, Body: io.NopCloser(strings.NewReader(c.body))}, nil
}

func TestRulesMatchTypeScript(t *testing.T) {
	link := client{Config: Config{BaseURL: "https://w.example", Username: "u&", Password: "secret", FreightCodes: map[string]string{"express": "FX2"}}}
	eachRow(t, func(fn string, in json.RawMessage) any {
		c := link
		switch fn {
		case "detail":
			return c.detail(decode[string](t, in))
		case "order":
			q := decode[struct {
				Prices bool
				Order  struct {
					Code                                   string
					Email                                  *string
					ShippingAddress                        map[string]any
					ShippingMethodCode, ShippingMethodName *string
					ShippingTotal                          int64
					Lines                                  []struct {
						SKU       *string
						Quantity  int64
						UnitPrice float64
					}
				}
			}](t, in)
			c.SendPrices = q.Prices
			o := facts{code: q.Order.Code, email: text(q.Order.Email), address: q.Order.ShippingAddress, methodCode: text(q.Order.ShippingMethodCode), methodName: text(q.Order.ShippingMethodName), shipping: q.Order.ShippingTotal}
			for _, l := range q.Order.Lines {
				o.lines = append(o.lines, parcelLine{text(l.SKU), l.Quantity, l.UnitPrice})
			}
			xml, refusal := c.addOrder(&o)
			if refusal != "" {
				return map[string]any{"reason": refusal}
			}
			return map[string]any{"xml": xml}
		case "reply":
			q := decode[struct {
				Status int
				Body   string
			}](t, in)
			c.http = canned{q.Status, q.Body}
			out := map[string]any{}
			switch o, id, detail := c.send(t.Context(), ""); o {
			case accepted:
				sent := map[string]any{"kind": "accepted", "orderId": nil}
				if _, found := tagText(q.Body, "OrderID"); found {
					sent["orderId"] = id
				}
				out["sent"] = sent
			default:
				_, detail, _ = strings.Cut(detail, " ")
				kind := "unknown"
				if o == rejected {
					kind = "rejected"
				}
				out["sent"] = map[string]any{"kind": kind, "status": q.Status, "detail": detail}
			}
			switch p, list, detail := c.look(t.Context(), "x"); p {
			case held:
				packages := []any{}
				for _, one := range list {
					packages = append(packages, map[string]any{"tracking": one.tracking, "carrier": one.carrier})
				}
				out["looked"] = map[string]any{"kind": "found", "packages": packages}
			case missing:
				out["looked"] = map[string]any{"kind": "missing"}
			default:
				out["looked"] = map[string]any{"kind": "error", "detail": detail}
			}
			switch p, n, detail := c.onHand(t.Context(), "x"); p {
			case held:
				out["stock"] = n
			case missing:
				out["stock"] = map[string]any{"kind": "missing"}
			default:
				out["stock"] = map[string]any{"kind": "error", "detail": detail}
			}
			return out
		}
		t.Fatalf("unknown function %q", fn)
		return nil
	})
}
