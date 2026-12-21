// Package replay runs scenarios the TypeScript engine produced (scripts/oracle/cart-lib.ts) through Go functions and
// compares every result, error, row lock and final row. Only tests use it.
package replay

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Owner runs SQL as the database owner, outside row-level security.
type Owner struct {
	Exec func(sql string) error
	One  func(sql string) (string, error)
}

// Op is one recorded call. Raw holds all of its fields.
type Op struct {
	Op, Error, SQLState, Locks string
	Out                        json.RawMessage
	Raw                        json.RawMessage `json:"-"`
}

// Decode reads the call's own fields.
func (o *Op) Decode(into any) error { return json.Unmarshal(o.Raw, into) }

type scenario struct {
	Store, LockSQL, Dump, Final string
	Seed                        []string
	Ops                         []json.RawMessage
}

func open(t *testing.T, file, env string) io.Reader {
	t.Helper()
	path := os.Getenv(env)
	if path == "" {
		path = "testdata/" + file
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if !strings.HasSuffix(path, ".gz") {
		return f
	}
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	return z
}

// Run replays testdata/file, or the file env names. call runs one recorded call in its own transaction. want lists call
// names, with "!" for a failing one, that the file must hold, so that a generator that stops covering something shows.
func Run(t *testing.T, owner Owner, db *tenancy.DB, file, env string, want []string, call func(ctx context.Context, tx *tenancy.Tx, o *Op) (any, error)) {
	t.Helper()
	Scenarios(t, owner, file, env, want, func(store, lockSQL string, o *Op) string {
		var got any
		locks := ""
		err := db.WithStore(t.Context(), store, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			if got, err = call(ctx, tx, o); err == nil {
				locks, err = owner.One(lockSQL)
			}
			return err
		})
		switch {
		case o.SQLState != "" && tenancy.SQLState(err) != o.SQLState, o.Error != "" && (err == nil || err.Error() != o.Error), o.SQLState+o.Error == "" && err != nil:
			return fmt.Sprintf("error: got %v, want %s%s", err, o.SQLState, o.Error)
		case err != nil:
			return ""
		case locks != o.Locks:
			return fmt.Sprintf("row locks\n got: %s\nwant: %s", locks, o.Locks)
		}
		return Diff(got, o.Out)
	})
}

// Scenarios is Run for calls that are not one transaction: check returns what differs, or "".
func Scenarios(t *testing.T, owner Owner, file, env string, want []string, check func(store, lockSQL string, o *Op) string) {
	t.Helper()
	sc := bufio.NewScanner(open(t, file, env))
	sc.Buffer(nil, 1<<26)
	exec := func(sql string) {
		t.Helper()
		if err := owner.Exec(sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	scenarios, ops, rows, bad := 0, 0, 0, 0
	seen := map[string]int{}
	report := func(format string, args ...any) {
		if bad++; bad <= 5 {
			t.Errorf(format, args...)
		}
	}
	for first := true; sc.Scan(); first = false {
		if first {
			var head struct{ Setup, Reset []string }
			if err := json.Unmarshal(sc.Bytes(), &head); err != nil {
				t.Fatal(err)
			}
			for _, sql := range head.Setup {
				exec(sql)
			}
			t.Cleanup(func() {
				for _, sql := range head.Reset {
					_ = owner.Exec(sql)
				}
			})
			continue
		}
		var s scenario
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil {
			t.Fatal(err)
		}
		scenarios++
		for _, sql := range s.Seed {
			exec(sql)
		}
		broken := false
		for i, raw := range s.Ops {
			o := Op{Raw: raw}
			if err := json.Unmarshal(raw, &o); err != nil {
				t.Fatal(err)
			}
			ops++
			seen[o.Op]++
			if o.Error+o.SQLState != "" {
				seen[o.Op+"!"]++
			}
			if msg := check(s.Store, s.LockSQL, &o); msg != "" {
				report("%s step %d: %s\n%.900s", s.Store, i, msg, raw)
				broken = true
				break // later steps start from different rows
			}
		}
		final, err := owner.One(s.Dump)
		if err != nil {
			t.Fatal(err)
		}
		rows += countRows(final)
		if final != s.Final && !broken {
			report("%s: %s", s.Store, differs("final", plain([]byte(final)), plain([]byte(s.Final))))
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	for _, k := range want {
		if seen[k] == 0 {
			t.Errorf("the corpus holds no %q case", k)
		}
	}
	t.Logf("%d scenarios, %d calls, %d rows compared, %d mismatches", scenarios, ops, rows, bad)
}

func countRows(dump string) (n int) {
	var tables map[string]json.RawMessage
	_ = json.Unmarshal([]byte(dump), &tables)
	for _, raw := range tables {
		var rows []json.RawMessage
		if json.Unmarshal(raw, &rows) == nil {
			n += len(rows)
		}
	}
	return n
}

// Diff compares a value with recorded JSON, ignoring key order. Numbers are compared by their digits.
func Diff(got any, want json.RawMessage) string {
	b, err := json.Marshal(got)
	if err != nil {
		return err.Error()
	}
	return differs("result", plain(b), plain(want))
}

// differs names the first place where two decoded values are not equal.
func differs(at string, got, want any) string {
	if reflect.DeepEqual(got, want) {
		return ""
	}
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		for k := range w {
			if msg := differs(at+"."+k, g[k], w[k]); ok && msg != "" {
				return msg
			}
		}
	case []any:
		g, _ := got.([]any)
		for i := range min(len(g), len(w)) {
			if msg := differs(fmt.Sprintf("%s[%d]", at, i), g[i], w[i]); msg != "" {
				return msg
			}
		}
	}
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	return fmt.Sprintf("%s\n got: %.1500s\nwant: %.1500s", at, g, w)
}

func plain(raw []byte) (v any) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if len(raw) == 0 || d.Decode(&v) != nil {
		return nil
	}
	return v
}
