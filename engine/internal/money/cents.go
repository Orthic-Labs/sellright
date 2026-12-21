// Package money is the pure pricing core: no I/O, integer cents in and out. Every rounding step and tie rule is the
// TypeScript engine's, because stored orders, hashes and refunds were produced by it. Products of floats are wrapped in
// float64(...) so the compiler cannot fuse them with an addition: on arm64 a fused result can differ in the last bit,
// and one bit can move a cent.
package money

import (
	"fmt"
	"math"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// MaxCents is the largest amount the integer columns hold.
const MaxCents = math.MaxInt32

// thrown carries an error up to the exported function that recovers it. The calculation is a deep chain of checks that
// all abort the whole result, so they unwind in one step instead of threading an error through every expression.
type thrown struct{ err error }

func throw(format string, args ...any) { panic(thrown{fmt.Errorf(format, args...)}) }
func throwErr(err error)               { panic(thrown{err}) }

func catch(err *error) {
	switch v := recover().(type) {
	case nil:
	case thrown:
		*err = v.err
	default:
		panic(v) // a real bug, never a validation failure
	}
}

func between(v int64, label string, lo, hi int64) int64 {
	if v < lo || v > hi {
		throw("%s must fit integer cents", label)
	}
	return v
}

func unsigned(v int64, label string) int64 { return between(v, label, 0, MaxCents) }
func signed(v int64, label string) int64   { return between(v, label, -MaxCents, MaxCents) }

func sum(vs ...int64) int64 {
	var t int64
	for _, v := range vs {
		t += v
	}
	return signed(t, "Money sum")
}

func sumOf[T any](items []T, f func(T) int64) int64 {
	var t int64
	for _, it := range items {
		t += f(it)
	}
	return signed(t, "Money sum")
}

func rounded(x float64) int64 {
	r := jsnum.Round(x)
	if math.IsNaN(r) {
		return 0 // JavaScript: NaN || 0
	}
	if math.Abs(r) > MaxCents {
		throw("Rounded money must fit integer cents")
	}
	return int64(r)
}
