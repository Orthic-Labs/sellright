package content

import (
	"math"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

type days struct{ min, max int64 }

type seoFounder struct{ name, id string }

type seoShipping struct {
	rate, country     string
	handling, transit *days
}

type seoReturns struct {
	days    int64
	country string
	free    bool
}

// SEO is store.config.seo with every value checked. "" and nil mean the store has not set it.
type SEO struct {
	siteURL, contactEmail                                string
	orgName, orgLogo, orgImage, orgDescription, orgPhone string
	founder                                              *seoFounder
	address                                              jsval.Fields
	sameAs                                               []string
	robotsDisallow, staticPaths                          []string
	productURLPattern, searchPath                        string
	shipping                                             *seoShipping
	returns                                              *seoReturns
	indexNowKey                                          string
	robotsHeader, robotsDirectives, robotsSitemaps       []string
	robotsExtra, robotsFooter                            string
}

func strs(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, x := range list {
		if s, ok := jsval.Trimmed(x); ok {
			out = append(out, s)
		}
	}
	return out
}

func bounded(v any, limit int) string {
	if s, _ := jsval.Trimmed(v); jsnum.Len(s) <= limit {
		return s
	}
	return ""
}

func trimmed(v any) string { s, _ := jsval.Trimmed(v); return s }

func robotsLines(v any) []string {
	return slices.DeleteFunc(strs(v), func(l string) bool { return strings.ContainsAny(l, "\r\n") || jsnum.Len(l) > 500 })
}

const robotsBlockMax = 16384

func robotsBlock(v any) string {
	s, ok := jsval.Text(v)
	if !ok || strings.Contains(s, "\x00") {
		return ""
	}
	return bounded(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s), robotsBlockMax)
}

func dayRange(v any) *days {
	list, _ := v.([]any)
	if len(list) != 2 {
		return nil
	}
	var d [2]float64
	for i, x := range list {
		f, ok := x.(float64)
		if !ok || f != math.Trunc(f) || f < 0 || f > 365 {
			return nil
		}
		d[i] = f
	}
	if d[0] > d[1] {
		return nil
	}
	return &days{int64(d[0]), int64(d[1])}
}

var (
	rateShape     = regexp.MustCompile(`^[0-9]{1,6}(\.[0-9]{1,2})?$`)
	sitemapShape  = regexp.MustCompile(`^/?[A-Za-z0-9._/-]+$`)
	indexNowShape = regexp.MustCompile(`^[A-Fa-f0-9]{8,128}$`)
)

func shippingTerms(v any) *seoShipping {
	rate := trimmed(jsval.Get(v, "rate"))
	if f, ok := jsval.Get(v, "rate").(float64); ok && math.Abs(f) < 1e21 {
		rate = jsval.Fixed2(f)
	}
	country, _ := jsval.Text(jsval.Get(v, "country"))
	if !rateShape.MatchString(rate) || !countryShape.MatchString(country) {
		return nil
	}
	f, _ := jsnum.Number(rate)
	return &seoShipping{jsval.Fixed2(f), jsval.Upper(country), dayRange(jsval.Get(v, "handlingDays")), dayRange(jsval.Get(v, "transitDays"))}
}

func returnTerms(v any) *seoReturns {
	n, ok := jsval.Get(v, "days").(float64)
	country, _ := jsval.Text(jsval.Get(v, "country"))
	if !ok || n != math.Trunc(n) || n < 1 || n > 365 || !countryShape.MatchString(country) {
		return nil
	}
	return &seoReturns{int64(n), jsval.Upper(country), jsval.Get(v, "fees") == "free"}
}

const defaultProductPattern = "/products/{slug}/"

func productPattern(v any) string {
	s, _ := jsval.Text(v)
	bad := func(r rune) bool { return jsval.IsSpace(r) || r == '?' || r == '#' }
	if strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") && strings.Count(s, "{slug}") == 1 && !strings.ContainsFunc(s, bad) {
		return s
	}
	return defaultProductPattern
}

func searchPath(v any) string {
	s, _ := jsval.Text(v)
	bad := func(r rune) bool { return jsval.IsSpace(r) || strings.ContainsRune("?#{}", r) }
	if strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") && !strings.ContainsFunc(s, bad) {
		return s
	}
	return ""
}

// SEOFor reads a store's SEO settings. There is no deployment-wide fallback for the site address: a store that has none must
// not be described under another domain.
func SEOFor(st *Store) SEO {
	config := jsval.Parse(st.Config)
	raw := jsval.Get(config, "seo")
	org := jsval.Get(raw, "organization")
	c := SEO{
		siteURL: origin(jsval.Get(raw, "siteUrl")), contactEmail: trimmed(jsval.Get(raw, "contactEmail")),
		orgName: trimmed(jsval.Get(org, "name")), orgLogo: trimmed(jsval.Get(org, "logo")), orgImage: trimmed(jsval.Get(org, "image")),
		orgDescription: bounded(jsval.Get(org, "description"), 1000), orgPhone: bounded(jsval.Get(org, "telephone"), 40),
		sameAs: strs(jsval.Get(org, "sameAs")), robotsDisallow: strs(jsval.Get(raw, "robotsDisallow")), staticPaths: strs(jsval.Get(raw, "staticPaths")),
		productURLPattern: productPattern(jsval.Get(raw, "productUrlPattern")), searchPath: searchPath(jsval.Get(raw, "searchPath")),
		shipping: shippingTerms(jsval.Get(raw, "shipping")), returns: returnTerms(jsval.Get(raw, "returns")),
		robotsHeader: robotsLines(jsval.Get(raw, "robotsHeader")), robotsDirectives: robotsLines(jsval.Get(raw, "robotsDirectives")),
		robotsExtra: robotsBlock(jsval.Get(raw, "robotsExtra")), robotsFooter: robotsBlock(jsval.Get(raw, "robotsFooter")),
	}
	if c.siteURL == "" {
		c.siteURL = origin(jsval.Get(config, "storefrontUrl"))
	}
	if c.orgName == "" {
		c.orgName = st.Name
	}
	if name := bounded(jsval.Get(org, "founder", "name"), 200); name != "" {
		c.founder = &seoFounder{name: name}
		if id := jsval.Get(org, "founder", "id"); origin(id) != "" {
			c.founder.id = bounded(id, 500)
		}
	}
	for _, k := range []string{"streetAddress", "addressLocality", "addressRegion", "postalCode", "addressCountry"} {
		if s := bounded(jsval.Get(org, "address", k), 200); s != "" {
			c.address.Add(k, s)
		}
	}
	if c.robotsDisallow == nil {
		c.robotsDisallow = DefaultRobotsDisallow()
	}
	if c.staticPaths == nil {
		c.staticPaths = DefaultStaticPaths()
	}
	if key := trimmed(jsval.Get(raw, "indexNow", "key")); indexNowShape.MatchString(key) {
		c.indexNowKey = strings.ToLower(key)
	}
	c.robotsSitemaps = slices.DeleteFunc(robotsLines(jsval.Get(raw, "robotsSitemaps")), func(p string) bool { return !sitemapShape.MatchString(p) })
	return c
}

// DefaultRobotsDisallow is what a store that lists nothing keeps crawlers out of.
func DefaultRobotsDisallow() []string {
	return []string{"checkout", "account", "sign-in", "forgot-password", "password-reset", "verify", "verify-email-address-change", "track-order"}
}

func DefaultStaticPaths() []string { return []string{"/"} }

// SiteURL is the store's own origin, or "".
func (c *SEO) SiteURL() string { return c.siteURL }

// IndexNowKey is the public verification key, or "".
func (c *SEO) IndexNowKey() string { return c.indexNowKey }

// Admin is the settings as the admin API shows them. Unset texts are null.
func (c *SEO) Admin() jsval.Fields {
	null := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	all := func(l []string) []string { return append([]string{}, l...) }
	fields := func(kv ...any) (f jsval.Fields) {
		for i := 0; i < len(kv); i += 2 {
			f.Add(kv[i].(string), kv[i+1])
		}
		return f
	}
	span := func(d *days) any {
		if d == nil {
			return nil
		}
		return fields("min", d.min, "max", d.max)
	}
	var founder, address, shipping, returns any
	if c.founder != nil {
		founder = fields("name", c.founder.name, "id", null(c.founder.id))
	}
	if len(c.address) > 0 {
		address = c.address
	}
	if s := c.shipping; s != nil {
		shipping = fields("rate", s.rate, "country", s.country, "handling", span(s.handling), "transit", span(s.transit))
	}
	if r := c.returns; r != nil {
		fees := "customer"
		if r.free {
			fees = "free"
		}
		returns = fields("days", r.days, "country", r.country, "fees", fees)
	}
	return fields("siteUrl", null(c.siteURL), "contactEmail", null(c.contactEmail),
		"organization", fields("name", c.orgName, "logo", null(c.orgLogo), "image", null(c.orgImage), "description", null(c.orgDescription), "telephone", null(c.orgPhone), "founder", founder,
			"address", address, "sameAs", all(c.sameAs)),
		"robotsDisallow", c.robotsDisallow, "staticPaths", c.staticPaths, "productUrlPattern", c.productURLPattern, "searchPath", null(c.searchPath), "shipping", shipping, "returns", returns,
		"indexNowKey", null(c.indexNowKey), "robots", fields("header", all(c.robotsHeader), "directives", all(c.robotsDirectives), "extra", null(c.robotsExtra), "sitemaps", all(c.robotsSitemaps),
			"footer", null(c.robotsFooter)))
}

// ProductPath is the path of a product page on the store's own storefront.
func (c *SEO) ProductPath(slug string) string {
	return strings.Replace(c.productURLPattern, "{slug}", jsval.EncodeComponent(slug), 1)
}

// CollectionPath is the path of a collection page, the same on every storefront.
func CollectionPath(slug string) string { return "/collections/" + jsval.EncodeComponent(slug) + "/" }

// GalleryPath is the path of a collection's pictures, the same on every storefront.
func GalleryPath(slug string) string { return "/galleries/" + jsval.EncodeComponent(slug) + "/" }

// origin is new URL(v).origin for an http or https address, else "". It is a private copy of the authority rules in package
// outbound; a host outside ASCII is refused, where a browser would write it in punycode.
func origin(v any) string {
	s, ok := jsval.Trimmed(v)
	if !ok {
		return ""
	}
	s = strings.TrimFunc(s, func(r rune) bool { return r <= ' ' })
	s = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(s)
	scheme, rest, ok := strings.Cut(s, ":")
	scheme = strings.ToLower(scheme)
	if !ok || scheme != "http" && scheme != "https" {
		return ""
	}
	rest = strings.TrimLeft(rest, `/\`)
	if i := strings.IndexAny(rest, `/\?#`); i >= 0 {
		rest = rest[:i]
	}
	host := rest[strings.LastIndexByte(rest, '@')+1:]
	port := ""
	if i := strings.LastIndexByte(host, ':'); i > strings.LastIndexByte(host, ']') {
		host, port = host[:i], host[i+1:]
	}
	if port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || port[0] == '+' {
			return ""
		}
		port = ":" + strconv.FormatUint(n, 10)
		if scheme == "https" && n == 443 || scheme == "http" && n == 80 {
			port = ""
		}
	}
	host = strings.ToLower(host)
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		ip, err := netip.ParseAddr(host[1 : len(host)-1])
		if err != nil || !ip.Is6() || ip.Zone() != "" {
			return ""
		}
		return scheme + "://[" + ip.String() + "]" + port
	}
	if host == "" || strings.ContainsFunc(host, func(r rune) bool {
		return r <= ' ' || r > unicode.MaxASCII || r == 0x7F || strings.ContainsRune(`#%/:<>?@[\]^|`, r)
	}) {
		return ""
	}
	labels := strings.Split(strings.TrimSuffix(host, "."), ".")
	if last := labels[len(labels)-1]; last == "" || strings.Trim(last, "0123456789") == "" || strings.HasPrefix(last, "0x") { // an address, or invalid
		ip, err := netip.ParseAddr(host)
		if err != nil {
			return ""
		}
		host = ip.String()
	}
	return scheme + "://" + host + port
}
