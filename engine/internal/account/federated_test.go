package account

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

var testKey = sync.OnceValue(func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
})

// issuer serves the key sets of Google and Apple: the test key under the id k1.
type issuer struct {
	mu    sync.Mutex
	down  bool
	asked []string
}

func (f *issuer) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, r.URL.String())
	if f.down {
		return nil, errors.New("down")
	}
	k := testKey()
	body, _ := json.Marshal(map[string]any{"keys": []map[string]string{{"kid": "k1", "use": "sig", "n": part(k.N.Bytes()), "e": part(big.NewInt(int64(k.E)).Bytes())}}})
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(body))), Header: http.Header{}}, nil
}

func (f *issuer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.asked)
}

func part(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// sign makes a Google token; claims and head override the usual members.
func sign(claims, head map[string]any) string {
	c := map[string]any{"iss": "https://accounts.google.com", "aud": "client", "sub": "s1", "email": "a@gmail.com", "email_verified": true, "exp": time.Now().Add(time.Hour).Unix()}
	h := map[string]any{"alg": "RS256", "kid": "k1"}
	for k, v := range claims {
		c[k] = v
	}
	for k, v := range head {
		h[k] = v
	}
	hj, _ := json.Marshal(h)
	cj, _ := json.Marshal(c)
	body := part(hj) + "." + part(cj)
	sum := sha256.Sum256([]byte(body))
	sig, err := rsa.SignPKCS1v15(rand.Reader, testKey(), crypto.SHA256, sum[:])
	if err != nil {
		panic(err)
	}
	return body + "." + part(sig)
}

func verifier(f *issuer) *Service {
	return &Service{Deps: Deps{HTTP: &http.Client{Transport: f}}, google: keyCache{careful: true}}
}

func TestGoogleTokenIsCheckedHere(t *testing.T) {
	f := &issuer{}
	s := verifier(f)
	good := sign(map[string]any{"hd": " Corp.example ", "given_name": "Ann", "family_name": "One", "nonce": "n"}, nil)
	for _, token := range []string{good, sign(map[string]any{"iss": "accounts.google.com"}, nil)} {
		i, err := s.verifyGoogle(t.Context(), token, "client")
		if err != nil || i == nil || i.subject != "s1" || i.email != "a@gmail.com" || !i.verified {
			t.Fatalf("an honest token: %+v %v", i, err)
		}
	}
	if i, _ := s.verifyGoogle(t.Context(), good, "client"); i.domain != "corp.example" || *i.firstName != "Ann" || *i.lastName != "One" || i.nonce != "n" {
		t.Errorf("claims: %+v", i)
	}
	if i, _ := s.verifyGoogle(t.Context(), sign(map[string]any{"email_verified": false}, nil), "client"); i == nil || i.verified {
		t.Errorf("an unverified address: %+v", i)
	}
	parts := strings.Split(good, ".")
	other := strings.Split(sign(map[string]any{"sub": "victim"}, nil), ".")
	mac := hmac.New(sha256.New, testKey().N.Bytes())
	hs := strings.Split(sign(nil, map[string]any{"alg": "HS256"}), ".")
	mac.Write([]byte(hs[0] + "." + hs[1]))
	for name, token := range map[string]string{
		"forged signature":  parts[0] + "." + other[1] + "." + parts[2],
		"no signature":      parts[0] + "." + parts[1] + ".",
		"two parts":         parts[0] + "." + parts[1],
		"not a token":       strings.Repeat("a", 40),
		"wrong issuer":      sign(map[string]any{"iss": "https://appleid.apple.com"}, nil),
		"wrong audience":    sign(map[string]any{"aud": "another"}, nil),
		"audience list":     sign(map[string]any{"aud": []string{"client"}}, nil),
		"expired":           sign(map[string]any{"exp": time.Now().Add(-time.Minute).Unix()}, nil),
		"no expiry":         sign(map[string]any{"exp": nil}, nil),
		"expiry as text":    sign(map[string]any{"exp": "9999999999"}, nil),
		"no subject":        sign(map[string]any{"sub": ""}, nil),
		"no address":        sign(map[string]any{"email": nil}, nil),
		"alg none":          sign(nil, map[string]any{"alg": "none"}),
		"HMAC over the key": hs[0] + "." + hs[1] + "." + part(mac.Sum(nil)),
		"no key id":         sign(nil, map[string]any{"kid": nil}),
		"unknown key id":    sign(nil, map[string]any{"kid": "k2"}),
	} {
		if i, err := s.verifyGoogle(t.Context(), token, "client"); i != nil || err != nil {
			t.Errorf("%s: %+v %v", name, i, err)
		}
	}
	if i, _ := s.verifyGoogle(t.Context(), good, ""); i != nil {
		t.Error("no client id")
	}
	if f.count() != 1 || f.asked[0] != "https://www.googleapis.com/oauth2/v3/certs" {
		t.Errorf("downloads: %v", f.asked)
	}
}

func TestSigningKeysAreNotDownloadedForEveryForgedKeyID(t *testing.T) {
	f := &issuer{}
	s := verifier(f)
	ask := func(kid string, downloads int) {
		t.Helper()
		if _, err := s.verifyGoogle(t.Context(), sign(nil, map[string]any{"kid": kid}), "client"); err != nil {
			t.Fatal(err)
		}
		if f.count() != downloads {
			t.Fatalf("%s: %d downloads, want %d", kid, f.count(), downloads)
		}
	}
	ask("k1", 1)
	for range 20 {
		ask("forged", 1)
	}
	s.google.tried = time.Now().Add(-unknownKeyGap) // a key may have been added since
	ask("forged", 2)
	ask("forged", 2)
	ask("k1", 2)
	s.google.at = time.Now().Add(-time.Hour)
	ask("k1", 3)
}

func TestKeyOutageIsNotABadToken(t *testing.T) {
	f := &issuer{down: true}
	s := verifier(f)
	token := sign(nil, nil)
	down := func(token string) {
		t.Helper()
		i, err := s.verifyGoogle(t.Context(), token, "client")
		var e *httpx.Error
		if i != nil || !errors.As(err, &e) || e.Status != 502 || e.Code != "UPSTREAM_UNAVAILABLE" || strings.Contains(e.Error(), token) {
			t.Fatalf("%+v %v", i, err)
		}
	}
	down(token)
	down(token)
	if f.count() != 1 {
		t.Fatalf("%d downloads during an outage", f.count())
	}
	f.down, s.google.tried = false, time.Now().Add(-failedKeyGap)
	if i, err := s.verifyGoogle(t.Context(), token, "client"); i == nil || err != nil {
		t.Fatal(i, err)
	}
	f.down, s.google.tried = true, time.Now().Add(-unknownKeyGap)
	down(sign(nil, map[string]any{"kid": "k2"}))
	if i, err := s.verifyGoogle(t.Context(), token, "client"); i == nil || err != nil {
		t.Fatal("a cached key stopped working:", i, err)
	}
}

func TestSignInNonce(t *testing.T) {
	db, owner := testdb.Open(t, "4"), testdb.Owner(t)
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg, err := auth.ConfigFromLookup(func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	limits, err := ratelimit.ConfigFromLookup(func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	stored := map[bool]*stores.Store{}
	for _, required := range []bool{false, true} {
		slug, config := "account-nonce", `{"googleClientId":"client","auth":{"appleClientId":"app"}}`
		if required {
			slug, config = "account-nonce-required", `{"googleClientId":"client","auth":{"appleClientId":"app","requireNonce":true}}`
		}
		stored[required] = &stores.Store{ID: testdb.Store(t, owner, slug, config), Slug: slug, Config: json.RawMessage(config)}
	}
	var st *stores.Store
	locker := locks.New(db)
	s, err := New(Config{}, Deps{DB: db, StoreFor: func(*http.Request) (*stores.Store, error) { return st, nil }, Auth: auth.New(cfg, db, quiet), Gate: auth.NewPasswordGate(),
		Limiter: ratelimit.New(limits, db), ClientIP: limits.ClientIP, Locker: locker, Loyalty: loyalty.New(locker, func(context.Context, *tenancy.Tx, loyalty.PointsMail) error { return nil }),
		HTTP: &http.Client{Transport: &issuer{}}, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	const nonce, other = "nonce-of-this-browser", "nonce-of-another-one"
	for _, p := range []struct {
		name, field, code string
		handler           func(http.ResponseWriter, *http.Request) error
		claims            map[string]any
	}{
		{"google", "credential", "GOOGLE_TOKEN_INVALID", s.Google, nil},
		{"apple", "identityToken", "APPLE_TOKEN_INVALID", s.Apple, map[string]any{"iss": appleIssuer, "aud": "app", "email": "a@icloud.com"}},
	} {
		for _, c := range []struct {
			name, sent, claim string
			required, in      bool
		}{
			{"neither", "", "", false, true},
			{"only the token's", "", nonce, false, true},
			{"match", nonce, nonce, false, true},
			{"mismatch", nonce, other, false, false},
			{"sent, none in the token", nonce, "", false, false},
			{"required, match", nonce, nonce, true, true},
			{"required, mismatch", nonce, other, true, false},
			{"required, not sent", "", nonce, true, false},
			{"required, none at all", "", "", true, false},
			{"required, none in the token", nonce, "", true, false},
		} {
			t.Run(p.name+"/"+c.name, func(t *testing.T) {
				st = stored[c.required]
				claims := map[string]any{}
				for k, v := range p.claims {
					claims[k] = v
				}
				if c.claim != "" {
					claims["nonce"] = c.claim
				}
				body := map[string]string{p.field: sign(claims, nil)}
				if c.sent != "" {
					body["nonce"] = c.sent
				}
				raw, _ := json.Marshal(body)
				r := httptest.NewRequest("POST", "/", strings.NewReader(string(raw)))
				r.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				err := p.handler(w, r)
				var e *httpx.Error
				switch {
				case c.in && (err != nil || w.Code != 200):
					t.Errorf("refused: %d %v %s", w.Code, err, w.Body)
				case !c.in && (!errors.As(err, &e) || e.Status != 401 || e.Code != p.code):
					t.Errorf("want %s: %d %v %s", p.code, w.Code, err, w.Body)
				}
			})
		}
	}
}
