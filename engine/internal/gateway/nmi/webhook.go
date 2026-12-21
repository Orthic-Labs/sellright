package nmi

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
)

// SignatureTolerance bounds the age of a webhook signature in both directions, so a captured one cannot be replayed.
const SignatureTolerance = 5 * time.Minute

// Written without (?i): Go's case folding would also accept U+017F for "s".
var signatureShape = regexp.MustCompile(`^[tT]=([0-9]{1,12}),[sS]=([a-fA-F0-9]+)$`)

// VerifySignature checks NMI's "t=<unix seconds>,s=<hex HMAC-SHA256>" over "t.body". The body is the raw request body,
// read before any JSON parsing.
func VerifySignature(body []byte, header string, signingKey gateway.Credential, now time.Time) bool {
	m := signatureShape.FindStringSubmatch(header)
	if signingKey == "" || m == nil || !gateway.SignableBody(body) {
		return false
	}
	t, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return false
	}
	if age := now.UnixMilli() - t*1000; age > SignatureTolerance.Milliseconds() || -age > SignatureTolerance.Milliseconds() {
		return false
	}
	got, err := hex.DecodeString(m[2])
	if err != nil {
		return false
	}
	h := hmac.New(sha256.New, []byte(signingKey.Reveal()))
	h.Write([]byte(m[1] + "."))
	h.Write(body)
	return hmac.Equal(got, h.Sum(nil))
}
