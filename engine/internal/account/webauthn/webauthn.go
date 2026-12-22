// Package webauthn checks passkey registrations and assertions. It accepts what the TypeScript engine's library accepts under
// the engine's fixed options: user verification required, no attestation asked for, the configured origins only.
//
// Two things are stricter. Attestation statements signed by a manufacturer's certificate are refused: a browser asked for
// none replaces them. And a key of the broken form one Firefox release produced is refused at registration, where the
// source stores a passkey that can never sign in.
package webauthn

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
)

// RelyingParty is who a passkey belongs to. It comes from configuration, never from a request header.
type RelyingParty struct {
	ID, Name string
	Origins  []string
}

// ErrInvalid is every refusal. Which check failed is not said.
var ErrInvalid = errors.New("webauthn: response refused")

// COSE algorithm numbers, in the order they are offered.
const (
	algMLDSA44 = -48
	algEdDSA   = -8
	algES256   = -7
	algRS256   = -257
)

func Algorithms() []int64 { return []int64{algMLDSA44, algEdDSA, algES256, algRS256} }

// Decode is base64url with or without padding.
func Decode(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

func Encode(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

type clientData struct {
	Type         any `json:"type"`
	Challenge    any `json:"challenge"`
	Origin       any `json:"origin"`
	CrossOrigin  any `json:"crossOrigin"`
	TopOrigin    any `json:"topOrigin"`
	TokenBinding any `json:"tokenBinding"`
}

func truthy(v any) bool { return v != nil && v != false && v != "" && v != 0.0 }

func readClientData(encoded, kind, challenge string, rp RelyingParty, bindings ...string) (hash [32]byte, c clientData, err error) {
	raw, err := Decode(encoded)
	if err != nil {
		return hash, c, ErrInvalid
	}
	var fields map[string]any // exact names only: the struct decoder would fold case
	if json.Unmarshal(raw, &fields) != nil {
		return hash, c, ErrInvalid
	}
	c = clientData{fields["type"], fields["challenge"], fields["origin"], fields["crossOrigin"], fields["topOrigin"], fields["tokenBinding"]}
	origin, _ := c.Origin.(string)
	if c.Type != kind || c.Challenge != challenge || !slices.Contains(rp.Origins, origin) {
		return hash, c, ErrInvalid
	}
	if truthy(c.TokenBinding) {
		o, _ := c.TokenBinding.(map[string]any)
		if status, _ := o["status"].(string); !slices.Contains(bindings, status) {
			return hash, c, ErrInvalid
		}
	}
	return sha256.Sum256(raw), c, nil
}

// Challenge returns the challenge the browser signed, or "" when the client data is not what a browser produces. maxLen
// bounds the encoded field.
func Challenge(clientDataJSON string, maxLen int) string {
	if len(clientDataJSON) > maxLen {
		return ""
	}
	raw, err := Decode(clientDataJSON)
	var fields map[string]any
	if err != nil || json.Unmarshal(raw, &fields) != nil {
		return ""
	}
	c, _ := fields["challenge"].(string)
	if len(c) < 16 || len(c) > 256 {
		return ""
	}
	return c
}

type authData struct {
	backupEligible, backedUp bool
	counter                  uint32
	aaguid, id, key          []byte // nil without an attested credential
}

// readAuthData parses authenticator data and requires the party, a present and verified user, and nothing left over.
func readAuthData(b []byte, rp RelyingParty) (d authData, err error) {
	if len(b) < 37 {
		return d, ErrInvalid
	}
	want, flags := sha256.Sum256([]byte(rp.ID)), b[32]
	const present, verified, eligible, backed, attested, extended = 1, 4, 8, 16, 64, 128
	if !bytes.Equal(b[:32], want[:]) || flags&present == 0 || flags&verified == 0 {
		return d, ErrInvalid
	}
	d.backupEligible, d.backedUp, d.counter = flags&eligible != 0, flags&backed != 0, binary.BigEndian.Uint32(b[33:])
	if d.backedUp && !d.backupEligible {
		return d, ErrInvalid
	}
	b = b[37:]
	if flags&attested != 0 {
		if len(b) < 18 {
			return d, ErrInvalid
		}
		n := int(binary.BigEndian.Uint16(b[16:]))
		if len(b) < 18+n {
			return d, ErrInvalid
		}
		d.aaguid, d.id, b = b[:16], b[18:18+n], b[18+n:]
		_, rest, err := cborMap(b)
		if err != nil {
			return d, ErrInvalid
		}
		d.key, b = b[:len(b)-len(rest)], rest
	}
	if flags&extended != 0 {
		if _, b, err = cborMap(b); err != nil {
			return d, ErrInvalid
		}
	}
	if len(b) > 0 {
		return d, ErrInvalid
	}
	return d, nil
}

// Registration is an attestation response.
type Registration struct {
	ID, RawID, ClientDataJSON, AttestationObject string
}

// Credential is a verified new passkey.
type Credential struct {
	ID, AAGUID  string
	PublicKey   []byte // COSE
	Counter     int64
	MultiDevice bool
	BackedUp    bool
}

func VerifyRegistration(rp RelyingParty, r Registration, challenge string) (*Credential, error) {
	if r.ID == "" || r.ID != r.RawID {
		return nil, ErrInvalid
	}
	hash, _, err := readClientData(r.ClientDataJSON, "webauthn.create", challenge, rp, "present", "supported", "not-supported")
	if err != nil {
		return nil, err
	}
	raw, err := Decode(r.AttestationObject)
	if err != nil {
		return nil, ErrInvalid
	}
	object, _, err := cborMap(raw)
	if err != nil {
		return nil, ErrInvalid
	}
	data, _ := object["authData"].([]byte)
	d, err := readAuthData(data, rp)
	if err != nil {
		return nil, err
	}
	key, _, err := cborMap(d.key)
	if d.key == nil || err != nil {
		return nil, ErrInvalid
	}
	alg, _ := key[int64(3)].(int64)
	statement, ok := object["attStmt"].(map[any]any)
	if !slices.Contains(Algorithms(), alg) || !ok {
		return nil, ErrInvalid
	}
	switch object["fmt"] {
	case "none":
		if len(statement) > 0 {
			return nil, ErrInvalid
		}
	case "packed": // only self attestation: signed with the new key itself
		sig, _ := statement["sig"].([]byte)
		by, numeric := statement["alg"].(int64)
		if statement["x5c"] != nil || !numeric || !verify(key, by, slices.Concat(data, hash[:]), sig) {
			return nil, ErrInvalid
		}
	default:
		return nil, ErrInvalid
	}
	a := hex.EncodeToString(d.aaguid)
	return &Credential{ID: Encode(d.id), AAGUID: fmt.Sprintf("%s-%s-%s-%s-%s", a[:8], a[8:12], a[12:16], a[16:20], a[20:]), PublicKey: d.key, Counter: int64(d.counter),
		MultiDevice: d.backupEligible, BackedUp: d.backedUp}, nil
}

// Assertion is an authentication response.
type Assertion struct {
	ID, RawID, ClientDataJSON, AuthenticatorData, Signature string
}

// VerifyAssertion returns the authenticator's new counter. A counter that does not grow is refused, except from an
// authenticator that never counts.
func VerifyAssertion(rp RelyingParty, a Assertion, challenge string, publicKey []byte, counter int64) (int64, error) {
	if a.ID == "" || a.ID != a.RawID {
		return 0, ErrInvalid
	}
	hash, c, err := readClientData(a.ClientDataJSON, "webauthn.get", challenge, rp, "present", "supported", "notSupported")
	if err != nil {
		return 0, err
	}
	if truthy(c.TopOrigin) { // framed by another site, or a browser that contradicts itself
		return 0, ErrInvalid
	}
	data, err1 := Decode(a.AuthenticatorData)
	sig, err2 := Decode(a.Signature)
	if err1 != nil || err2 != nil {
		return 0, ErrInvalid
	}
	d, err := readAuthData(data, rp)
	if err != nil {
		return 0, err
	}
	next := int64(d.counter)
	if (next > 0 || counter > 0) && next <= counter {
		return 0, ErrInvalid
	}
	key, _, err := cborMap(publicKey)
	if err != nil {
		return 0, ErrInvalid
	}
	alg, _ := key[int64(3)].(int64)
	if !verify(key, alg, slices.Concat(data, hash[:]), sig) {
		return 0, ErrInvalid
	}
	return next, nil
}

func digest(alg int64, data []byte) (crypto.Hash, []byte) {
	switch alg {
	case algES256, algRS256:
		h := sha256.Sum256(data)
		return crypto.SHA256, h[:]
	case -35, -258:
		h := sha512.Sum384(data)
		return crypto.SHA384, h[:]
	case -36, -259:
		h := sha512.Sum512(data)
		return crypto.SHA512, h[:]
	}
	return 0, nil
}

// verify checks sig with a COSE key. alg names the hash; the key type decides the scheme.
func verify(key map[any]any, alg int64, data, sig []byte) bool {
	field := func(n int64) []byte { b, _ := key[n].([]byte); return b }
	hash, sum := digest(alg, data)
	switch key[int64(1)] {
	case int64(1): // octet key pair
		pub := field(-2)
		return key[int64(-1)] == int64(6) && len(pub) == ed25519.PublicKeySize && len(sig) == ed25519.SignatureSize && ed25519.Verify(pub, data, sig)
	case int64(2): // elliptic curve
		curves := map[any]elliptic.Curve{int64(1): elliptic.P256(), int64(2): elliptic.P384(), int64(3): elliptic.P521()}
		curve := curves[key[int64(-1)]]
		if curve == nil || sum == nil {
			return false
		}
		pub, err := ecdsa.ParseUncompressedPublicKey(curve, slices.Concat([]byte{4}, field(-2), field(-3)))
		return err == nil && ecdsa.VerifyASN1(pub, sum, sig)
	case int64(3):
		e := new(big.Int).SetBytes(field(-2))
		if sum == nil || !e.IsInt64() || e.Int64() > 1<<31-1 {
			return false
		}
		return rsa.VerifyPKCS1v15(&rsa.PublicKey{N: new(big.Int).SetBytes(field(-1)), E: int(e.Int64())}, hash, sum, sig) == nil
	case int64(7): // lattice
		if alg != algMLDSA44 {
			return false
		}
		pub, err := mldsa.NewPublicKey(mldsa.MLDSA44(), field(-1))
		return err == nil && mldsa.Verify(pub, data, sig, nil) == nil
	}
	return false
}
