package jsnum

import (
	"math"
	"slices"
	"testing"
)

func TestRound(t *testing.T) {
	for in, want := range map[float64]float64{0.5: 1, 1.5: 2, 2.5: 3, -0.5: 0, -1.5: -1, -2.5: -2, -2.6: -3, 0.49999999999999994: 0, 4503599627370497: 4503599627370497} {
		if got := Round(in); got != want {
			t.Errorf("Round(%v) = %v, want %v", in, got, want)
		}
	}
}

func TestNumber(t *testing.T) {
	good := map[string]float64{"": 0, "  ": 0, " 12 ": 12, "1e3": 1000, "0x10": 16, "0b11": 3, "-5": -5, "+7": 7, ".5": 0.5, "5.": 5, "1e999": math.Inf(1), "Infinity": math.Inf(1), "007": 7}
	for in, want := range good {
		if got, ok := Number(in); !ok || got != want {
			t.Errorf("Number(%q) = %v %v, want %v", in, got, ok, want)
		}
	}
	for _, in := range []string{"abc", "1_000", "0x", "-0x10", "nan", "inf", "1,000", "12px", "--1", "0x+1"} {
		if got, ok := Number(in); ok {
			t.Errorf("Number(%q) = %v, want NaN", in, got)
		}
	}
}

func TestLowerAndLen(t *testing.T) {
	if got := Lower("ΟΔΟΣ"); got != "οδος" {
		t.Errorf("final sigma: %q", got)
	}
	if got := Lower("SAVE10"); got != "save10" {
		t.Errorf("ascii: %q", got)
	}
	if Len("a😀") != 3 {
		t.Errorf("UTF-16 length: %d", Len("a😀"))
	}
}

func TestCompareKeys(t *testing.T) {
	keys := []string{"totals", "lineNet", "amountWithTax", "line", "Amount", "amount", "lineGross", "lineAllocations"}
	slices.SortFunc(keys, CompareKeys)
	if want := []string{"amount", "Amount", "amountWithTax", "line", "lineAllocations", "lineGross", "lineNet", "totals"}; !slices.Equal(keys, want) {
		t.Fatalf("got %v", keys)
	}
}
