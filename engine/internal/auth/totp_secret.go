package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

// The stored form of admin_user.totp_secret is "enc1:" + base64url(JSON{v,iv,ct,tag}), sealed with AES-256-GCM under a key
// derived for that one admin, so a value copied to another row does not open. A value without the prefix is a legacy
// plaintext secret and still valid.

const sealedPrefix = "enc1:"

var errSealed = errors.New("sealed secret cannot be opened")

type sealedSecret struct {
	V   json.Number `json:"v"`
	IV  string      `json:"iv"`
	CT  string      `json:"ct"`
	Tag string      `json:"tag"`
}

var hexKey = regexp.MustCompile(`^[0-9a-fA-F]+$`)

func sealKey(master, purpose, version string) (cipher.AEAD, error) {
	raw := jsnum.Trim(master)
	if raw == "" {
		return nil, errors.New("SELLRIGHT_MASTER_KEY is not configured")
	}
	var key []byte
	if hexKey.MatchString(raw) && len(raw)%2 == 0 {
		key, _ = hex.DecodeString(raw)
	} else {
		key = looseBase64(raw)
	}
	if len(key) < 32 {
		return nil, errors.New("SELLRIGHT_MASTER_KEY must decode to at least 32 bytes")
	}
	mac := func(key []byte, parts ...[]byte) []byte {
		h := hmac.New(sha256.New, key)
		for _, p := range parts {
			h.Write(p)
		}
		return h.Sum(nil)
	}
	salt := sha256.Sum256([]byte("sellright:secret-crypto:v" + version))
	block, err := aes.NewCipher(mac(mac(salt[:], key), []byte(purpose), []byte{1}))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func totpPurpose(adminID string) string { return "admin:" + adminID + ":totp" }

// SealTOTPSecret returns the value to store. Without a master key (a development install) that is the plaintext.
func SealTOTPSecret(masterKey, adminID, secret string) (string, error) {
	if jsnum.Trim(masterKey) == "" {
		return secret, nil
	}
	if secret == "" {
		return "", errors.New("a TOTP secret must not be empty")
	}
	purpose := totpPurpose(adminID)
	gcm, err := sealKey(masterKey, purpose, "1")
	if err != nil {
		return "", err
	}
	iv := make([]byte, gcm.NonceSize())
	_, _ = rand.Read(iv)
	sealed := gcm.Seal(nil, iv, []byte(secret), []byte(purpose))
	cut := len(sealed) - gcm.Overhead()
	b, err := jsonx.Marshal(sealedSecret{V: "1", IV: base64.StdEncoding.EncodeToString(iv),
		CT: base64.StdEncoding.EncodeToString(sealed[:cut]), Tag: base64.StdEncoding.EncodeToString(sealed[cut:])})
	if err != nil {
		return "", err
	}
	return sealedPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// OpenTOTPSecret returns the plaintext secret of a stored value; "" when the stored value is empty.
func OpenTOTPSecret(masterKey, adminID, stored string) (string, error) {
	rest, sealed := strings.CutPrefix(stored, sealedPrefix)
	if !sealed {
		return stored, nil
	}
	var s sealedSecret
	if json.Unmarshal(looseBase64(rest), &s) != nil || s.V == "" {
		return "", errSealed
	}
	purpose := totpPurpose(adminID)
	gcm, err := sealKey(masterKey, purpose, s.V.String())
	if err != nil {
		return "", err
	}
	iv, tag := looseBase64(s.IV), looseBase64(s.Tag)
	if len(iv) != gcm.NonceSize() || len(tag) != gcm.Overhead() { // Open panics on a wrong nonce length
		return "", errSealed
	}
	plain, err := gcm.Open(nil, iv, append(looseBase64(s.CT), tag...), []byte(purpose))
	if err != nil {
		return "", errSealed
	}
	return string(plain), nil
}
