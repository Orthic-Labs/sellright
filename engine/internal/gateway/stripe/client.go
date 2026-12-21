// Package stripe is the Stripe client: PaymentIntents, refunds, subscription checkout, the billing portal and webhook
// signatures. It speaks Stripe's form API with net/http. The official SDK is not used: the nine calls here need form
// encoding, one retry rule and JSON, and the SDK's own API version, retry and telemetry defaults would each have to be
// overridden to keep the behaviour the deployed engine was qualified with.
package stripe

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
)

const (
	apiHost = "api.stripe.com"

	// APIVersion is sent with every request. It is what the deployed engine uses; changing it is a payments decision
	// that needs qualification in Stripe test mode first. Webhook payloads keep their endpoint's own version.
	APIVersion = "2026-08-26.dahlia"

	// RequestTimeout bounds one attempt. One retry is made with the same Idempotency-Key, so a retry after a lost
	// response returns the original object instead of a second effect.
	RequestTimeout   = 20 * time.Second
	maxRetries       = 1
	retryDelay       = 500 * time.Millisecond // the SDK's delay before a first retry
	maxResponseBytes = 8 << 20                // a search page holds up to 100 intents
)

// ErrorKind says what is known after a failed call.
type ErrorKind int

const (
	// KindConnection: no complete answer. The request may have taken effect.
	KindConnection ErrorKind = iota + 1
	// KindInvalidResponse: an answer that is not Stripe JSON. The request may have taken effect.
	KindInvalidResponse
	// KindAPI: Stripe answered with an error object.
	KindAPI
	// KindNotSent: the request could not be sent, for example because the credentials could not be read.
	KindNotSent
)

// Error is a failed Stripe call. Message is Stripe's own text for KindAPI and has no key or response body in it.
type Error struct {
	Kind                    ErrorKind
	Status                  int
	Type, Code, DeclineCode string
	Message                 string

	oauth bool
}

func (e *Error) Error() string { return e.Message }

// invalidRequest reports Stripe's own answer that the request is invalid, such as an intent that does not exist. A rate
// limit and a reused idempotency key share its status codes but say nothing about the object. Nor does the OAuth form of
// an error, which has no message object.
func (e *Error) invalidRequest() bool {
	return e.Kind == KindAPI && !e.oauth && (e.Status == http.StatusNotFound || e.Status == http.StatusBadRequest && e.Code != "rate_limit") &&
		e.Type != "idempotency_error"
}

func notSent(msg string) *Error { return &Error{Kind: KindNotSent, Message: msg} }

// client sends requests. It holds no key: the key belongs to the store of each call.
type client struct {
	http    *http.Client
	base    string
	timeout time.Duration
	sleep   func(time.Duration)
}

func newClient(test gateway.TestEndpoint) (*client, error) {
	origin, err := test.Origins(apiHost)
	if err != nil {
		return nil, err
	}
	return &client{http: gateway.NewHTTPClient(false), base: origin(apiHost), timeout: RequestTimeout, sleep: time.Sleep}, nil
}

// encode is the SDK's form encoding: encodeURIComponent plus !*()', with brackets left readable.
func encode(fields []gateway.Field) string {
	var b strings.Builder
	for i, f := range fields {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(gateway.Escape(f.Name, "-_.~[]"))
		b.WriteByte('=')
		b.WriteString(gateway.Escape(f.Value, "-_.~[]"))
	}
	return b.String()
}

// segment is encodeURIComponent for one path segment.
func segment(id string) string { return gateway.Escape(id, "-_.!~*'()") }

type request struct {
	method, path string
	fields       []gateway.Field
	idempotency  string
}

// do sends r, retries once where that is safe, and returns the JSON object. Caller cancellation is not followed: a
// request already sent would become an unknown outcome.
func (c *client) do(ctx context.Context, key gateway.Credential, r request) (object, error) {
	ctx = context.WithoutCancel(ctx)
	url, body := c.base+r.path, ""
	if r.method == http.MethodPost {
		body = encode(r.fields)
		if r.idempotency == "" { // the retry below needs something to deduplicate against
			r.idempotency = "stripe-node-retry-" + uuid4()
		}
	} else if len(r.fields) > 0 {
		url += "?" + encode(r.fields)
	}
	for attempt := 0; ; attempt++ {
		obj, retry, err := c.attempt(ctx, key, r, url, body, attempt)
		if !retry || attempt >= maxRetries {
			return obj, err
		}
		c.sleep(retryDelay)
	}
}

func uuid4() string {
	var b [16]byte
	rand.Read(b[:]) // never fails: crypto/rand aborts the process instead
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func (c *client) attempt(ctx context.Context, key gateway.Credential, r request, url, body string, n int) (_ object, retry bool, _ error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	var req *http.Request
	var err error
	if r.method == http.MethodPost {
		req, err = http.NewRequestWithContext(ctx, r.method, url, strings.NewReader(body))
	} else {
		req, err = http.NewRequestWithContext(ctx, r.method, url, nil)
	}
	if err != nil {
		return nil, false, notSent("invalid Stripe request")
	}
	h := req.Header
	h.Set("Accept", "application/json")
	h.Set("Authorization", "Bearer "+key.Reveal())
	h.Set("Content-Type", "application/x-www-form-urlencoded")
	h.Set("Stripe-Version", APIVersion)
	h.Set("User-Agent", "SellRight-Engine")
	if r.idempotency != "" {
		h.Set("Idempotency-Key", r.idempotency)
	}
	res, err := c.http.Do(gateway.NoReplay(req))
	if err != nil {
		return nil, true, c.connectionError(err, n)
	}
	defer res.Body.Close()
	if shouldRetry(res) && n < maxRetries {
		return nil, true, nil
	}
	raw, err := gateway.ReadCapped(res.Body, maxResponseBytes)
	if err != nil { // the request was processed or is being processed: not retried
		return nil, false, c.connectionError(err, n)
	}
	obj, err := parse(raw, res.StatusCode)
	return obj, false, err
}

// shouldRetry follows Stripe's explicit advice first, then retries lock conflicts and server errors.
func shouldRetry(res *http.Response) bool {
	switch res.Header.Get("Stripe-Should-Retry") {
	case "true":
		return true
	case "false":
		return false
	}
	return res.StatusCode == http.StatusConflict || res.StatusCode >= 500
}

func (c *client) connectionError(err error, retries int) *Error {
	var ne net.Error
	msg := "An error occurred with our connection to Stripe."
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		msg = fmt.Sprintf("Request aborted due to timeout being reached (%dms)", c.timeout.Milliseconds())
	} else if retries > 0 {
		msg += fmt.Sprintf(" Request was retried %d times.", retries)
	}
	return &Error{Kind: KindConnection, Message: msg}
}

// object is a JSON object read with exact key case. A key that is absent, null or of another type reads as missing.
type object map[string]json.RawMessage

func toObject(raw json.RawMessage) object {
	var o object
	if json.Unmarshal(raw, &o) != nil {
		return nil
	}
	return o
}

func (o object) str(key string) (string, bool) {
	var s *string
	if json.Unmarshal(o[key], &s) != nil || s == nil {
		return "", false
	}
	return *s, true
}

func (o object) text(key string) string { s, _ := o.str(key); return s }

// truthy is JavaScript truthiness, which decides whether a response is an error.
func truthy(raw json.RawMessage) bool {
	switch string(raw) {
	case "", "null", "false", `""`:
		return false
	}
	var n float64
	if json.Unmarshal(raw, &n) == nil {
		return n != 0
	}
	return true
}

func parse(raw []byte, status int) (object, error) {
	if !json.Valid(raw) {
		return nil, &Error{Kind: KindInvalidResponse, Status: status, Message: "Invalid JSON received from the Stripe API"}
	}
	obj := toObject(raw)
	if obj == nil { // an array or a bare value: valid JSON, not a Stripe object
		return nil, &Error{Kind: KindInvalidResponse, Status: status, Message: "Unexpected JSON received from the Stripe API"}
	}
	if !truthy(obj["error"]) {
		if status < 200 || status > 299 { // an error status is never an answer about the object, whatever the body says
			return nil, &Error{Kind: KindInvalidResponse, Status: status, Message: "Stripe returned an error status without an error"}
		}
		return obj, nil
	}
	e := &Error{Kind: KindAPI, Status: status}
	if t, ok := obj.str("error"); ok { // OAuth form: {"error": "type", "error_description": "..."}
		e.oauth, e.Type, e.Message = true, t, obj.text("error_description")
	} else {
		d := toObject(obj["error"])
		if d == nil {
			return nil, &Error{Kind: KindInvalidResponse, Status: status, Message: "Unexpected JSON received from the Stripe API"}
		}
		e.Type, e.Code, e.DeclineCode, e.Message = d.text("type"), d.text("code"), d.text("decline_code"), d.text("message")
	}
	return nil, e
}
