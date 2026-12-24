// Package edge is the public side of an installation that has no web server of its own in front of it: HTTPS with
// certificates it obtains itself, the admin pages, the uploaded pictures, and the storefront's domains passed to the
// storefront process. Without SELLRIGHT_DOMAIN there is no edge, and the engine serves its API alone.
package edge

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
)

// Config is read from the environment.
type Config struct {
	Domain      string   // SELLRIGHT_DOMAIN: the admin and the API
	Storefronts []string // SELLRIGHT_STOREFRONT_DOMAINS, comma-separated
	Upstream    *url.URL // SELLRIGHT_STOREFRONT_UPSTREAM: the storefront process
	TLS         bool     // SELLRIGHT_TLS=auto; off leaves HTTPS to a proxy in front
	CertDir     string   // SELLRIGHT_CERT_DIR
	Email       string   // SELLRIGHT_ACME_EMAIL, optional: where the certificate authority writes about problems
	Directory   string   // SELLRIGHT_ACME_DIRECTORY: another certificate authority; empty is Let's Encrypt
	AssetDir    string   // ASSET_DIR
}

const defaultUpstream = "http://127.0.0.1:4100"

// hostname is a plain name: no scheme, port, path or trailing dot.
func hostname(v string) (string, bool) {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" || len(v) > 253 {
		return "", false
	}
	for label := range strings.SplitSeq(v, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", false
		}
		if strings.ContainsFunc(label, func(r rune) bool { return r != '-' && (r < '0' || r > '9') && (r < 'a' || r > 'z') }) {
			return "", false
		}
	}
	return v, true
}

// Hostname checks a domain name a person typed.
func Hostname(v string) (string, error) {
	h, ok := hostname(v)
	if !ok {
		return "", fmt.Errorf("%q is not a domain name (for example shop.example.com, without https:// or a path)", v)
	}
	return h, nil
}

// ConfigFrom reads the settings; on is false when there is no edge.
func ConfigFrom(get func(string) (string, bool)) (c Config, on bool, err error) {
	text := func(name string) string { v, _ := get(name); return strings.TrimSpace(v) }
	raw := text("SELLRIGHT_DOMAIN")
	if raw == "" {
		return Config{}, false, nil
	}
	var errs []error
	if c.Domain, err = Hostname(raw); err != nil {
		errs = append(errs, fmt.Errorf("SELLRIGHT_DOMAIN: %w", err))
	}
	for name := range strings.SplitSeq(text("SELLRIGHT_STOREFRONT_DOMAINS"), ",") {
		if strings.TrimSpace(name) == "" {
			continue
		}
		h, err := Hostname(name)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("SELLRIGHT_STOREFRONT_DOMAINS: %w", err))
		case h == c.Domain:
			errs = append(errs, errors.New("SELLRIGHT_STOREFRONT_DOMAINS: the admin's domain cannot also be the storefront's"))
		case !slices.Contains(c.Storefronts, h):
			c.Storefronts = append(c.Storefronts, h)
		}
	}
	upstream := text("SELLRIGHT_STOREFRONT_UPSTREAM")
	if upstream == "" {
		upstream = defaultUpstream
	}
	if c.Upstream, err = url.Parse(upstream); err != nil || c.Upstream.Scheme != "http" && c.Upstream.Scheme != "https" || c.Upstream.Host == "" {
		errs = append(errs, errors.New("SELLRIGHT_STOREFRONT_UPSTREAM must be an http(s) address"))
	}
	switch text("SELLRIGHT_TLS") {
	case "auto":
		c.TLS = true
	case "off", "":
	default:
		errs = append(errs, errors.New("SELLRIGHT_TLS must be one of auto, off"))
	}
	c.Email, c.Directory, c.AssetDir = text("SELLRIGHT_ACME_EMAIL"), text("SELLRIGHT_ACME_DIRECTORY"), text("ASSET_DIR")
	if c.CertDir = text("SELLRIGHT_CERT_DIR"); c.TLS {
		if !filepath.IsAbs(c.CertDir) {
			errs = append(errs, errors.New("SELLRIGHT_CERT_DIR must be an absolute path when SELLRIGHT_TLS=auto"))
		}
		for _, h := range c.hosts() {
			if !strings.Contains(h, ".") || net.ParseIP(h) != nil {
				errs = append(errs, fmt.Errorf("SELLRIGHT_TLS=auto needs a public domain name; %s has none", h))
			}
		}
	}
	return c, true, errors.Join(errs...)
}

func (c Config) hosts() []string { return append([]string{c.Domain}, c.Storefronts...) }
