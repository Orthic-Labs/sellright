package accounttest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/crypto/scrypt"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
)

// Every key here is made for the run.

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

var appleKey = sync.OnceValue(func() *rsa.PrivateKey { return must(rsa.GenerateKey(rand.Reader, 2048)) })

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func appleKeySet() string {
	k := appleKey()
	return string(must(json.Marshal(M{"keys": []M{{"kty": "RSA", "kid": "k-enc", "use": "enc", "alg": "RS256", "n": "AQAB", "e": "AQAB"},
		{"kty": "RSA", "kid": "k1", "use": "sig", "alg": "RS256", "n": b64(k.N.Bytes()), "e": b64(big.NewInt(int64(k.E)).Bytes())}}})))
}

// appleToken signs an identity token. claims override the usual ones; head overrides the header.
func appleToken(claims, head M) string {
	c := M{"iss": "https://appleid.apple.com", "aud": "com.example.app", "exp": time.Now().Add(time.Hour).Unix(), "email_verified": true}
	h := M{"alg": "RS256", "kid": "k1"}
	for k, v := range claims {
		c[k] = v
	}
	for k, v := range head {
		h[k] = v
	}
	body := b64(must(json.Marshal(h))) + "." + b64(must(json.Marshal(c)))
	sum := sha256.Sum256([]byte(body))
	return body + "." + b64(must(rsa.SignPKCS1v15(rand.Reader, appleKey(), crypto.SHA256, sum[:])))
}

// googleToken is a credential for which the fake answers with the claims.
func googleToken(claims M) string {
	c := M{"aud": "google-client", "email_verified": "true"}
	for k, v := range claims {
		c[k] = v
	}
	return googleAnswer(200, string(must(json.Marshal(c))))
}

func googleAnswer(status int, body string) string {
	return string(must(json.Marshal(M{"Status": status, "Body": body})))
}

const password = "correct horse battery"

// hashes of password in every stored form.
var hashes = sync.OnceValue(func() map[string]string {
	salt := []byte("0123456789abcdef")
	return map[string]string{"argon2": auth.HashPassword(password), "bcrypt": string(must(bcrypt.GenerateFromPassword([]byte(password), 5))),
		"scrypt": fmt.Sprintf("scrypt$%x$%x", salt, must(scrypt.Key([]byte(password), salt, 16384, 8, 1, 64)))}
})

// ── a software authenticator ──

func head(major byte, n int) []byte {
	switch {
	case n < 24:
		return []byte{major<<5 | byte(n)}
	case n < 256:
		return []byte{major<<5 | 24, byte(n)}
	}
	return []byte{major<<5 | 25, byte(n >> 8), byte(n)}
}

type pair struct{ k, v any }

func cbor(v any) []byte {
	switch x := v.(type) {
	case int:
		if x < 0 {
			return head(1, -1-x)
		}
		return head(0, x)
	case string:
		return append(head(3, len(x)), x...)
	case []byte:
		return append(head(2, len(x)), x...)
	case []pair:
		out := head(5, len(x))
		for _, p := range x {
			out = append(append(out, cbor(p.k)...), cbor(p.v)...)
		}
		return out
	}
	panic("cbor")
}

type authenticator struct {
	id   []byte
	cose []byte
	sign func(data []byte) []byte
}

func newAuthenticator(kind string) authenticator {
	a := authenticator{id: must(randomBytes(32))}
	switch kind {
	case "es256":
		k := must(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
		point := must(k.PublicKey.Bytes())
		a.cose = cbor([]pair{{1, 2}, {3, -7}, {-1, 1}, {-2, point[1:33]}, {-3, point[33:]}})
		a.sign = func(d []byte) []byte { sum := sha256.Sum256(d); return must(ecdsa.SignASN1(rand.Reader, k, sum[:])) }
	case "rs256":
		k := appleKey()
		a.cose = cbor([]pair{{1, 3}, {3, -257}, {-1, k.N.Bytes()}, {-2, big.NewInt(int64(k.E)).Bytes()}})
		a.sign = func(d []byte) []byte {
			sum := sha256.Sum256(d)
			return must(rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, sum[:]))
		}
	case "eddsa":
		pub, k, err := ed25519.GenerateKey(rand.Reader)
		must(0, err)
		a.cose = cbor([]pair{{1, 1}, {3, -8}, {-1, 6}, {-2, []byte(pub)}})
		a.sign = func(d []byte) []byte { return ed25519.Sign(k, d) }
	case "mldsa":
		k := must(mldsa.GenerateKey(mldsa.MLDSA44()))
		a.cose = cbor([]pair{{1, 7}, {3, -48}, {-1, k.PublicKey().Bytes()}})
		a.sign = func(d []byte) []byte { return must(k.Sign(rand.Reader, d, crypto.Hash(0))) }
	default:
		panic(kind)
	}
	return a
}

func randomBytes(n int) ([]byte, error) { b := make([]byte, n); _, err := rand.Read(b); return b, err }

// authenticators are made once, so that every arm registers the same keys.
var authenticators = sync.OnceValue(func() map[string]authenticator {
	out := map[string]authenticator{}
	for _, k := range []string{"es256", "rs256", "eddsa", "mldsa"} {
		out[k] = newAuthenticator(k)
	}
	return out
})

// ceremony is what a browser does with options. Zero fields mean the honest value.
type ceremony struct {
	challenge, origin, rpID, kind string
	flags                         byte // user present 1, verified 4, backup eligible 8, backed up 16
	counter                       uint32
	handle                        string
	client                        M // more client data
	fmt                           string
	statement                     []pair
	trailing                      []byte
}

func (c ceremony) parts(kind string) (client, data []byte) {
	set := func(p *string, v string) {
		if *p == "" {
			*p = v
		}
	}
	set(&c.origin, "https://default.example.com")
	set(&c.rpID, "default.example.com")
	set(&c.kind, kind)
	if c.flags == 0 {
		c.flags = 1 | 4 | 8 | 16
	}
	fields := M{"type": c.kind, "challenge": c.challenge, "origin": c.origin, "crossOrigin": false}
	for k, v := range c.client {
		fields[k] = v
	}
	sum := sha256.Sum256([]byte(c.rpID))
	return must(json.Marshal(fields)), binary.BigEndian.AppendUint32(append(sum[:], c.flags), c.counter)
}

func (a authenticator) register(c ceremony) M {
	client, data := c.parts("webauthn.create")
	data[32] |= 64
	data = slices.Concat(data, make([]byte, 16), []byte{0, byte(len(a.id))}, a.id, a.cose, c.trailing)
	format := c.fmt
	if format == "" {
		format = "none"
	}
	if format == "packed" && c.statement == nil {
		sum := sha256.Sum256(client)
		c.statement = []pair{{"alg", -7}, {"sig", a.sign(append(slices.Clone(data), sum[:]...))}}
	}
	return M{"id": b64(a.id), "rawId": b64(a.id), "type": "public-key", "clientExtensionResults": M{"credProps": M{"rk": true}}, "response": M{"clientDataJSON": b64(client),
		"attestationObject": b64(cbor([]pair{{"fmt", format}, {"attStmt", c.statement}, {"authData", data}})), "transports": []string{"internal", "hybrid"}}}
}

func (a authenticator) assert(c ceremony) M {
	client, data := c.parts("webauthn.get")
	data = append(data, c.trailing...)
	sum := sha256.Sum256(client)
	return M{"id": b64(a.id), "rawId": b64(a.id), "type": "public-key", "response": M{"clientDataJSON": b64(client), "authenticatorData": b64(data),
		"signature": b64(a.sign(append(slices.Clone(data), sum[:]...))), "userHandle": c.handle}}
}
