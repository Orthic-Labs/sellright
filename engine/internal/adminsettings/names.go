package adminsettings

import (
	"regexp"
	"slices"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// normalCurrency returns the code in capitals, or "" when the engine cannot price in it. Amounts are whole cents everywhere, so
// currencies without two decimals are absent, and so are those that payment providers treat as if they had none.
func normalCurrency(code string) string {
	const known = " AED ANG ARS AUD AWG AZN BAM BBD BDT BGN BMD BND BOB BRL BSD BWP BYN BZD CAD CHF CNY COP CRC CZK DKK DOP DZD EGP ETB EUR FJD GBP GEL GHS GIP GTQ" +
		" GYD HKD HNL IDR ILS INR JMD KES KGS KHR KYD KZT LKR MAD MDL MKD MMK MOP MUR MXN MYR NAD NGN NIO NOK NPR NZD PAB PEN PHP PKR PLN QAR RON RSD SAR" +
		" SCR SEK SGD THB TRY TTD TZS UAH USD UYU UZS ZAR ZMW "
	code = strings.ToUpper(jsnum.Trim(code))
	if len(code) != 3 || !strings.Contains(known, " "+code+" ") {
		return ""
	}
	return code
}

var (
	hostLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	hostTLD   = regexp.MustCompile(`^(?:[a-z]{2,63}|xn--[a-z0-9-]{1,59})$`)
)

// registryLabels stand under a country's domain and belong to a registry (co.uk, com.au), never to a shop. This is not the
// whole public suffix list, only its common cases.
var registryLabels = []string{"co", "com", "org", "net", "gov", "edu", "ac", "or", "ne", "go", "mil", "nic"}

// normalHostname returns a full domain name in lower case, or "". Hosts match by their ending, so "com" would claim every shop.
func normalHostname(raw string) string {
	h := strings.TrimSuffix(jsnum.Lower(jsnum.Trim(raw)), ".")
	labels := strings.Split(h, ".")
	last := labels[len(labels)-1]
	if len(h) < 4 || len(h) > 253 || len(labels) < 2 || slices.ContainsFunc(labels, func(l string) bool { return !hostLabel.MatchString(l) }) || !hostTLD.MatchString(last) ||
		len(labels) == 2 && len(last) == 2 && slices.Contains(registryLabels, labels[0]) {
		return ""
	}
	return h
}

func normalHostnames(list []string) (hosts, bad []string) {
	hosts = []string{}
	for _, raw := range list {
		h := normalHostname(raw)
		if h == "" {
			bad = append(bad, raw)
		} else if !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	return hosts, bad
}

// overlap: a request for one of the names would also match the other.
func overlap(a, b string) bool {
	return a == b || strings.HasSuffix(a, "."+b) || strings.HasSuffix(b, "."+a)
}
