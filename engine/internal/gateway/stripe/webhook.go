package stripe

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

const (
	// WebhookBodyLimit is the largest event body the route accepts.
	WebhookBodyLimit   = 512 << 10
	signatureTolerance = 300 // seconds, in both directions
	maxSignatures      = 8
	maxHeaderLen       = 4096
)

// Shape is the verdict of the check that needs no secret.
type Shape string

const (
	Absent  Shape = "absent"
	Invalid Shape = "invalid"
	Stale   Shape = "stale"
	OK      Shape = "ok" // well formed and fresh; the signature itself is still unverified
)

var (
	timestampShape = regexp.MustCompile(`^[0-9]{1,12}$`)
	signatureShape = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	errSignature   = errors.New("bad signature")
)

// PrecheckSignature refuses a malformed or stale header before the per-store secret lookup, so junk requests cost no
// database reads.
func PrecheckSignature(header string, now time.Time) Shape {
	if jsnum.Trim(header) == "" {
		return Absent
	}
	if len(header) > maxHeaderLen {
		return Invalid
	}
	t, v1 := int64(-1), 0
	for part := range strings.SplitSeq(header, ",") {
		k, v, ok := strings.Cut(part, "=")
		if !ok || k == "" {
			continue
		}
		k, v = jsnum.Trim(k), jsnum.Trim(v)
		switch k {
		case "t":
			if !timestampShape.MatchString(v) {
				return Invalid
			}
			t, _ = strconv.ParseInt(v, 10, 64)
		case "v1":
			if !signatureShape.MatchString(v) {
				return Invalid
			}
			v1++
		}
	}
	if t < 0 || v1 == 0 || v1 > maxSignatures {
		return Invalid
	}
	if age := now.Unix() - t; age > signatureTolerance || age < -signatureTolerance {
		return Stale
	}
	return OK
}

// Event is a verified webhook event. Object is data.object as Stripe sent it.
type Event struct {
	ID, Type string
	Object   json.RawMessage
}

// VerifyWebhook accepts an event only when the header passes PrecheckSignature and one v1 signature is the HMAC-SHA256
// of "t.body" under secret. body is the raw request body, read before any JSON parsing. It needs only the webhook
// secret, so a store with a cleared API key still processes its events.
func VerifyWebhook(body []byte, header string, secret gateway.Credential, now time.Time) (Event, error) {
	if PrecheckSignature(header, now) != OK || jsnum.Trim(secret.Reveal()) == "" || len(body) == 0 || !gateway.SignableBody(body) {
		return Event{}, errSignature
	}
	// Unlike the precheck, keys and signatures here are not trimmed: " v1=..." is not a v1 signature.
	t := ""
	var signatures []string
	for part := range strings.SplitSeq(header, ",") {
		kv := strings.SplitN(part, "=", 3)
		if len(kv) == 1 && (kv[0] == "t" || kv[0] == "v1") { // the SDK rejects a header with a bare key
			return Event{}, errSignature
		}
		switch kv[0] {
		case "t":
			n, err := strconv.ParseInt(jsnum.Trim(kv[1]), 10, 64)
			if err != nil {
				return Event{}, errSignature
			}
			t = strconv.FormatInt(n, 10)
		case "v1":
			signatures = append(signatures, kv[1])
		}
	}
	if t == "" {
		return Event{}, errSignature
	}
	h := hmac.New(sha256.New, []byte(secret.Reveal()))
	h.Write([]byte(t + "."))
	h.Write(body)
	want := []byte(hex.EncodeToString(h.Sum(nil)))
	match := false
	for _, s := range signatures {
		match = hmac.Equal(want, []byte(s)) || match // compare every one, whatever matched before
	}
	if !match {
		return Event{}, errSignature
	}
	o := toObject(body)
	if o == nil || o.text("object") == "v2.core.event" { // thin events carry no object to act on
		return Event{}, errors.New("not a webhook event")
	}
	return Event{o.text("id"), o.text("type"), toObject(o["data"])["object"]}, nil
}
