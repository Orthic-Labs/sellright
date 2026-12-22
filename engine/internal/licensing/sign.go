package licensing

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

// A signed entitlement token is base64url(payload) + "." + base64url(Ed25519 signature of those payload bytes). Apps in
// customers' hands verify it offline, without asking this server.
//
// Version 2 is frozen. Its claims are written in the order below; an optional claim that is absent is left out, never
// written as null. A new claim may only be appended at the end, and only as optional. Anything else is a new version,
// and a client gets a version above 2 only when it says it reads it.
func v2Fields() []string {
	return []string{"v", "id", "app", "tier", "features", "device_id", "iat", "exp",
		"license_kind", "entitlement_stage", "license_issued_at", "confirmation_due_at", "entitlement_scope"}
}

// Format is a token version above 2.
type Format struct {
	V      int
	Fields []string // the order the claims are signed in; it must carry every claim of version 2
	// Extra adds claims. One that names a version 2 claim is ignored: a client must not get weaker claims by asking for
	// a newer version.
	Extra func(Entitlement) map[string]any
}

// Entitlement is what one token says. Pointers that are nil leave their claim out.
type Entitlement struct {
	LicenseID, App, Tier string
	Features             json.RawMessage // a JSON list; nil is empty
	DeviceID             string
	TTLSeconds           *int64 // nil: the signer's default
	// ExpiresAt is the licence's own end. It caps the token, which would otherwise keep a finished trial working offline.
	ExpiresAt *int64
	// TokenExpiresAt is an exact end planned by PlanLifecycle; it overrides both of the above.
	TokenExpiresAt  *int64
	Kind            LicenseKind
	Stage           Stage
	IssuedAt        *int64
	ConfirmationDue *Due
	Scope           string // "mobile" or "full"
	Offered         []int  // token versions the client reads
}

// Due is the confirmation_due_at claim, which can be present and null.
type Due struct{ At *int64 }

// Signer signs tokens and leases. Without a key it signs nothing, and callers leave the token out of their answer.
type Signer struct {
	key     ed25519.PrivateKey
	broken  error // the configured key cannot be used: signing fails, which is not the same as having no key
	ttl     int64
	formats map[int]Format
}

const defaultTokenTTL = 7 * 86_400

// NewSigner reads a PKCS#8 PEM key; "" is no key. ttlSeconds 0 is seven days: that is how long a refunded licence keeps
// working offline.
func NewSigner(keyPEM string, ttlSeconds int64, formats ...Format) (*Signer, error) {
	s := &Signer{ttl: ttlSeconds, formats: map[int]Format{2: {V: 2, Fields: v2Fields()}}}
	if s.ttl == 0 {
		s.ttl = defaultTokenTTL
	}
	if s.ttl < 0 {
		return nil, errors.New("ENTITLEMENT_TTL_SECONDS must be positive")
	}
	for _, f := range formats {
		switch _, taken := s.formats[f.V]; {
		case f.V <= 2:
			return nil, errors.New("signed format version must be an integer > 2 (v:2 is frozen)")
		case taken:
			return nil, fmt.Errorf("signed format v:%d is already registered", f.V)
		}
		seen := map[string]bool{}
		for _, k := range f.Fields {
			if seen[k] {
				return nil, errors.New("signed format fieldOrder has duplicates")
			}
			seen[k] = true
		}
		if missing := slices.DeleteFunc(v2Fields(), func(k string) bool { return seen[k] }); len(missing) > 0 {
			return nil, fmt.Errorf("signed format v:%d must carry every v:2 claim; missing: %s", f.V, strings.Join(missing, ", "))
		}
		f.Fields = slices.Clone(f.Fields)
		s.formats[f.V] = f
	}
	if keyPEM == "" {
		return s, nil
	}
	s.key, s.broken = parseKey(keyPEM)
	return s, nil
}

func parseKey(text string) (ed25519.PrivateKey, error) {
	bad := errors.New("the licence signing key is not a PKCS#8 PEM Ed25519 key") // never the parser's text: it can quote the key
	block, _ := pem.Decode([]byte(text))
	if block == nil {
		return nil, bad
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := k.(ed25519.PrivateKey)
	if err != nil || !ok {
		return nil, bad
	}
	return key, nil
}

// KeyFromEnv returns the PEM named by LICENSE_SIGNING_KEY, where "\n" may be spelled out, or else by the file in
// LICENSE_SIGNING_KEY_FILE. A file that cannot be read counts as no key.
func KeyFromEnv(get func(string) (string, bool)) string {
	if v, _ := get("LICENSE_SIGNING_KEY"); v != "" {
		return strings.ReplaceAll(v, `\n`, "\n")
	}
	if path, _ := get("LICENSE_SIGNING_KEY_FILE"); path != "" {
		if b, err := os.ReadFile(path); err == nil {
			return string(b)
		}
	}
	return ""
}

// Versions lists the token versions this signer writes.
func (s *Signer) Versions() []int {
	var out []int
	for v := range s.formats {
		out = append(out, v)
	}
	slices.Sort(out)
	return out
}

// Fingerprint identifies the key without revealing it: the SHA-256 of its public half. configured is true and hash ""
// when a key is set but cannot be used.
func (s *Signer) Fingerprint() (hash string, configured bool) {
	if s.key == nil {
		return "", s.broken != nil
	}
	der, err := x509.MarshalPKIXPublicKey(s.key.Public())
	if err != nil {
		return "", true
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:]), true
}

var offeredVersion = regexp.MustCompile(`^[0-9]{1,6}$`)

// ParseOffered reads the x-entitlement-versions header ("2,3"). Anything unreadable is ignored.
func ParseOffered(header string) []int {
	var out []int
	for _, p := range strings.Split(header, ",") {
		if p = jsnum.Trim(p); offeredVersion.MatchString(p) {
			n, _ := strconv.Atoi(p)
			out = append(out, n)
		}
	}
	return out
}

// Negotiate returns the highest version both sides read; 2 when there is no other.
func (s *Signer) Negotiate(offered []int) int {
	best := 2
	for _, v := range offered {
		if _, ok := s.formats[v]; ok && v > best {
			best = v
		}
	}
	return best
}

// Sign returns the token, or "" when no key is configured.
func (s *Signer) Sign(e Entitlement, now time.Time) (string, error) {
	if s.key == nil {
		return "", s.broken
	}
	payload, err := s.payload(e, now)
	if err != nil {
		return "", err
	}
	return b64(payload) + "." + b64(ed25519.Sign(s.key, payload)), nil
}

func (s *Signer) payload(e Entitlement, now time.Time) ([]byte, error) {
	v := s.Negotiate(e.Offered)
	format := s.formats[v]
	issued := unix(now)
	expires := issued + s.ttl
	if e.TTLSeconds != nil {
		expires = issued + *e.TTLSeconds
	}
	if e.ExpiresAt != nil {
		expires = min(expires, *e.ExpiresAt)
	}
	if e.TokenExpiresAt != nil {
		expires = *e.TokenExpiresAt
	}
	features := e.Features
	if features == nil {
		features = json.RawMessage("[]")
	}
	claims := map[string]any{}
	if format.Extra != nil {
		claims = format.Extra(e)
	}
	all := map[string]any{}
	for k, x := range claims {
		if !slices.Contains(v2Fields(), k) {
			all[k] = x
		}
	}
	all["v"], all["id"], all["app"], all["tier"], all["features"], all["device_id"], all["iat"], all["exp"] = v, e.LicenseID, e.App, e.Tier, features, e.DeviceID, issued, expires
	if e.Kind != "" {
		all["license_kind"] = e.Kind
	}
	if e.Stage != "" {
		all["entitlement_stage"] = e.Stage
	}
	if e.IssuedAt != nil {
		all["license_issued_at"] = *e.IssuedAt
	}
	if e.ConfirmationDue != nil {
		all["confirmation_due_at"] = e.ConfirmationDue.At
	}
	if e.Scope != "" {
		all["entitlement_scope"] = e.Scope
	}
	var ordered jsval.Fields
	for _, k := range format.Fields {
		if x, ok := all[k]; ok {
			ordered.Add(k, x)
		}
	}
	return ordered.MarshalJSON()
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// VerifyToken returns the payload of a token signed by key. The app's own verifier is the real gate; this one is for
// checks on the server.
func VerifyToken(token string, key ed25519.PublicKey) (json.RawMessage, bool) {
	head, tail, ok := strings.Cut(token, ".")
	if !ok || head == "" {
		return nil, false
	}
	payload, err1 := base64.RawURLEncoding.DecodeString(head)
	signature, err2 := base64.RawURLEncoding.DecodeString(tail)
	if err1 != nil || err2 != nil || !ed25519.Verify(key, payload, signature) || !json.Valid(payload) {
		return nil, false
	}
	return payload, true
}

// Lease is a device's renewable right to use the app. The signature covers everything but Entitlement, which is a
// signed token of its own. The fields are in the order they are sent.
type Lease struct {
	LeaseID      string  `json:"leaseId"`
	DeviceIDHash string  `json:"deviceIdHash"`
	Pool         *string `json:"pool"`
	IssuedAt     string  `json:"issuedAt"`
	ExpiresAt    string  `json:"expiresAt"`
	GraceSeconds int64   `json:"graceSeconds"`
	Generation   int64   `json:"generation"`
	Scope        string  `json:"entitlementScope,omitempty"`
	Entitlement  *string `json:"entitlement"`
	Signature    *string `json:"signature"`
}

// canonicalLease is the text a lease's signature covers. Verifiers rebuild it, so its bytes are part of the format.
func canonicalLease(l Lease) ([]byte, error) {
	f := jsval.Fields{{Key: "leaseId", Value: l.LeaseID}, {Key: "deviceIdHash", Value: l.DeviceIDHash}, {Key: "pool", Value: l.Pool}, {Key: "issuedAt", Value: l.IssuedAt},
		{Key: "expiresAt", Value: l.ExpiresAt}, {Key: "graceSeconds", Value: l.GraceSeconds}, {Key: "generation", Value: l.Generation}}
	if l.Scope != "" {
		f.Add("entitlementScope", l.Scope)
	}
	return jsonx.Marshal(f)
}

// signLease fills in the signature; it stays nil without a key.
func (s *Signer) signLease(l *Lease) error {
	if s.key == nil {
		return s.broken
	}
	text, err := canonicalLease(*l)
	if err != nil {
		return err
	}
	signature := b64(ed25519.Sign(s.key, text))
	l.Signature = &signature
	return nil
}

// VerifyLease checks a lease's signature.
func VerifyLease(l Lease, key ed25519.PublicKey) bool {
	if l.Signature == nil {
		return false
	}
	text, err1 := canonicalLease(l)
	signature, err2 := base64.RawURLEncoding.DecodeString(*l.Signature)
	return err1 == nil && err2 == nil && ed25519.Verify(key, text, signature)
}
