// Package jsnum reproduces the JavaScript number and string rules that stored amounts, hashes and validation depend on.
package jsnum

import (
	"cmp"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

const MaxSafeInteger = 1<<53 - 1

// Round is Math.round: halves go toward positive infinity, so -2.5 becomes -2. Go's math.Round goes away from zero.
func Round(x float64) float64 {
	f := math.Floor(x)
	if x-f >= 0.5 {
		return f + 1
	}
	return f
}

// Lower is String.prototype.toLowerCase: full Unicode mapping, including final sigma and dotted capital I.
func Lower(s string) string {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return cases.Lower(language.Und).String(s)
		}
	}
	return strings.ToLower(s)
}

// Len is String.prototype.length: UTF-16 code units.
func Len(s string) int { return len(utf16.Encode([]rune(s))) }

// isSpace is the set String.prototype.trim and Number() strip.
func isSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xA0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

func Trim(s string) string { return strings.TrimFunc(s, isSpace) }

// Number is Number(string). ok is false for NaN.
func Number(s string) (v float64, ok bool) {
	s = Trim(s)
	if s == "" {
		return 0, true
	}
	if len(s) > 2 && s[0] == '0' {
		if base := map[byte]int{'x': 16, 'X': 16, 'o': 8, 'O': 8, 'b': 2, 'B': 2}[s[1]]; base != 0 {
			if strings.ContainsAny(s[2:], "+-_") {
				return 0, false
			}
			n, err := strconv.ParseUint(s[2:], base, 64)
			return float64(n), err == nil
		}
	}
	switch s {
	case "Infinity", "+Infinity":
		return math.Inf(1), true
	case "-Infinity":
		return math.Inf(-1), true
	}
	for _, c := range s { // ParseFloat also accepts inf, nan, hexadecimal and underscores
		if (c < '0' || c > '9') && !strings.ContainsRune("+-.eE", c) {
			return 0, false
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil && !math.IsInf(v, 0) { // an out-of-range literal is ±Infinity in JavaScript, not an error
		return 0, false
	}
	return v, true
}

// SafeInteger reports Number.isSafeInteger and returns the value.
func SafeInteger(v float64) (int64, bool) {
	if v != math.Trunc(v) || math.Abs(v) > MaxSafeInteger {
		return 0, false
	}
	return int64(v), true
}

// CompareKeys orders ASCII letter-and-digit names as localeCompare does: letters first without case, then lowercase
// before uppercase. Object keys that feed a hash are sorted this way.
func CompareKeys(a, b string) int {
	if c := cmp.Compare(strings.ToLower(a), strings.ToLower(b)); c != 0 {
		return c
	}
	return -cmp.Compare(a, b)
}
