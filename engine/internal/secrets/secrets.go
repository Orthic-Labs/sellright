// Package secrets seals and opens the owner-entered provider credentials stored in store_secret. The envelope format is
// shared with the TypeScript engine (packages/api/src/security/secret-crypto.ts): AES-256-GCM under a key derived per
// purpose with HKDF-SHA256, with the purpose also bound as additional data, so a ciphertext copied to another store or
// field does not open. With no master key every call fails: nothing is ever stored or returned in the clear.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// CurrentKeyVersion seals new envelopes. Rotation bumps it; an envelope carries its own version, so older rows open.
const CurrentKeyVersion = 1

const (
	keyLen = 32
	ivLen  = 12
	tagLen = 16
)

var (
	ErrNoMasterKey  = errors.New("SELLRIGHT_MASTER_KEY is not configured — refusing to encrypt/decrypt secrets")
	ErrBadMasterKey = errors.New("SELLRIGHT_MASTER_KEY must decode to at least 32 bytes (hex or base64)")
	ErrOpen         = errors.New("stored secret cannot be decrypted")
	errEmpty        = errors.New("encryptSecret: plaintext must be a non-empty string")
)

const redacted = "[redacted]"

// Secret is a credential that cannot be printed, logged or marshalled by accident. Reveal is the only way out.
type Secret string

func (Secret) String() string               { return redacted }
func (Secret) GoString() string             { return redacted }
func (Secret) LogValue() slog.Value         { return slog.StringValue(redacted) }
func (Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }
func (s Secret) Reveal() string             { return string(s) }

// Envelope is one sealed secret; the JSON names are the stored format.
type Envelope struct {
	V   int    `json:"v"`
	IV  string `json:"iv"`
	CT  string `json:"ct"`
	Tag string `json:"tag"`
}

// Key is the master key. The zero value is "not configured" and every use of it fails.
type Key struct{ b []byte }

func (Key) String() string       { return redacted }
func (Key) GoString() string     { return redacted }
func (Key) LogValue() slog.Value { return slog.StringValue(redacted) }

// ParseKey reads SELLRIGHT_MASTER_KEY. An even-length all-hex value is hex, anything else base64, with the leniency
// Node has, because a key both engines accept must decode to the same bytes in both.
func ParseKey(raw string) (Key, error) {
	raw = jsnum.Trim(raw)
	if raw == "" {
		return Key{}, ErrNoMasterKey
	}
	b, err := hex.DecodeString(raw)
	if err != nil {
		b = nodeBase64(raw)
	}
	if len(b) < 32 {
		return Key{}, ErrBadMasterKey
	}
	return Key{b}, nil
}

// nodeBase64 is Buffer.from(s, 'base64'): standard and URL alphabets mixed, other characters skipped, "=" ends the
// input, a dangling final character dropped.
func nodeBase64(s string) []byte {
	clean := make([]byte, 0, len(s))
	for i := range len(s) {
		c := s[i]
		if c == '=' {
			break
		}
		switch {
		case c == '-':
			clean = append(clean, '+')
		case c == '_':
			clean = append(clean, '/')
		case c == '+' || c == '/' || '0' <= c && c <= '9' || 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z':
			clean = append(clean, c)
		}
	}
	if len(clean)%4 == 1 {
		clean = clean[:len(clean)-1]
	}
	out, _ := base64.RawStdEncoding.DecodeString(string(clean)) // the input holds only alphabet characters
	return out
}

func (k Key) derive(purpose string, version int) (cipher.AEAD, error) {
	if len(k.b) == 0 {
		return nil, ErrNoMasterKey
	}
	salt := sha256.Sum256([]byte("sellright:secret-crypto:v" + strconv.Itoa(version)))
	key, err := hkdf.Key(sha256.New, k.b, salt[:], purpose, keyLen)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Seal encrypts plaintext for purpose under the current key version.
func (k Key) Seal(plaintext, purpose string) (Envelope, error) {
	return k.seal(plaintext, purpose, CurrentKeyVersion)
}

func (k Key) seal(plaintext, purpose string, version int) (Envelope, error) {
	if plaintext == "" {
		return Envelope{}, errEmpty
	}
	aead, err := k.derive(purpose, version)
	if err != nil {
		return Envelope{}, err
	}
	iv := make([]byte, ivLen)
	rand.Read(iv) // never fails: crypto/rand aborts the process instead
	sealed := aead.Seal(nil, iv, []byte(plaintext), []byte(purpose))
	n := len(sealed) - tagLen
	e := base64.StdEncoding.EncodeToString
	return Envelope{V: version, IV: e(iv), CT: e(sealed[:n]), Tag: e(sealed[n:])}, nil
}

// Open decrypts. Only a full 16-byte tag is accepted. Every failure is ErrOpen: which check failed is not said.
func (k Key) Open(e Envelope, purpose string) (Secret, error) {
	aead, err := k.derive(purpose, e.V)
	if err != nil {
		return "", err
	}
	iv, ct, tag := nodeBase64(e.IV), nodeBase64(e.CT), nodeBase64(e.Tag)
	if len(iv) != ivLen || len(tag) != tagLen {
		return "", ErrOpen
	}
	pt, err := aead.Open(nil, iv, append(ct, tag...), []byte(purpose))
	if err != nil || !utf8.Valid(pt) {
		return "", ErrOpen
	}
	return Secret(pt), nil
}

// Rotate re-seals an envelope under the current key version. A current envelope is returned unchanged.
func (k Key) Rotate(e Envelope, purpose string) (Envelope, error) {
	if e.V == CurrentKeyVersion {
		return e, nil
	}
	pt, err := k.Open(e, purpose)
	if err != nil {
		return Envelope{}, err
	}
	return k.Seal(pt.Reveal(), purpose)
}

// Last4 is the only part of a secret the admin API may return: the last four UTF-16 units.
func Last4(plaintext string) string {
	u := utf16.Encode([]rune(plaintext))
	return string(utf16.Decode(u[max(0, len(u)-4):]))
}

// Equal compares in constant time (the length is not secret).
func Equal(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// EnvManaged reports that a field is set by server configuration, so the admin must show it read-only.
func EnvManaged(envValue string) bool { return envValue != "" }

func purposeFor(storeID string, s Scope) string {
	return strings.Join([]string{"store", storeID, string(s.Provider), s.Mode, s.Field}, ":")
}
