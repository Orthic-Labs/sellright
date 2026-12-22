package paytest

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Sezzle side of the provider. A capture, a release and a refund are done once per request id, as Sezzle documents it, and
// Sezzle refuses what the order does not allow: a release after a capture, a capture after a release, a refund of more
// than was taken. Each shows as a call; only what it did shows as an effect.

const (
	sezzleKey     = "sz-private-synthetic"
	sezzleLiveKey = "sz-private-live-synthetic"
)

type sezzleMoney struct {
	Cents    int64  `json:"amount_in_cents"`
	Currency string `json:"currency"`
}

type sezzleEvent struct {
	UUID   string      `json:"uuid"`
	Amount sezzleMoney `json:"amount"`
}

// SezzleOrder is a hosted checkout of the fake.
type SezzleOrder struct {
	ID, Reference, Status       string
	Amount                      sezzleMoney
	Approved                    bool
	Expiration                  string
	Captures, Refunds, Releases []sezzleEvent
	Dispute                     json.RawMessage
	Stale                       bool // a GET does not show yet what was captured or released
}

func (o *SezzleOrder) json() string {
	list := func(l []sezzleEvent) []sezzleEvent {
		if o.Stale {
			l = nil
		}
		return append([]sezzleEvent{}, l...)
	}
	return text(map[string]any{"uuid": o.ID, "reference_id": o.Reference, "order_amount": o.Amount, "checkout_status": o.Status, "intent": "CAPTURE", "dispute": o.Dispute,
		"authorization": map[string]any{"approved": o.Approved, "expiration": o.Expiration, "captures": list(o.Captures), "refunds": list(o.Refunds), "releases": list(o.Releases)}})
}

func sum(l []sezzleEvent) (n int64) {
	for _, e := range l {
		n += e.Amount.Cents
	}
	return n
}

// Sezzle returns the newest checkout, or the n-th from the back. The caller changes it through With.
func (f *Fake) Sezzle(back int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if back >= len(f.checkouts) {
		return ""
	}
	return f.checkouts[len(f.checkouts)-1-back].ID
}

func (f *Fake) findSezzle(id string) *SezzleOrder {
	for _, o := range f.checkouts {
		if o.ID == id {
			return o
		}
	}
	return nil
}

// WithSezzle changes a checkout, as the shopper or Sezzle would. Money that moves by it is an effect too.
func (f *Fake) WithSezzle(id string, change func(*SezzleOrder)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if o := f.findSezzle(id); o != nil {
		captured, refunded := sum(o.Captures), sum(o.Refunds)
		change(o)
		if n := sum(o.Captures) - captured; n != 0 {
			f.effects = append(f.effects, fmt.Sprintf("sezzle captured by itself %s %d", o.ID, n))
		}
		if n := sum(o.Refunds) - refunded; n != 0 {
			f.effects = append(f.effects, fmt.Sprintf("sezzle dashboard refund %s %d", o.ID, n))
		}
	}
}

// AddSezzle puts an order there that no engine opened.
func (f *Fake) AddSezzle(o SezzleOrder) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checkouts = append(f.checkouts, &o)
}

const sezzleRefusal = `[{"code":"invalid","message":"not possible in this state"}]`

// sezzle answers one call. requestID makes a repeat of a money call the same call.
func (f *Fake) sezzle(method, path, body, requestID string) (int, string) {
	if path == "/v2/authentication" {
		return 200, `{"token":"tok","expiration_date":"2090-01-01T00:00:00Z"}`
	}
	if path == "/v2/session" {
		var in struct {
			Order struct {
				Reference string      `json:"reference_id"`
				Amount    sezzleMoney `json:"order_amount"`
			} `json:"order"`
		}
		_ = json.Unmarshal([]byte(body), &in)
		o := &SezzleOrder{ID: f.id("sz"), Reference: in.Order.Reference, Amount: in.Order.Amount, Status: "new", Expiration: "2090-01-01T00:00:00Z"}
		f.checkouts = append(f.checkouts, o)
		return 201, text(map[string]any{"uuid": "session-" + o.ID, "order": map[string]string{"uuid": o.ID, "checkout_url": "https://sandbox.checkout.sezzle.com/?id=" + o.ID}})
	}
	id, action, _ := strings.Cut(strings.TrimPrefix(path, "/v2/order/"), "/")
	o := f.findSezzle(id)
	if o == nil {
		return 404, `[{"code":"not_found"}]`
	}
	if method == http.MethodGet {
		return 200, o.json()
	}
	if requestID != "" {
		if out, seen := f.keys["sezzle "+requestID]; seen {
			return 200, out
		}
	}
	var in struct {
		sezzleMoney
		Capture *sezzleMoney `json:"capture_amount"`
	}
	_ = json.Unmarshal([]byte(body), &in)
	amount := in.sezzleMoney
	if in.Capture != nil {
		amount = *in.Capture
	}
	free := o.Amount.Cents - sum(o.Captures) - sum(o.Releases)
	e := sezzleEvent{f.id("sze"), amount}
	expired := false
	if at, err := time.Parse(time.RFC3339, o.Expiration); err == nil {
		expired = at.Before(time.Now())
	}
	switch {
	case action == "capture" && o.Approved && !expired && amount.Cents <= free:
		o.Captures = append(o.Captures, e)
	case action == "release" && o.Approved && amount.Cents <= free:
		o.Releases = append(o.Releases, e)
	case action == "refund" && amount.Cents <= sum(o.Captures)-sum(o.Refunds):
		o.Refunds = append(o.Refunds, e)
	default:
		return 422, sezzleRefusal
	}
	f.effects = append(f.effects, fmt.Sprintf("sezzle %s %s %d", action, o.ID, amount.Cents))
	out := `{"uuid":"` + e.UUID + `"}`
	if requestID != "" {
		f.keys["sezzle "+requestID] = out
	}
	return 200, out
}

// Sezzle starts a payment on Sezzle's page and returns the order's id there.
func (r *R) Sezzle(key string) string {
	r.StartSezzle(key)
	return r.Fake().Sezzle(0)
}

func (r *R) StartSezzle(key string) Response {
	return r.shop("sezzle "+key, "/gateway-payment", `{"method":"sezzle"}`, Header{"Idempotency-Key": key})
}

// Approve is the shopper finishing Sezzle's page. Sezzle takes the money a moment later, by itself: TakesMoney.
func (r *R) Approve(id string) {
	r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Approved, o.Status = true, "completed" })
}

func (r *R) TakesMoney(id string) {
	r.Fake().WithSezzle(id, func(o *SezzleOrder) {
		o.Approved, o.Status = true, "completed"
		o.Captures = append(o.Captures, sezzleEvent{"cap-" + o.ID, o.Amount})
	})
}

// Dashboard is a refund somebody made at Sezzle.
func (r *R) Dashboard(id, refund string, cents int64) {
	r.Fake().WithSezzle(id, func(o *SezzleOrder) {
		o.Refunds = append(o.Refunds, sezzleEvent{refund, sezzleMoney{cents, "USD"}})
	})
}

func (r *R) SezzleVerify() Response {
	return r.shop("shop verify", "/gateway-payment/"+r.Attempt("session")+"/verify", "", nil)
}

func hexMAC(key, body string) string {
	h := hmac.New(sha256.New, []byte(key))
	h.Write([]byte(body))
	return hex.EncodeToString(h.Sum(nil))
}

// SezzleEvent delivers an event about an order.
func (r *R) SezzleEvent(eventID, kind, id string) Response {
	return r.SezzleBody("webhook "+kind+" "+eventID, "szacct", sezzleKey, text(map[string]any{"uuid": eventID, "event": kind, "data_type": "order", "created_at": "2026-01-01T00:00:00Z",
		"data": map[string]any{"uuid": id, "reference_id": "a hint"}}))
}

func (r *R) SezzleBody(label, account, key, body string) Response {
	return r.Do(label, "POST", "/v1/webhooks/sezzle/"+r.Store+"/"+account, body, Header{"Sezzle-Signature": hexMAC(key, body), "X-Store-Slug": "-"})
}

// Moved states what Sezzle must have done because an engine asked for it.
func (r *R) Moved(captures, releases, refunds int) {
	c, l, f := 0, 0, 0
	for _, e := range r.Fake().Effects() {
		switch {
		case strings.HasPrefix(e, "sezzle capture "):
			c++
		case strings.HasPrefix(e, "sezzle release "):
			l++
		case strings.HasPrefix(e, "sezzle refund "):
			f++
		}
	}
	if c != captures || l != releases || f != refunds {
		r.fail("Sezzle made %d captures, %d releases and %d refunds, want %d, %d and %d: %v", c, l, f, captures, releases, refunds, r.Fake().Effects())
	}
}

// Asked states how often an engine asked for something, whatever came of it.
func (r *R) Asked(match string, want int) {
	n := 0
	for _, c := range r.Fake().Calls() {
		if strings.Contains(c, match) {
			n++
		}
	}
	if n != want {
		r.fail("%q was asked %d times, want %d", match, n, want)
	}
}

// AttemptIs states what the newest session must be.
func (r *R) AttemptIs(want string) {
	if got := r.Value("SELECT status FROM payment_attempt WHERE id = '" + r.Attempt("session") + "'"); got != want {
		r.fail("the attempt is %s, want %s", got, want)
	}
}

// JobOnAll runs a pass on every engine of the arm at the same moment, or twice on the only one.
func (r *R) JobOnAll(name string, ahead time.Duration) {
	engines := r.arm.Engines
	if len(engines) == 1 {
		engines = append(engines, engines[0])
	}
	done := make(chan error, len(engines))
	for _, e := range engines {
		go func() {
			res, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/?job=%s&store=%s&now=%d", e.Jobs, name, r.Store, time.Now().Add(ahead).UnixMilli()))
			if err == nil {
				if res.Body.Close(); res.StatusCode != 200 {
					err = fmt.Errorf("job %s on %s answered %d", name, e.Kind, res.StatusCode)
				}
			}
			done <- err
		}()
	}
	for range engines {
		if err := <-done; err != nil {
			r.fail("%v", err)
		}
	}
	r.note("job " + name + " on every engine")
}

// quietVerify and quietJob act without recording: the first while another step runs, the second to pass the time.
func (r *R) quietVerify() {
	_, _, _ = r.send(context.Background(), "POST", "/v1/shop/orders/"+r.Code+"/gateway-payment/"+r.Attempt("session")+"/verify", "", Header{"X-Receipt-Token": receipt})
}

func (r *R) quietJob(name string, ahead time.Duration) {
	was := len(r.log)
	r.Job(name, ahead)
	r.log = r.log[:was]
}
