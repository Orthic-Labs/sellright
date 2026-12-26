package demo

// The pure rules of interactive-policy.mjs: which requests a visitor may make, and who is asking.
// testdata/policy.json holds what the original functions answer; corpus_test.go compares.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

const (
	idPat   = `[a-zA-Z0-9_-]+`
	uuidPat = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`
)

func re(p string) *regexp.Regexp { return regexp.MustCompile(p) }

var (
	systemPath   = re(`^/v1/admin/system(/|$)`)
	adminReads   = re(`^/v1/admin/(me|dashboard|products|variants|collections|inventory|orders|customers|reports|activity|locations|promotions|returns)(/` + idPat + `)?(/(movements|options|assets))?$`)
	featureReads = re(`^/v1/admin/(loyalty/(settings|summary)|customers/` + idPat + `/loyalty|reviews|reviews-settings|orders/` + idPat + `/edit/(context|variants)|waitlist/report(\.csv)?|seo/(config|sitemaps)|blog|blog/` + idPat + `)$`)
	exportReads  = re(`^/v1/admin/export/orders(\.xlsx|/columns)?$`)
	shopReads    = re(`^/v1/shop/(config|identity|shipping-methods|currencies|catalog/collections|catalog/products(/` + idPat + `)?(/stock|/reviews)?|catalog/search|collections/` + idPat + `|galleries(/` + idPat + `)?|cart/[a-f0-9-]{36}|orders/` + idPat + `|blog(/` + idPat + `)?)$`)
	cartLines    = re(`^/v1/shop/cart/[a-f0-9-]{36}/lines$`)

	productVariants = re(`^/v1/admin/products/` + idPat + `/variants$`)
	stockReceive    = re(`^/v1/admin/variants/` + idPat + `/stock/receive$`)
	orderActions    = re(`^/v1/admin/orders/` + idPat + `/(refund|fulfill|cancel)$`)
	reviewDecide    = re(`^/v1/admin/reviews/` + uuidPat + `/(approve|reject)$`)
	orderEdits      = re(`^/v1/admin/orders/` + idPat + `/edit/(preview|commit)$`)
	reviewReply     = re(`^/v1/admin/reviews/` + uuidPat + `/reply$`)
	orderAddress    = re(`^/v1/admin/orders/` + idPat + `/address$`)
	catalogWrites   = re(`^/v1/admin/(products|variants|promotions)/` + idPat + `(/stock|/incoming)?$`)
	catalogDeletes  = re(`^/v1/admin/(promotions|products|variants)/` + idPat + `$`)
	collectionOne   = re(`^/v1/admin/collections/` + uuidPat + `$`)
	pictureOrder    = re(`^/v1/admin/collections/` + uuidPat + `/assets/reorder$`)
	blogOne         = re(`^/v1/admin/blog/` + uuidPat + `$`)
)

// interactiveRequest is the allow list. Installation-wide routes are refused first and on their own, so that no later
// edit of the lists can open them to the public password.
func interactiveRequest(method, path string) bool {
	if systemPath.MatchString(path) || path == "/v1/admin/step-up" {
		return false
	}
	switch method {
	case "GET", "HEAD":
		if exportReads.MatchString(path) {
			return true
		}
		if strings.Contains(path, "/export") {
			return false
		}
		return adminReads.MatchString(path) || featureReads.MatchString(path) || shopReads.MatchString(path)
	case "POST":
		return slices.Contains([]string{"/v1/shop/cart", "/v1/shop/cart/estimate", "/v1/shop/shipping-methods", "/v1/shop/checkout", "/v1/admin/promotions", "/v1/admin/products", "/v1/admin/blog"}, path) ||
			productVariants.MatchString(path) || stockReceive.MatchString(path) || orderActions.MatchString(path) || reviewDecide.MatchString(path) || orderEdits.MatchString(path)
	case "PUT":
		return path == "/v1/admin/collections/reorder" || pictureOrder.MatchString(path) || path == "/v1/admin/loyalty/settings" || path == "/v1/admin/reviews-settings" || reviewReply.MatchString(path) || orderAddress.MatchString(path)
	case "PATCH":
		return cartLines.MatchString(path) || catalogWrites.MatchString(path) || collectionOne.MatchString(path) || blogOne.MatchString(path)
	case "DELETE":
		return catalogDeletes.MatchString(path) || blogOne.MatchString(path)
	}
	return false
}

// demoAdminCredentials accepts the one public pair. It is checked here only; the engine never sees it.
func demoAdminCredentials(body any) bool {
	if !only(body, "email", "password", "returnToken") {
		return false
	}
	if t := get(body, "returnToken"); t != (absent{}) {
		if _, ok := t.(bool); !ok {
			return false
		}
	}
	email, ok := get(body, "email").(string)
	password, ok2 := get(body, "password").(string)
	return ok && ok2 && jsnum.Lower(jsnum.Trim(email)) == "admin" && password == "admin"
}

var jsonType = re(`(?i)^application/json(?:[\t\n\v\f\r \x{a0}]*;|$)`)

// header is one request header as Node shows it: ok is false when the request has none.
type headers func(name string) (value string, ok bool)

// nativeDemoLogin is the only way in without a browser Origin. Fetch metadata marks a browser, which keeps the gate.
func nativeDemoLogin(h headers, path, method string) bool {
	_, origin := h("origin")
	_, site := h("sec-fetch-site")
	ct, _ := h("content-type")
	return path == "/v1/admin/login" && method == "POST" && !origin && !site && jsonType.MatchString(ct)
}

// sameOriginMutation says whether the Origin header names this host and the browser does not call the request foreign.
func sameOriginMutation(h headers, host string) bool {
	origin, _ := h("origin")
	if origin == "" {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(origin))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	site, _ := h("sec-fetch-site")
	return urlHost(u.Scheme, u.Host) == host && site != "cross-site" && site != "none"
}

// urlHost is URL.host: lower case, without the scheme's default port.
func urlHost(scheme, host string) string {
	host = strings.ToLower(host)
	port := ":80"
	if scheme == "https" {
		port = ":443"
	}
	return strings.TrimSuffix(strings.TrimSuffix(host, port), ":")
}

func sha(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:])
}

// interactiveMutationAllowed: a validated bearer is a capability of its own; cookies need the Origin and the double
// submit, checked against the hash kept with the visitor's store.
func interactiveMutationAllowed(h headers, host string, bearer bool, v *visitor, csrf string) bool {
	same := sameOriginMutation(h, host)
	if _, present := h("origin"); present && !same {
		return false
	}
	if bearer {
		return v != nil
	}
	sent, ok := h("x-csrf-token")
	return same && v != nil && csrf != "" && ok && sent == csrf && sha(csrf) == v.csrfHash
}

// The only storefront server function a visitor may call: the postcode lookup.
const postalLookup = "postal-lookup-server.tsx_lookupPostalServer_server"

// storefrontFunctionHashes reads the allowed build hashes from the storefront's q-manifest.json.
func storefrontFunctionHashes(manifest any) map[string]bool {
	out := map[string]bool{}
	symbols, ok := get(manifest, "symbols").(*object)
	if !ok {
		return out
	}
	for _, s := range symbols.m {
		if hash, ok := get(s, "hash").(string); ok && get(s, "displayName") == postalLookup {
			out[hash] = true
		}
	}
	return out
}

func storefrontFunctionAllowed(method string, query string, h headers, allowed map[string]bool) bool {
	var keys []string
	hash := ""
	for _, pair := range strings.Split(query, "&") {
		if pair == "" {
			continue
		}
		k, v, _ := strings.Cut(pair, "=")
		k, v = formDecode(k), formDecode(v)
		if k == "qfunc" && len(keys) == 0 {
			hash = v
		}
		keys = append(keys, k)
	}
	qrl, ok := h("x-qrl")
	ct, _ := h("content-type")
	return method == "POST" && hash != "" && allowed[hash] && ok && qrl == hash && ct == "application/qwik-json" && strings.Join(keys, ",") == "qfunc"
}

func formDecode(s string) string {
	out, err := url.QueryUnescape(s)
	if err != nil {
		return s
	}
	return out
}

func allowedDemoHost(hostname, bindHost string) bool {
	return hostname == "localhost" || hostname == "127.0.0.1" || hostname == demoHost || hostname == bindHost
}

// demoBindHost keeps the listener on loopback or the private nginx bridge.
func demoBindHost(host string) (string, error) {
	if host != "127.0.0.1" && host != "172.22.0.1" {
		return "", errors.New("Demo listener must use loopback or the designated private nginx bridge")
	}
	return host, nil
}

// demoRouteTarget says which upstream a path outside the API belongs to. The storefront owns everything not claimed.
func demoRouteTarget(path string) string {
	switch {
	case path == "/admin" || strings.HasPrefix(path, "/admin/"):
		return "admin"
	case path == "/demo-admin.js":
		return "demo-asset"
	}
	return "storefront"
}

// A request that only probes must never provision: each visitor is a seeded store and their number is capped.
var probeUA = re(`(?i)bot\b|bot/|crawl|spider|slurp|monitor|uptime|healthcheck|kube-probe|elb-healthchecker|googlehc|consul|health-check|pingdom|statuscake|checkly|datadog|newrelic|nagios|zabbix|prometheus|blackbox|curl/|wget/|httpie|python-requests|python-urllib|aiohttp|go-http-client|okhttp|java/|libwww|node-fetch|undici|axios|headlesschrome|facebookexternalhit|embedly|preview|validator`)

func probeRequest(method string, h headers) bool {
	if method == "HEAD" {
		return true
	}
	ua, _ := h("user-agent")
	ua = jsnum.Trim(ua)
	return ua == "" || probeUA.MatchString(ua)
}
