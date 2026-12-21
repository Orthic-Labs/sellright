package stock_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

type variant struct {
	ID, SKU             string
	Enabled, IsPreOrder bool
	FulfillmentType     *string
}

func (v variant) port() *stock.Variant {
	return &stock.Variant{ID: v.ID, SKU: v.SKU, Enabled: v.Enabled, IsPreOrder: v.IsPreOrder, FulfillmentType: v.FulfillmentType}
}

type row struct {
	Kind, Store, Dump, Final string
	In, Out                  json.RawMessage
	Unknown, Seed            []string
	Variants                 []variant
	Ops                      []struct {
		Op      string
		Items   []stock.Item
		Line    stock.ShipmentLine
		Carrier bool
		IDs     []string
		Out     json.RawMessage
		Error   string
		Extra   *struct {
			Code              string
			SKUs              []string
			OnHand, Requested int64
		}
		SQLState string
	}
}

func same(t *testing.T, got any, want json.RawMessage) bool {
	t.Helper()
	g, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var a, b any
	if json.Unmarshal(g, &a) != nil || json.Unmarshal(want, &b) != nil {
		t.Fatalf("unreadable: %s / %s", g, want)
	}
	return fmt.Sprintf("%#v", a) == fmt.Sprintf("%#v", b)
}

// The corpus is produced by the TypeScript functions (testdata/README.md). ENGINE_STOCK_CORPUS points at a larger one.
func TestMatchesTypeScriptCorpus(t *testing.T) {
	path := os.Getenv("ENGINE_STOCK_CORPUS")
	if path == "" {
		path = "testdata/corpus.jsonl"
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	owner, db := testdb.Owner(t), testdb.Open(t, "4")
	n, bad := map[string]int{}, 0
	miss := func(format string, args ...any) {
		if bad++; bad <= 5 {
			t.Errorf(format, args...)
		}
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<24)
	for sc.Scan() {
		var r row
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		n[r.Kind]++
		switch r.Kind {
		case "plan": // internal/locks
		case "availability":
			var in struct {
				stock.Quantities
				Quantity int64
			}
			_ = json.Unmarshal(r.In, &in)
			got := []any{in.SellableRaw(), in.Sellable(), in.ShipsNow(), in.Backorder(), in.LineNeedsBackorder(in.Quantity), in.MinIncoming(), in.OversoldWarning()}
			if !same(t, got, r.Out) {
				miss("availability %s: got %v, want %s", r.In, got, r.Out)
			}
		case "label":
			var in string
			_ = json.Unmarshal(r.In, &in)
			if got := stock.NormalizeBackorderLabel(in); !same(t, got, r.Out) {
				miss("label %s: got %q", r.In, got)
			}
		case "reservable":
			var v variant
			_ = json.Unmarshal(r.In, &v)
			unknown := stock.Unknown([]stock.Item{{SKU: "s", Quantity: 1}, {SKU: "nope", Quantity: 1}}, map[string]*stock.Variant{"s": v.port()})
			if !same(t, v.port().Reservable(), r.Out) || !slices.Equal(unknown, r.Unknown) {
				miss("reservable %s", r.In)
			}
		case "sql":
			if got := []string{stock.SellableSQL("stk"), stock.ShipsNowSQL("stk")}; !same(t, got, r.Out) {
				miss("sql: got %q, want %s", got, r.Out)
			}
		case "stock":
			for _, sql := range r.Seed {
				if _, err := owner.Exec(t.Context(), sql); err != nil {
					t.Fatal(err)
				}
			}
			bySKU := map[string]*stock.Variant{}
			for _, v := range r.Variants {
				bySKU[v.SKU] = v.port()
			}
			for i, o := range r.Ops {
				n[o.Op]++
				got := []any{}
				err := db.WithStore(t.Context(), r.Store, func(ctx context.Context, tx *tenancy.Tx) error {
					switch o.Op {
					case "reserve":
						res, err := stock.Reserve(ctx, tx, o.Items, bySKU)
						got = append(got, res.Changed)
						for _, b := range res.Backorder {
							got = append(got, b)
						}
						return err
					case "ship":
						return stock.ConsumeForShipment(ctx, tx, o.Line, o.Carrier)
					case "lock":
						rows, err := locks.StockRowsInOrder(ctx, tx, o.IDs)
						for _, x := range rows {
							got = append(got, fmt.Sprintf("%s|%d|%d|%d", x.VariantID, x.OnHand, x.Allocated, x.Incoming))
						}
						return err
					}
					return errors.New("unknown operation")
				})
				var short *stock.InsufficientOnHandError
				switch {
				case o.SQLState != "":
					// A quantity outside int4 fails in the driver here and in the server there; both roll back.
					if err == nil {
						miss("%s step %d: no error, want %s", r.Store, i, o.SQLState)
					}
				case o.Error != "":
					n[o.Op+"!"]++
					if err == nil || err.Error() != o.Error {
						miss("%s step %d: got %v, want %s", r.Store, i, err, o.Error)
					} else if o.Extra != nil && (!errors.As(err, &short) || o.Extra.Code != stock.InsufficientOnHandCode || short.OnHand != o.Extra.OnHand || short.Requested != o.Extra.Requested || short.SKU != o.Extra.SKUs[0]) {
						miss("%s step %d: fields %+v, want %+v", r.Store, i, short, o.Extra)
					}
				case err != nil || !same(t, got, o.Out):
					miss("%s step %d %s: got %v (%v), want %s", r.Store, i, o.Op, got, err, o.Out)
				}
			}
			var final string
			if err := owner.QueryRow(t.Context(), r.Dump).Scan(&final); err != nil {
				t.Fatal(err)
			}
			if final != r.Final {
				miss("%s final rows\n got: %s\nwant: %s", r.Store, final, r.Final)
			}
		default:
			t.Fatalf("unknown kind %q", r.Kind)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"availability", "label", "reservable", "sql", "reserve", "reserve!", "ship", "ship!", "lock"} {
		if n[k] == 0 {
			t.Errorf("the corpus holds no %s case", k)
		}
	}
	t.Logf("%v, %d mismatches", n, bad)
}

type shop struct {
	db    *tenancy.DB
	store string
	ids   map[string]string
	by    map[string]*stock.Variant
	state func() string
}

func open(t *testing.T, onHand, incoming int) shop {
	t.Helper()
	owner := testdb.Owner(t)
	s := shop{db: testdb.Open(t, "12"), store: testdb.Store(t, owner, fmt.Sprintf("stock-race-%d", time.Now().UnixNano()), "{}"), ids: map[string]string{}, by: map[string]*stock.Variant{}}
	for _, sku := range []string{"A", "B"} {
		var id string
		err := owner.QueryRow(t.Context(), `WITH p AS (INSERT INTO product (store_id, slug, name, status) VALUES ($1, $2, 'P', 'active') RETURNING id),
			v AS (INSERT INTO product_variant (store_id, product_id, sku, name, price) SELECT $1, id, $2, 'n', 1 FROM p RETURNING id) SELECT id::text FROM v`, s.store, sku).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := owner.Exec(t.Context(), "INSERT INTO stock (variant_id, store_id, on_hand, incoming) VALUES ($1, $2, $3, $4)", id, s.store, onHand, incoming); err != nil {
			t.Fatal(err)
		}
		s.ids[sku], s.by[sku] = id, &stock.Variant{ID: strings.ToUpper(id), SKU: sku, Enabled: true}
	}
	s.state = func() (out string) {
		if err := owner.QueryRow(t.Context(), "SELECT string_agg(on_hand || '/' || allocated || '/' || incoming, ' ') FROM stock WHERE store_id = $1", s.store).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	return s
}

// 24 checkouts want one of each SKU, half of them in the opposite order: 7 win, none deadlock, nothing is oversold, and
// a losing checkout leaves nothing allocated.
func TestParallelCheckoutsNeverOversell(t *testing.T) {
	s := open(t, 4, 3)
	raw, err := os.ReadFile("testdata/races.json")
	if err != nil {
		t.Fatal(err)
	}
	var want struct {
		Oversell struct {
			Won, Backorder int32
			Rows           []struct {
				OnHand    int `json:"on_hand"`
				Allocated int
				Incoming  int
			}
		}
	}
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	var won, backorder atomic.Int32
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			items := []stock.Item{{SKU: "A", Quantity: 1}, {SKU: "B", Quantity: 1}}
			if i%2 == 0 {
				slices.Reverse(items)
			}
			var res stock.Reservation
			err := retryBusy(func() error {
				return s.db.WithStore(t.Context(), s.store, func(ctx context.Context, tx *tenancy.Tx) (err error) {
					res, err = stock.Reserve(ctx, tx, items, s.by)
					return err
				})
			})
			var unavailable *stock.UnavailableError
			if err == nil {
				won.Add(1)
				if slices.Contains(res.Backorder, true) {
					backorder.Add(1)
				}
			} else if !errors.As(err, &unavailable) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	w := want.Oversell
	if won.Load() != w.Won || backorder.Load() != w.Backorder {
		t.Fatalf("won %d, backorder %d; TypeScript %d, %d", won.Load(), backorder.Load(), w.Won, w.Backorder)
	}
	rows := []string{}
	for _, r := range w.Rows {
		rows = append(rows, fmt.Sprintf("%d/%d/%d", r.OnHand, r.Allocated, r.Incoming))
	}
	if got := s.state(); got != strings.Join(rows, " ") {
		t.Fatalf("final stock %s, want %v", got, rows)
	}
}

// retryBusy waits for a pooled connection as a queue would; the pool is smaller than the crowd on purpose.
func retryBusy(fn func() error) error {
	for {
		if err := fn(); !errors.Is(err, tenancy.ErrPoolBusy) {
			return err
		}
	}
}

// A canonical-order holder takes the lower row, waits until the checkout is blocked, then writes the higher row. A
// checkout that locked in caller order would hold the higher row by then and deadlock.
func TestReserveWaitsInsteadOfDeadlocking(t *testing.T) {
	s := open(t, 10, 0)
	low, high := "A", "B"
	if s.ids[low] > s.ids[high] {
		low, high = high, low
	}
	locked, done := make(chan struct{}), make(chan error, 1)
	go func() {
		<-locked
		done <- s.db.WithStore(t.Context(), s.store, func(ctx context.Context, tx *tenancy.Tx) error {
			_, err := stock.Reserve(ctx, tx, []stock.Item{{SKU: high, Quantity: 2}, {SKU: low, Quantity: 3}}, s.by)
			return err
		})
	}()
	owner := testdb.Owner(t)
	err := s.db.WithStore(t.Context(), s.store, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := locks.StockRowsInOrder(ctx, tx, []string{s.ids[low]}); err != nil {
			return err
		}
		close(locked)
		for tries, waiting := 0, 0; waiting == 0; tries++ {
			if tries == 1000 {
				return errors.New("the checkout never waited for the locked row")
			}
			if err := owner.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'").Scan(&waiting); err != nil {
				return err
			}
			time.Sleep(5 * time.Millisecond)
		}
		_, err := tx.Exec(ctx, "UPDATE stock SET on_hand = on_hand + 1 WHERE variant_id = $1", s.ids[high])
		return err
	})
	if err := errors.Join(err, <-done); err != nil {
		t.Fatal(err)
	}
}
