// Package idna writes internationalised domain names in the form DNS knows.
package idna

import (
	"errors"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"
)

var errDomain = errors.New("the domain cannot be encoded")

// ToASCII writes a domain in the form DNS knows.
func ToASCII(domain string) (string, error) {
	domain = norm.NFKC.String(cases.Lower(language.Und).String(norm.NFKC.String(domain)))
	labels := strings.Split(strings.NewReplacer("。", ".", "．", ".", "｡", ".").Replace(domain), ".")
	for i, l := range labels {
		if ascii(l) {
			continue
		}
		enc, err := punycode(l)
		if err != nil || len(enc) > 59 {
			return "", errDomain
		}
		labels[i] = "xn--" + enc
	}
	return strings.Join(labels, "."), nil
}

// punycode is RFC 3492.
func punycode(label string) (string, error) {
	const base, tmin, tmax, skew, damp = 36, 1, 26, 38, 700
	in := []rune(label)
	if len(in) > 63 {
		return "", errDomain
	}
	var out strings.Builder
	for _, r := range in {
		if r < 0x80 {
			out.WriteRune(r)
		}
	}
	basic := out.Len()
	if basic > 0 {
		out.WriteByte('-')
	}
	n, delta, bias, done := rune(128), 0, 72, basic
	for done < len(in) {
		next := rune(0x7fffffff)
		for _, r := range in {
			if r >= n && r < next {
				next = r
			}
		}
		delta += int(next-n) * (done + 1)
		n = next
		for _, r := range in {
			if r < n {
				delta++
			}
			if r != n {
				continue
			}
			q := delta
			for k := base; ; k += base {
				t := min(max(k-bias, tmin), tmax)
				if q < t {
					out.WriteByte("abcdefghijklmnopqrstuvwxyz0123456789"[q])
					break
				}
				out.WriteByte("abcdefghijklmnopqrstuvwxyz0123456789"[t+(q-t)%(base-t)])
				q = (q - t) / (base - t)
			}
			first := done == basic
			if first {
				delta /= damp
			} else {
				delta /= 2
			}
			delta += delta / (done + 1)
			k := 0
			for ; delta > (base-tmin)*tmax/2; k += base {
				delta /= base - tmin
			}
			bias = k + (base-tmin+1)*delta/(delta+skew)
			delta = 0
			done++
		}
		delta++
		n++
	}
	return out.String(), nil
}

func ascii(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}
