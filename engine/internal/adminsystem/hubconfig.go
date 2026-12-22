package adminsystem

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// HubTarget is a server whose admin sessions this hub keeps for browsers. Destinations, client ids and secrets come from
// configuration alone; no request ever names a URL.
type HubTarget struct{ ID, Label, Origin, ClientID, ClientSecret string }

// HubKey is one vault key. The highest version seals; every listed version opens.
type HubKey struct {
	Version int
	Key     []byte
}

// Hub is the saved-account broker (#355, phase 2): HUB_ORIGIN, HUB_TARGETS and HUB_VAULT_KEYS, all three or nothing.
type Hub struct {
	Origin  string
	Targets []HubTarget
	Keys    []HubKey
	// Client reaches the targets. It must not follow redirects: a redirect from a target is an upstream failure.
	Client *http.Client
}

var hubID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{2,63}$`)

// bareOrigin is scheme://host[:port] and nothing else: https, or http on localhost outside production.
func bareOrigin(raw string, production bool) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	local := host == "localhost" || host == "127.0.0.1"
	if !(u.Scheme == "https" || !production && local && u.Scheme == "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || (u.Path != "" && u.Path != "/") {
		return "", false
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	origin := u.Scheme + "://" + host
	if port := u.Port(); port != "" && !(u.Scheme == "https" && port == "443") && !(u.Scheme == "http" && port == "80") {
		origin += ":" + port
	}
	return origin, strings.TrimSuffix(raw, "/") == origin
}

// ParseHub reads the three settings. It returns nil when the hub is off, and an error naming the setting (never its value) when
// one is malformed.
func ParseHub(origin, targets, keys string, production bool, client *http.Client) (*Hub, error) {
	list, err := parseTargets(targets, production)
	if err != nil {
		return nil, err
	}
	ks, err := parseKeys(keys)
	if err != nil {
		return nil, err
	}
	if origin == "" || len(list) == 0 || len(ks) == 0 {
		return nil, nil
	}
	o, ok := bareOrigin(origin, production)
	if !ok {
		return nil, errors.New("HUB_ORIGIN must be a bare https origin (scheme://host[:port], no path)")
	}
	return &Hub{Origin: o, Targets: list, Keys: ks, Client: client}, nil
}

func parseTargets(raw string, production bool) ([]HubTarget, error) {
	if raw == "" {
		return nil, nil
	}
	var list []map[string]any
	var any_ any
	if json.Unmarshal([]byte(raw), &any_) != nil {
		return nil, errors.New("HUB_TARGETS is not valid JSON")
	}
	arr, ok := any_.([]any)
	if !ok {
		return nil, errors.New("HUB_TARGETS must be a JSON array")
	}
	for _, e := range arr {
		m, _ := e.(map[string]any)
		list = append(list, m)
	}
	var out []HubTarget
	for i, m := range list {
		str := func(k string) (string, bool) { v, ok := m[k].(string); return v, ok }
		id, ok := str("id")
		if !ok || !hubID.MatchString(id) || slices.ContainsFunc(out, func(t HubTarget) bool { return t.ID == id }) {
			return nil, fmt.Errorf("HUB_TARGETS[%d].id is missing, malformed or repeated", i)
		}
		label, ok := str("label")
		if !ok || strings.TrimSpace(label) == "" || len([]rune(label)) > 80 {
			return nil, fmt.Errorf("HUB_TARGETS[%d].label must be 1-80 characters", i)
		}
		origin, _ := str("origin")
		o, ok := bareOrigin(origin, production)
		if !ok {
			return nil, fmt.Errorf("HUB_TARGETS[%d].origin must be a bare https origin", i)
		}
		cid, ok := str("clientId")
		if !ok || !hubID.MatchString(cid) {
			return nil, fmt.Errorf("HUB_TARGETS[%d].clientId is missing or malformed", i)
		}
		secret, ok := str("clientSecret")
		if !ok || len(secret) < 32 || len(secret) > 256 {
			return nil, fmt.Errorf("HUB_TARGETS[%d].clientSecret must be 32-256 characters", i)
		}
		out = append(out, HubTarget{id, strings.TrimSpace(label), o, cid, secret})
	}
	return out, nil
}

var vaultKey = regexp.MustCompile(`^\s*(\d{1,6}):([A-Za-z0-9+/]{43}=)\s*$`)

func parseKeys(raw string) ([]HubKey, error) {
	if raw == "" {
		return nil, nil
	}
	var out []HubKey
	for i, part := range strings.Split(raw, ",") {
		m := vaultKey.FindStringSubmatch(part)
		if m == nil {
			return nil, fmt.Errorf("HUB_VAULT_KEYS[%d] must be <version>:<base64 of 32 bytes>", i)
		}
		key, err := base64.StdEncoding.DecodeString(m[2])
		if err != nil || len(key) != 32 {
			return nil, fmt.Errorf("HUB_VAULT_KEYS[%d] must be <version>:<base64 of 32 bytes>", i)
		}
		v, _ := strconv.Atoi(m[1])
		out = append(out, HubKey{v, key})
	}
	for i, k := range out {
		if slices.ContainsFunc(out[i+1:], func(o HubKey) bool { return o.Version == k.Version }) {
			return nil, errors.New("HUB_VAULT_KEYS versions must be unique")
		}
	}
	slices.SortFunc(out, func(a, b HubKey) int { return a.Version - b.Version })
	return out, nil
}

// Sealed is a vault value as it is stored: AES-256-GCM, a random 96-bit IV, the key's version. The associated data binds the
// ciphertext to its row, so a value copied to another row does not open.
type Sealed struct {
	V   int    `json:"v"`
	IV  string `json:"iv"`
	CT  string `json:"ct"`
	Tag string `json:"tag"`
}

func gcm(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func (h *Hub) seal(plain, aad string) (Sealed, error) {
	k := h.Keys[len(h.Keys)-1]
	g, err := gcm(k.Key)
	if err != nil {
		return Sealed{}, err
	}
	iv := make([]byte, 12)
	_, _ = rand.Read(iv)
	out := g.Seal(nil, iv, []byte(plain), []byte(aad))
	n := len(out) - g.Overhead()
	return Sealed{k.Version, base64.StdEncoding.EncodeToString(iv), base64.StdEncoding.EncodeToString(out[:n]), base64.StdEncoding.EncodeToString(out[n:])}, nil
}

func (h *Hub) open(s Sealed, aad string) (string, error) {
	i := slices.IndexFunc(h.Keys, func(k HubKey) bool { return k.Version == s.V })
	if i < 0 {
		return "", errors.New("hub vault key version not available")
	}
	g, err := gcm(h.Keys[i].Key)
	if err != nil {
		return "", err
	}
	iv, e1 := base64.StdEncoding.DecodeString(s.IV)
	ct, e2 := base64.StdEncoding.DecodeString(s.CT)
	tag, e3 := base64.StdEncoding.DecodeString(s.Tag)
	if e1 != nil || e2 != nil || e3 != nil || len(iv) != 12 {
		return "", errors.New("hub vault value is malformed")
	}
	plain, err := g.Open(nil, iv, append(ct, tag...), []byte(aad))
	return string(plain), err
}

func sha256Hex(v string) string { h := sha256.Sum256([]byte(v)); return hex.EncodeToString(h[:]) }

func s256(verifier string) string {
	h := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

func randomURLToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func randomUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func equalText(a, b string) bool {
	return len(a) == len(b) && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (h *Hub) target(id string) *HubTarget {
	if i := slices.IndexFunc(h.Targets, func(t HubTarget) bool { return t.ID == id }); i >= 0 {
		return &h.Targets[i]
	}
	return nil
}

func (h *Hub) callbackURI(targetID string) string { return h.Origin + "/v1/hub/callback/" + targetID }

// formEncode is URLSearchParams.toString: spaces are plus signs, and only letters, digits and *-._ stay as they are.
func formEncode(pairs ...[2]string) string {
	enc := func(s string) string {
		var b strings.Builder
		for _, c := range []byte(s) {
			switch {
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', strings.IndexByte("*-._", c) >= 0:
				b.WriteByte(c)
			case c == ' ':
				b.WriteByte('+')
			default:
				fmt.Fprintf(&b, "%%%02X", c)
			}
		}
		return b.String()
	}
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = enc(p[0]) + "=" + enc(p[1])
	}
	return strings.Join(parts, "&")
}
