package ordernumber_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/ordernumber"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

type row struct {
	Kind, Store, Prefix, Suffix, Dump, Final string
	In, Out                                  json.RawMessage
	Seed                                     []string
	Ops                                      []struct {
		Op, SQL, Error, SQLState string
		Out                      []string
	}
}

// The corpus is produced by the TypeScript functions (testdata/README.md). ENGINE_ORDERNUMBER_CORPUS points at a larger one.
func TestMatchesTypeScriptCorpus(t *testing.T) {
	path := os.Getenv("ENGINE_ORDERNUMBER_CORPUS")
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
		parse := func(raw json.RawMessage, v any) {
			if err := json.Unmarshal(raw, v); err != nil {
				t.Fatalf("%v in %s", err, raw)
			}
		}
		switch r.Kind {
		case "format":
			var in struct {
				ordernumber.Format
				N int64
			}
			var want []string
			parse(r.In, &in)
			parse(r.Out, &want)
			if got := []string{in.Code(in.N), in.Pattern()}; !slices.Equal(got, want) {
				miss("format %s: got %q, want %q", r.In, got, want)
			}
		case "parse":
			var in struct {
				ordernumber.Format
				Code string
			}
			var want *int64
			parse(r.In, &in)
			parse(r.Out, &want)
			if got, ok := in.Parse(in.Code); ok != (want != nil) || ok && got != *want {
				miss("parse %s: got %d %t, want %s", r.In, got, ok, r.Out)
			}
		case "validate":
			var in struct {
				Prefix, Suffix        string
				MinDigits, NextNumber float64
			}
			var want string
			parse(r.In, &in)
			parse(r.Out, &want)
			if got := ordernumber.Validate(in.Prefix, in.Suffix, in.MinDigits, in.NextNumber); got != want {
				miss("validate %s: got %q, want %q", r.In, got, want)
			}
		case "candidates":
			var in string
			var want []string
			parse(r.In, &in)
			parse(r.Out, &want)
			if got := ordernumber.Candidates(in); !slices.Equal(got, want) {
				miss("candidates %s: got %q, want %q", r.In, got, want)
			}
		case "scenario":
			for _, sql := range r.Seed {
				if _, err := owner.Exec(t.Context(), sql); err != nil {
					t.Fatal(err)
				}
			}
			for i, o := range r.Ops {
				n[o.Op]++
				var got []string
				err := db.WithStore(t.Context(), r.Store, func(ctx context.Context, tx *tenancy.Tx) (err error) {
					got, err = run(ctx, tx, r, o.Op, o.SQL)
					return err
				})
				switch {
				case o.SQLState != "" && tenancy.SQLState(err) != o.SQLState, o.Error != "" && (err == nil || err.Error() != o.Error):
					miss("%s step %d %s: got %v, want %s%s", r.Store, i, o.Op, err, o.SQLState, o.Error)
				case o.SQLState+o.Error == "" && (err != nil || !slices.Equal(got, o.Out)):
					miss("%s step %d %s: got %q (%v), want %q", r.Store, i, o.Op, got, err, o.Out)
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
	for _, k := range []string{"format", "parse", "validate", "candidates", "next", "with", "conflict", "conflictAlways", "bump", "read", "highest"} {
		if n[k] == 0 {
			t.Errorf("the corpus holds no %s case", k)
		}
	}
	t.Logf("%v, %d mismatches", n, bad)
}

func place(ctx context.Context, tx *tenancy.Tx, code string) error {
	_, err := tx.Exec(ctx, `INSERT INTO "order" (store_id, code, currency) VALUES ($1, $2, 'USD')`, tx.StoreID(), code)
	return err
}

func run(ctx context.Context, tx *tenancy.Tx, r row, op, sql string) ([]string, error) {
	config := func(v ordernumber.Numbering, err error) ([]string, error) {
		return []string{v.Prefix, v.Suffix, strconv.Itoa(v.MinDigits), strconv.FormatInt(v.NextNumber, 10)}, err
	}
	switch op {
	case "next":
		code, err := ordernumber.Next(ctx, tx)
		if err != nil {
			return nil, err
		}
		return []string{code}, place(ctx, tx, code)
	case "with":
		code, err := ordernumber.With(ctx, tx, place)
		return []string{code}, err
	case "conflict", "conflictAlways":
		calls := 0
		code, err := ordernumber.With(ctx, tx, func(ctx context.Context, sp *tenancy.Tx, code string) error {
			if calls++; op == "conflictAlways" || calls == 1 {
				if err := place(ctx, sp, code); err != nil {
					return err
				}
			}
			return place(ctx, sp, code)
		})
		return []string{code, strconv.Itoa(calls)}, err
	case "otherError":
		_, err := ordernumber.With(ctx, tx, func(context.Context, *tenancy.Tx, string) error { return errors.New("insert failed") })
		return nil, err
	case "bump":
		return config(ordernumber.BumpPastExisting(ctx, tx))
	case "read":
		return config(ordernumber.Read(ctx, tx))
	case "highest":
		h, err := ordernumber.HighestMatching(ctx, tx, ordernumber.Format{Prefix: r.Prefix, Suffix: r.Suffix})
		if h == nil {
			return nil, err
		}
		if h.Number > 1e15 {
			return []string{h.Code, "huge"}, nil
		}
		return []string{h.Code, strconv.FormatInt(int64(h.Number), 10)}, nil
	case "sql":
		_, err := tx.Exec(ctx, sql)
		return nil, err
	}
	return nil, errors.New("unknown operation " + op)
}

// 20 orders in parallel transactions, with 1005 already taken by an import: distinct, consecutive codes that skip it.
func TestParallelOrdersGetConsecutiveCodes(t *testing.T) {
	owner, db := testdb.Owner(t), testdb.Open(t, "20")
	store := testdb.Store(t, owner, fmt.Sprintf("numbers-%d", time.Now().UnixNano()), "{}")
	if _, err := owner.Exec(t.Context(), `INSERT INTO "order" (store_id, code, currency) VALUES ($1, '1005', 'USD')`, store); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if err := db.WithStore(t.Context(), store, func(ctx context.Context, tx *tenancy.Tx) error {
				_, err := ordernumber.With(ctx, tx, place)
				return err
			}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	raw, err := os.ReadFile("testdata/races.json")
	if err != nil {
		t.Fatal(err)
	}
	var want struct {
		Numbers struct{ Rows []struct{ Code string } }
	}
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	var codes []string
	if err := owner.QueryRow(t.Context(), `SELECT array_agg(code ORDER BY code) FROM "order" WHERE store_id = $1`, store).Scan(&codes); err != nil {
		t.Fatal(err)
	}
	if len(codes) != len(want.Numbers.Rows) {
		t.Fatalf("%d codes %v", len(codes), codes)
	}
	for i, r := range want.Numbers.Rows {
		if codes[i] != r.Code {
			t.Fatalf("codes %v", codes)
		}
	}
}
