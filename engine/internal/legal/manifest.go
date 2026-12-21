// Package legal verifies that a shopper accepted exactly the legal documents a store configured for a licensed product.
package legal

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// Document is one configured legal document.
type Document struct {
	Role      string `json:"role"`
	ID        string `json:"id"`
	Title     string `json:"title"`
	Version   string `json:"version"`
	SHA256    string `json:"sha256"`
	Path      string `json:"path"`
	PublicURL string `json:"publicUrl"`
	Treatment string `json:"treatment"` // agree | acknowledge | notice
}

// Manifest is the part of a validated legal manifest checkout uses.
type Manifest struct {
	Suite             string     `json:"suite"`
	AppKey            string     `json:"appKey"`
	AcceptanceVersion string     `json:"acceptanceVersion"`
	Documents         []Document `json:"documents"`
}

const suite = "right-suite-desktop"

var (
	sha256Shape   = regexp.MustCompile(`^[A-Fa-f0-9]{64}$`)
	appKeyShape   = regexp.MustCompile(`^[a-z][a-z0-9-]{1,63}$`)
	dateShape     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	drivePath     = regexp.MustCompile(`^[A-Za-z]:/`)
	allRoles      = []string{"license", "eula", "acceptable_use", "product_schedule", "privacy_notice", "third_party_notices"}
	checkoutRoles = allRoles[:5] // third-party notices are shown by the installer, never accepted at checkout
	ossRoles      = allRoles[4:]
)

// field is v[key] as String() shows it: an absent field reads "undefined", a null one "null".
func field(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok {
		return "undefined"
	}
	return shown(v)
}

func shown(v any) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case string:
		return v
	case bool:
		return strconv.FormatBool(v)
	case float64:
		raw, err := json.Marshal(v)
		if err != nil || v == 0 {
			return "0"
		}
		return string(raw)
	case []any:
		parts := make([]string, len(v))
		for i, x := range v {
			if x != nil {
				parts[i] = shown(x)
			}
		}
		return strings.Join(parts, ",")
	}
	return "[object Object]"
}

func nonEmpty(m map[string]any, key, name string) error {
	if s, ok := m[key].(string); !ok || jsnum.Trim(s) == "" {
		return errors.New(name + " must be a non-empty string")
	}
	return nil
}

func safePath(value, role string) error {
	p := strings.ReplaceAll(value, `\`, "/")
	if strings.HasPrefix(p, "/") || drivePath.MatchString(p) || slices.Contains(strings.Split(p, "/"), "..") || strings.Contains(p, "\x00") {
		return errors.New(role + " path must be a safe relative path with no traversal")
	}
	return nil
}

// firstError runs checks in order, so the first failure is the one reported.
func firstError(checks ...func() error) error {
	for _, c := range checks {
		if err := c(); err != nil {
			return err
		}
	}
	return nil
}

func check(ok bool, format string, args ...any) error {
	if ok {
		return nil
	}
	return fmt.Errorf(format, args...)
}

// object reads an element that must hold fields. A null element has no role to report, as in the source.
func object(v any, reading string) (map[string]any, error) {
	if v == nil {
		return nil, errors.New("Cannot read properties of null (reading '" + reading + "')")
	}
	m, _ := v.(map[string]any)
	return m, nil
}

// validate is assertLegalManifest of @rightkit/legal 0.6.4.
func validate(v any) (*Manifest, error) {
	m, isObject := v.(map[string]any)
	if _, isList := v.([]any); !isObject && !isList {
		return nil, errors.New("legal manifest must be an object")
	}
	documents, isList := m["documents"].([]any)
	err := firstError(
		func() error { return check(m["schema"] == 2.0, "legal manifest schema must be 2") },
		func() error { return check(m["suite"] == suite, "legal manifest suite must be "+suite) },
		func() error {
			return check(appKeyShape.MatchString(field(m, "appKey")), "legal manifest appKey is invalid")
		},
		func() error { return nonEmpty(m, "productName", "productName") },
		func() error { return nonEmpty(m, "licensor", "licensor") },
		func() error { return nonEmpty(m, "acceptanceVersion", "acceptanceVersion") },
		func() error {
			return check(dateShape.MatchString(field(m, "effectiveDate")), "effectiveDate must use YYYY-MM-DD")
		},
		func() error {
			p, given := m["profile"]
			return check(!given || p == "proprietary" || p == "oss", "legal manifest profile must be proprietary or oss")
		},
		func() error { return check(isList, "documents must be an array") },
	)
	if err != nil {
		return nil, err
	}
	out := &Manifest{Suite: suite, AppKey: field(m, "appKey"), AcceptanceVersion: m["acceptanceVersion"].(string)}
	roles, ids := map[string]bool{}, map[string]bool{}
	for _, raw := range documents {
		d, err := object(raw, "role")
		if err != nil {
			return nil, err
		}
		role, isText := d["role"].(string)
		if !isText || !slices.Contains(allRoles, role) {
			return nil, errors.New("unsupported document role: " + field(d, "role"))
		}
		err = firstError(
			func() error { return check(!roles[role], "duplicate document role: %s", role) },
			func() error { return nonEmpty(d, "id", role+".id") },
			func() error { return check(!ids[d["id"].(string)], "duplicate document id: %s", d["id"]) },
			func() error { return nonEmpty(d, "title", role+".title") },
			func() error { return nonEmpty(d, "version", role+".version") },
			func() error {
				return check(sha256Shape.MatchString(field(d, "sha256")), "%s sha256 must be 64 hexadecimal characters", role)
			},
			func() error { return nonEmpty(d, "path", role+".path") },
			func() error { return safePath(d["path"].(string), role) },
			func() error {
				return check(isHTTPS(field(d, "publicUrl")), "%s publicUrl must be an HTTPS URL", role)
			},
			func() error { return treatment(d, role) },
		)
		if err != nil {
			return nil, err
		}
		roles[role], ids[d["id"].(string)] = true, true
		out.Documents = append(out.Documents, Document{role, d["id"].(string), d["title"].(string), d["version"].(string), field(d, "sha256"), d["path"].(string), field(d, "publicUrl"), d["treatment"].(string)})
	}
	required := allRoles
	if m["profile"] == "oss" {
		required = ossRoles
	}
	for _, r := range required {
		if !roles[r] {
			return nil, errors.New("missing required document role: " + r)
		}
	}
	return out, validateAppendices(m["appendices"])
}

func treatment(d map[string]any, role string) error {
	switch role {
	case "privacy_notice":
		return check(d["treatment"] == "acknowledge", "privacy_notice treatment must be acknowledge, not agreement or consent")
	case "third_party_notices":
		return check(d["treatment"] == "notice", "third_party_notices treatment must be notice")
	}
	if d["treatment"] != "agree" {
		return errors.New(role + " treatment must be agree")
	}
	return check(d["material"] == true, "%s must be material", role)
}

func validateAppendices(v any) error {
	if s, isText := v.(string); isText && s != "" {
		return errors.New("appendix.id must be a non-empty string") // the source reads text as a list of characters
	} else if v == nil || isText {
		return nil
	}
	list, ok := v.([]any)
	if !ok {
		return errors.New("legal manifest appendices must be an array")
	}
	ids := map[string]bool{}
	for _, raw := range list {
		a, err := object(raw, "id")
		if err != nil {
			return err
		}
		if err := nonEmpty(a, "id", "appendix.id"); err != nil {
			return err
		}
		id := a["id"].(string)
		err = firstError(
			func() error { return check(!ids[id], "duplicate appendix id: %s", id) },
			func() error { return nonEmpty(a, "title", id+".title") },
			func() error {
				return check(sha256Shape.MatchString(field(a, "sha256")), "%s sha256 must be 64 hexadecimal characters", id)
			},
			func() error { return nonEmpty(a, "path", id+".path") },
			func() error { return safePath(a["path"].(string), "third_party_notices") },
		)
		if err != nil {
			return err
		}
		ids[id] = true
	}
	return nil
}

// isHTTPS reports whether the WHATWG URL parser accepts s as an https URL. Go's parser is stricter about some forms a
// browser repairs and looser about hosts, so the authority is read here.
func isHTTPS(s string) bool {
	s = strings.TrimFunc(s, func(r rune) bool { return r <= ' ' })
	s = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(s)
	if len(s) < 6 || !strings.EqualFold(s[:6], "https:") {
		return false
	}
	rest := strings.TrimLeft(s[6:], `/\`)
	if end := strings.IndexAny(rest, `/\?#`); end >= 0 {
		rest = rest[:end]
	}
	host := rest[strings.LastIndexByte(rest, '@')+1:]
	port := ""
	if strings.HasPrefix(host, "[") {
		end := strings.IndexByte(host, ']')
		if end < 0 {
			return false
		}
		a, err := netip.ParseAddr(host[1:end])
		if err != nil || !a.Is6() || a.Zone() != "" || (host[end+1:] != "" && host[end+1] != ':') {
			return false
		}
		port = strings.TrimPrefix(host[end+1:], ":")
	} else {
		host, port, _ = strings.Cut(host, ":")
		if !validHost(host) {
			return false
		}
	}
	if port == "" {
		return true
	}
	n, err := strconv.ParseUint(port, 10, 64)
	return err == nil && port[0] != '+' && n <= math.MaxUint16
}

func validHost(host string) bool {
	host, err := url.PathUnescape(host)
	if err != nil || host == "" || strings.ContainsFunc(host, func(r rune) bool { return r <= ' ' || r == 0x7F || strings.ContainsRune(`#%/:<>?@[\]^|`, r) }) {
		return false
	}
	labels := strings.Split(strings.TrimSuffix(host, "."), ".")
	numeric := func(l string) (uint64, bool, bool) { // value, looks like a number, is one
		digits := l != "" && strings.Trim(l, "0123456789") == ""
		base, body := 10, l
		switch {
		case len(l) > 1 && l[0] == '0' && (l[1] == 'x' || l[1] == 'X'):
			base, body = 16, l[2:]
		case len(l) > 1 && l[0] == '0':
			base, body = 8, l[1:]
		}
		if body == "" {
			return 0, true, true
		}
		n, err := strconv.ParseUint(body, base, 64)
		return n, digits || err == nil, err == nil && !strings.ContainsAny(body, "+_")
	}
	last := labels[len(labels)-1]
	if _, looks, _ := numeric(last); !looks || last == "" {
		return true
	}
	// A host whose last label is a number is an IPv4 address or invalid.
	if len(labels) > 4 {
		return false
	}
	for i, l := range labels {
		n, _, ok := numeric(l)
		limit := uint64(255)
		if i == len(labels)-1 {
			limit = 1<<(8*uint(5-len(labels))) - 1
		}
		if !ok || l == "" || n > limit {
			return false
		}
	}
	return true
}

// ManifestForApp returns the manifest a store configured for a product under store.config.legalManifests, or nil when
// the product has not opted in and needs no acceptance. A malformed entry is an error, never "not opted in": licensed
// software must not be sold without a provable acceptance.
func ManifestForApp(config json.RawMessage, appKey string) (*Manifest, error) {
	var v any
	if err := json.Unmarshal(config, &v); err != nil {
		return nil, errors.New("store configuration is unreadable")
	}
	c, _ := v.(map[string]any)
	manifests, _ := c["legalManifests"].(map[string]any)
	entry := manifests[appKey]
	if entry == nil {
		return nil, nil
	}
	m, err := validate(entry)
	if err != nil {
		return nil, err
	}
	if fields, _ := entry.(map[string]any); fields["appKey"] != appKey { // compared unconverted: ["app"] reads as "app"
		return nil, fmt.Errorf(`legal manifest for "%s" declares mismatched appKey "%s"`, appKey, m.AppKey)
	}
	return m, nil
}
