// Package httpx holds the transport contract shared by every route: the error envelope, request ids, cache policy and
// CORS, byte-compatible with the TypeScript engine.
package httpx

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type errorFields struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Param     string `json:"param,omitempty"`
	RequestID string `json:"requestId,omitempty"`
}

type envelope struct {
	Error errorFields `json:"error"`
}

// Error is a client error a route deliberately returns. Its message is safe to show.
type Error struct {
	Status     int
	Code       string // empty: derived from Message
	Message    string
	Param      string
	RetryAfter time.Duration // sent on 429 and 503 only
}

func (e *Error) Error() string { return e.Message }

// TooMany is a 429 whose wait, in seconds, is also in Retry-After, for callers that do not read the message (#647).
func TooMany(retry int, message string) *Error {
	return &Error{Status: http.StatusTooManyRequests, Code: "RATE_LIMITED", Message: message, RetryAfter: time.Duration(retry) * time.Second}
}

func NewError(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

var notCode = regexp.MustCompile(`[^a-zA-Z0-9\s_]`)
var spaces = regexp.MustCompile(`\s+`)

// SlugifyCode derives a stable code from a message that has no explicit one.
func SlugifyCode(message string) string {
	s := notCode.ReplaceAllString(norm.NFKD.String(message), "")
	s = spaces.ReplaceAllString(strings.ToUpper(strings.TrimSpace(s)), "_")
	if len(s) > 64 {
		s = s[:64]
	}
	if s == "" {
		return "ERROR"
	}
	return s
}

// WriteJSON writes v with JSON.stringify's bytes.
func WriteJSON(w http.ResponseWriter, status int, v any) error {
	b, err := jsonx.Marshal(v)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, err = w.Write(b)
	return err
}

// WriteError writes the envelope for a known status, code and message.
func WriteError(w http.ResponseWriter, r *http.Request, e *Error) {
	code := e.Code
	if code == "" {
		code = SlugifyCode(e.Message)
	}
	if e.RetryAfter > 0 && (e.Status == 429 || e.Status == 503) {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(e.RetryAfter.Seconds()))))
	}
	_ = WriteJSON(w, e.Status, envelope{errorFields{Code: code, Message: e.Message, Param: e.Param, RequestID: RequestID(r.Context())}})
}

// WriteErrorExtra writes the envelope with one business field beside "error". Extra fields come first, as in TypeScript.
func WriteErrorExtra(w http.ResponseWriter, r *http.Request, e *Error, key string, value any) error {
	k, err := jsonx.Marshal(key)
	if err != nil {
		return err
	}
	v, err := jsonx.Marshal(value)
	if err != nil {
		return err
	}
	body, err := jsonx.Marshal(envelope{errorFields{Code: e.Code, Message: e.Message, Param: e.Param, RequestID: RequestID(r.Context())}})
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.Status)
	_, err = w.Write(slices.Concat([]byte("{"), k, []byte(":"), v, []byte(","), body[1:]))
	return err
}

var uuidWord = regexp.MustCompile(`(?i)\buuid\b`)

// Fail maps any error a handler returned to a response. Unknown errors are logged in full and answered as a plain 500.
func Fail(w http.ResponseWriter, r *http.Request, log *slog.Logger, debug bool, err error) {
	log.Error("api error", "err", err, "requestId", RequestID(r.Context()))
	WriteError(w, r, classify(r, err, debug))
}

func classify(r *http.Request, err error, debug bool) *Error {
	var known *Error
	var routing *stores.RoutingError
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &known):
		return known
	case errors.As(err, &routing):
		return NewError(404, "NOT_FOUND", routing.Message)
	case errors.As(err, &tooLarge):
		return NewError(413, "PAYLOAD_TOO_LARGE", "request body too large")
	case tenancy.SQLState(err) == "22P02":
		// A malformed id names no row; any other bad literal is the client's input error.
		if uuidWord.MatchString(tenancy.PgMessage(err)) {
			return NewError(404, "NOT_FOUND", "not found")
		}
		return NewError(400, "VALIDATION_ERROR", "invalid request")
	case errors.Is(err, tenancy.ErrPoolBusy):
		e := NewError(503, "SERVICE_BUSY", "the service is busy; retry shortly")
		if r.Method == http.MethodGet || r.Method == http.MethodHead { // only a read is safe to retry blindly
			e.RetryAfter = 2 * time.Second
		}
		return e
	}
	msg := "internal error"
	if debug {
		msg = err.Error()
	}
	return NewError(500, "INTERNAL_ERROR", msg)
}

type ctxKey int

const requestIDKey ctxKey = 1

// RequestID returns the id RequestIDs stored, or "".
func RequestID(ctx context.Context) string { s, _ := ctx.Value(requestIDKey).(string); return s }
