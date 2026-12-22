package licensing

import (
	"bufio"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

// testKey is the synthetic key both engines sign the corpora with.
func testKey() (pem string, public ed25519.PublicKey) {
	seed := sha256.Sum256([]byte("sellright engine synthetic signing seed"))
	prefix, _ := hex.DecodeString("302e020100300506032b657004220420")
	return "-----BEGIN PRIVATE KEY-----\\n" + base64.StdEncoding.EncodeToString(append(prefix, seed[:]...)) + "\\n-----END PRIVATE KEY-----",
		ed25519.NewKeyFromSeed(seed[:]).Public().(ed25519.PublicKey)
}

func testSigner(t *testing.T) *Signer {
	pem, _ := testKey()
	key := KeyFromEnv(func(name string) (string, bool) { return pem, name == "LICENSE_SIGNING_KEY" })
	s, err := NewSigner(key, 0,
		Format{V: 3, Fields: append(v2Fields(), "org", "exp_hint"), Extra: func(e Entitlement) map[string]any {
			return map[string]any{"org": "x" + e.App, "exp": 1, "tier": "weak", "exp_hint": nil}
		}},
		Format{V: 7, Fields: append([]string{"nonce"}, v2Fields()...), Extra: func(Entitlement) map[string]any {
			return map[string]any{"nonce": []any{1, map[string]string{"b": "<&>"}}}
		}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type pureInput struct {
	E struct {
		LicenseID, App, Tier, DeviceID                                     string
		Features                                                           json.RawMessage
		TTLSeconds, ExpiresAtUnix, TokenExpiresAtUnix, LicenseIssuedAtUnix *int64
		LicenseKind                                                        LicenseKind
		EntitlementStage                                                   Stage
		ConfirmationDueAtUnix                                              json.RawMessage
		EntitlementScope                                                   string
		OfferedVersions                                                    []int
	}
	At int64

	CreatedAt    int64
	ExpiresAt    *int64
	UpdatesUntil *int64
	Metadata     json.RawMessage
	Win          struct {
		LifetimeConfirmationDays, RollingTermTokenDays, FinalLifetimeExpUnix *int64
	}

	Store, Art, Rel, Sec, Sent string
	Exp                        float64
	Status, AppKey             string
	Pub                        int64
	URL, List                  string
}

func ms(v *int64) *time.Time {
	if v == nil {
		return nil
	}
	t := time.UnixMilli(*v).UTC()
	return &t
}

// TestCorpus compares every pure function with what the TypeScript engine returned for the same input
// (scripts/oracle/licensing-pure.vec.ts). Signed tokens are compared byte for byte, so each engine verifies the other's.
func TestCorpus(t *testing.T) {
	path := "testdata/pure.jsonl.gz"
	if p := os.Getenv("LICENSING_PURE_CORPUS"); p != "" {
		path = p
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var in io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		if in, err = gzip.NewReader(f); err != nil {
			t.Fatal(err)
		}
	}
	signer := testSigner(t)
	_, public := testKey()
	rules := Rules{Tiers: map[string]TierCatalog{"acme": {Aliases: map[string]string{"family": "pro", "old": "basic"}, Features: map[string][]string{"pro": {"export", "sync <b>"}, "basic": {}}}}}
	service := &Service{Deps: Deps{Rules: rules}}
	counts := map[string]int{}
	bad := 0
	lines := bufio.NewScanner(in)
	lines.Buffer(nil, 1<<24)
	for lines.Scan() {
		var row struct {
			Kind string
			In   json.RawMessage
			Out  json.RawMessage
		}
		if err := json.Unmarshal(lines.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		counts[row.Kind]++
		var x pureInput
		_ = json.Unmarshal(row.In, &x)
		word := ""
		_ = json.Unmarshal(row.In, &word)
		at := time.UnixMilli(x.At).UTC()
		var got any
		switch row.Kind {
		case "token":
			e := Entitlement{LicenseID: x.E.LicenseID, App: x.E.App, Tier: x.E.Tier, Features: x.E.Features, DeviceID: x.E.DeviceID, TTLSeconds: x.E.TTLSeconds, ExpiresAt: x.E.ExpiresAtUnix, TokenExpiresAt: x.E.TokenExpiresAtUnix,
				Kind: x.E.LicenseKind, Stage: x.E.EntitlementStage, IssuedAt: x.E.LicenseIssuedAtUnix, Scope: x.E.EntitlementScope, Offered: x.E.OfferedVersions}
			if x.E.ConfirmationDueAtUnix != nil {
				e.ConfirmationDue = &Due{}
				_ = json.Unmarshal(x.E.ConfirmationDueAtUnix, &e.ConfirmationDue.At)
			}
			token, err := signer.Sign(e, at)
			if err != nil {
				t.Fatal(err)
			}
			var theirs string
			_ = json.Unmarshal(row.Out, &theirs)
			if _, ok := VerifyToken(theirs, public); !ok {
				t.Error("a token of the other engine does not verify")
			}
			got = token
		case "lease":
			var l Lease
			if err := json.Unmarshal(row.In, &l); err != nil {
				t.Fatal(err)
			}
			if err := signer.signLease(&l); err != nil {
				t.Fatal(err)
			}
			got = *l.Signature
			_ = json.Unmarshal(row.Out, l.Signature)
			if !VerifyLease(l, public) {
				t.Error("a lease of the other engine does not verify")
			}
		case "plan":
			p := PlanLifecycle(time.UnixMilli(x.CreatedAt), ms(x.ExpiresAt), x.Metadata, at, Windows{x.Win.LifetimeConfirmationDays, x.Win.RollingTermTokenDays, x.Win.FinalLifetimeExpUnix})
			got = jsval.Fields{{Key: "licenseKind", Value: p.Kind}, {Key: "entitlementStage", Value: p.Stage}, {Key: "licenseIssuedAtUnix", Value: p.IssuedAt}, {Key: "confirmationDueAtUnix", Value: p.ConfirmationDue},
				{Key: "tokenExpiresAtUnix", Value: p.TokenExpiresAt}, {Key: "validUntil", Value: jsval.ISOOrNil(p.ValidUntil)}}
		case "link":
			got = []any{linkSignature(x.Sec, x.Store, x.Art, x.Rel, x.Exp), linkValid(x.Sec, x.Store, x.Art, x.Rel, x.Exp, x.Sent, at)}
		case "rights":
			l := License{Status: x.Status, App: x.AppKey, UpdatesUntil: ms(x.UpdatesUntil), ExpiresAt: ms(x.ExpiresAt), Metadata: x.Metadata}
			tier, features, err := rules.Unlocked(l.App, l.Metadata)
			if err != nil {
				t.Fatal(err)
			}
			var stored any = tier
			if tier == "" && metadataHasEmptyTier(l.Metadata) {
				stored = ""
			} else if tier == "" {
				stored = nil
			}
			got = []any{l.updatable(at), l.downloadable(at), l.covers(time.UnixMilli(x.Pub)), service.CanUpdateTier(l, "pro", at),
				jsval.Fields{{Key: "v", Value: 1}, {Key: "tier", Value: stored}, {Key: "features", Value: features}}}
		case "bearer":
			r := &http.Request{Header: http.Header{"Authorization": {latin1Wire(word)}}}
			if token := bearer(r); token != "" {
				got = token
			}
			if strings.HasPrefix(word, " ") || strings.ContainsAny(word, "\n ") {
				continue // not a header value that can reach either engine
			}
		case "offer":
			offered := ParseOffered(word)
			if got = []any{offered, signer.Negotiate(offered)}; offered == nil {
				got = []any{nil, 2}
			}
		case "redirect":
			var want bool
			_ = json.Unmarshal(row.Out, &want)
			ok := redirectAllowed(x.URL, x.List)
			if got = ok; want && !ok && strings.Contains(x.URL, `\`) {
				continue // stricter on purpose: browsers and libraries disagree about where such a host ends
			}
		case "storekit key":
			continue // internal/storekit
		case "hash":
			got = HashToken(word)
		case "fingerprint":
			hash, set := signer.Fingerprint()
			got = jsval.Fields{{Key: "set", Value: set}, {Key: "fingerprint", Value: hash}}
		default:
			t.Fatalf("unknown row %q", row.Kind)
		}
		b, err := jsonx.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != string(row.Out) {
			if bad++; bad <= 10 {
				t.Errorf("%s\n  in: %s\n got: %s\nwant: %s", row.Kind, row.In, b, row.Out)
			}
		}
	}
	for _, k := range []string{"token", "lease", "plan", "link", "rights", "bearer", "offer", "redirect", "hash", "fingerprint"} {
		if counts[k] == 0 {
			t.Errorf("the corpus holds no %q", k)
		}
	}
	t.Logf("%v rows compared, %d mismatches", counts, bad)
}

func latin1Wire(s string) string {
	b := []byte{}
	for _, c := range s {
		b = append(b, byte(c))
	}
	return string(b)
}

func metadataHasEmptyTier(m json.RawMessage) bool { return string(fields(m)["tier"]) == `""` }

func TestBrokenKeyIsNotNoKey(t *testing.T) {
	none, err := NewSigner("", 0)
	if err != nil {
		t.Fatal(err)
	}
	if token, err := none.Sign(Entitlement{}, time.Now()); token != "" || err != nil {
		t.Errorf("without a key: %q, %v", token, err)
	}
	broken, err := NewSigner("-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broken.Sign(Entitlement{}, time.Now()); err == nil || strings.Contains(err.Error(), "AAAA") {
		t.Errorf("with a broken key: %v", err)
	}
	if hash, set := broken.Fingerprint(); hash != "" || !set {
		t.Error("a broken key reads as configured without a hash")
	}
	for _, f := range []Format{{V: 2, Fields: v2Fields()}, {V: 3, Fields: v2Fields()[1:]}, {V: 3, Fields: append(v2Fields(), "v")}} {
		if _, err := NewSigner("", 0, f); err == nil {
			t.Errorf("format %d %v was accepted", f.V, f.Fields)
		}
	}
}
