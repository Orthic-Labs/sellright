package paytest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Fault is what goes wrong with one provider call.
type Fault string

const (
	DropBefore  Fault = "drop_before"  // the connection dies and nothing happened
	DropAfter   Fault = "drop_after"   // the connection dies after the provider acted
	StallBefore Fault = "stall_before" // no answer until the engine's own deadline; nothing happened
	StallAfter  Fault = "stall_after"  // no answer, but the provider acted
	HoldBefore  Fault = "hold_before"  // waits for Release, then does nothing
	HoldAfter   Fault = "hold_after"   // the provider acted; the answer waits for Release
	Status500   Fault = "status_500"
	Garbage     Fault = "garbage" // 200 with a body that is not the provider's format
	EmptyObject Fault = "empty"   // 200 with an object that says nothing
	Decline     Fault = "decline"
	Duplicate   Fault = "duplicate"
	NoReference Fault = "no_reference"
	Processor   Fault = "processor_error"
	Pending     Fault = "pending"
	FailedLater Fault = "failed"
	Refused     Fault = "refused" // like failed, and counted as what it is: no money moved
)

type rule struct {
	match string
	fault Fault
	left  int
}

// Intent is a Stripe PaymentIntent of the fake.
type Intent struct {
	ID, Currency, Status, Secret string
	Amount                       int64
	Metadata                     map[string]string
	Error                        string
	order                        int
}

type refund struct {
	ID, Payment, Status, Key string
	Amount                   int64
	Metadata                 map[string]string
}

type sale struct {
	ID, OrderID, Condition, Kind string
	Amount                       string
	Card                         string
}

// Fake is Stripe, NMI and Sezzle for one engine. It keeps two records apart: every call it received, and what those calls did.
// A retried call shows in the first and must not show in the second.
type Fake struct {
	http *httptest.Server

	mu        sync.Mutex
	calls     []string
	effects   []string
	rules     []*rule
	intents   map[string]*Intent
	refunds   []*refund
	sales     []*sale
	checkouts []*SezzleOrder
	keys      map[string]string // idempotency key -> response body
	prefix    string
	seq       int
	pageAt    int // refunds per list page; 0 is Stripe's 100
	arrived   chan struct{}
	release   chan struct{}
}

func NewFake() *Fake {
	f := &Fake{}
	f.Reset("x")
	f.http = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

func (f *Fake) URL() string { return f.http.URL }
func (f *Fake) Close()      { f.http.CloseClientConnections(); f.http.Close() }

// Reset forgets everything. prefix keeps the ids of two scenarios apart.
func (f *Fake) Reset(prefix string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls, f.effects, f.rules, f.refunds, f.sales, f.seq, f.pageAt = nil, nil, nil, nil, nil, 0, 0
	f.checkouts = nil
	f.intents, f.keys, f.prefix = map[string]*Intent{}, map[string]string{}, prefix
	f.arrived, f.release = make(chan struct{}, 100), make(chan struct{})
}

// Fail makes the next n calls whose name contains match go wrong. Names are like "stripe POST /v1/refunds" and "nmi sale".
func (f *Fake) Fail(match string, fault Fault, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rules = append(f.rules, &rule{match, fault, n})
}

func (f *Fake) take(name string) Fault {
	for _, r := range f.rules {
		if r.left > 0 && strings.Contains(name, r.match) {
			r.left--
			return r.fault
		}
	}
	return ""
}

func (f *Fake) id(kind string) string {
	f.seq++
	return fmt.Sprintf("%s_%s_%d", kind, f.prefix, f.seq)
}

// With changes an intent, as the shopper or Stripe would.
func (f *Fake) With(id string, change func(*Intent)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if pi := f.intents[id]; pi != nil {
		was := pi.Status
		change(pi)
		if was != "succeeded" && pi.Status == "succeeded" {
			f.effects = append(f.effects, fmt.Sprintf("charge %s %d %s", pi.ID, pi.Amount, pi.Metadata["orderCode"]))
		}
	}
}

// Add puts an object there that the engine did not make.
func (f *Fake) Add(pi Intent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pi.order = len(f.intents)
	f.intents[pi.ID] = &pi
}

func (f *Fake) AddRefund(id, payment string, amount int64, status string, metadata map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refunds = append(f.refunds, &refund{ID: id, Payment: payment, Amount: amount, Status: status, Metadata: metadata})
}

// Refund returns the n-th refund the provider holds, or nil.
func (f *Fake) Refund(n int) *refund {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n >= len(f.refunds) {
		return nil
	}
	r := *f.refunds[n]
	return &r
}

// SetRefund changes the status of a refund, or an NMI transaction's condition.
func (f *Fake) SetRefund(n int, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refunds[n].Status = status
}

func (f *Fake) SetSales(change func(*sale)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.sales {
		change(s)
	}
}

func (f *Fake) PageSize(n int) { f.mu.Lock(); f.pageAt = n; f.mu.Unlock() }

func (f *Fake) Calls() []string   { f.mu.Lock(); defer f.mu.Unlock(); return slices.Clone(f.calls) }
func (f *Fake) Effects() []string { f.mu.Lock(); defer f.mu.Unlock(); return slices.Clone(f.effects) }

// WaitHeld returns when a held call has arrived.
func (f *Fake) WaitHeld(d time.Duration) bool {
	f.mu.Lock()
	c := f.arrived
	f.mu.Unlock()
	select {
	case <-c:
		return true
	case <-time.After(d):
		return false
	}
}

// Release lets held calls go on.
func (f *Fake) Release() {
	f.mu.Lock()
	defer f.mu.Unlock()
	close(f.release)
	f.release = make(chan struct{})
}

// secretFields never enter the record. The account's key is synthetic, but the habit is not.
var secretFields = []string{"security_key"}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	host, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	form, _ := url.ParseQuery(string(body))
	name := "stripe " + r.Method + " /" + path
	hosted := strings.HasSuffix(host, "sezzle.com")
	if hosted {
		form = nil
		name = "sezzle " + r.Method + " /" + path
	} else if host != "api.stripe.com" {
		name = "nmi " + form.Get("type")
		if strings.HasSuffix(path, "query.php") {
			name = "nmi query"
		}
	}
	for _, k := range secretFields {
		if form.Has(k) {
			form.Set(k, "set")
		}
	}
	key := r.Header.Get("Idempotency-Key")
	f.mu.Lock()
	fault := f.take(name + "?" + r.URL.RawQuery)
	line := name
	if q := r.URL.RawQuery; q != "" {
		line += "?" + q
	}
	if len(form) > 0 {
		line += " " + form.Encode()
	}
	if key != "" {
		line += " key=" + key
	}
	request := r.Header.Get("Sezzle-Request-Id")
	if hosted {
		if strings.HasSuffix(path, "/authentication") { // the body is the account's keys
			line += " " + host
		} else {
			line += " " + string(body)
		}
		if request != "" {
			line += " request=" + request
		}
	}
	f.calls = append(f.calls, line)
	acts := fault != DropBefore && fault != StallBefore && fault != HoldBefore && fault != Status500
	status, out := 200, ""
	if acts {
		if hosted {
			status, out = f.sezzle(r.Method, "/"+path, string(body), request)
		} else if host == "api.stripe.com" {
			status, out = f.stripe(r.Method, "/"+path, r.URL.Query(), form, key, fault)
		} else {
			out = f.nmi(name, form, fault)
		}
	}
	arrived, release := f.arrived, f.release
	f.mu.Unlock()
	switch fault {
	case DropBefore, DropAfter:
		panic(http.ErrAbortHandler)
	case StallBefore, StallAfter:
		<-r.Context().Done()
		return
	case HoldBefore, HoldAfter:
		arrived <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		if fault == HoldBefore {
			panic(http.ErrAbortHandler)
		}
	case Status500:
		status, out = 500, `{"error":{"type":"api_error","message":"down"}}`
	case Garbage:
		out = "<html>maintenance</html>"
	case EmptyObject:
		out = "{}"
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, out)
}

func text(v any) string { b, _ := json.Marshal(v); return string(b) }

func (f *Fake) intentJSON(pi *Intent) string {
	o := map[string]any{"id": pi.ID, "object": "payment_intent", "amount": pi.Amount, "currency": pi.Currency, "status": pi.Status, "metadata": pi.Metadata, "client_secret": pi.Secret,
		"latest_charge": nil, "last_payment_error": nil}
	if pi.Status == "succeeded" {
		o["latest_charge"] = map[string]any{"id": "ch_" + pi.ID, "object": "charge", "payment_method_details": map[string]any{"card": map[string]any{"brand": "visa", "last4": "4242"}}}
	}
	if pi.Error != "" {
		o["last_payment_error"] = map[string]any{"message": pi.Error}
	}
	return text(o)
}

func refundJSON(r *refund) map[string]any {
	return map[string]any{"id": r.ID, "object": "refund", "amount": r.Amount, "status": r.Status, "payment_intent": r.Payment, "metadata": r.Metadata}
}

const missing = `{"error":{"type":"invalid_request_error","code":"resource_missing","message":"No such object"}}`

func metadataOf(form url.Values) map[string]string {
	m := map[string]string{}
	for k := range form {
		if name, ok := strings.CutPrefix(k, "metadata["); ok {
			m[strings.TrimSuffix(name, "]")] = form.Get(k)
		}
	}
	return m
}

func (f *Fake) stripe(method, path string, query, form url.Values, key string, fault Fault) (int, string) {
	if key != "" && method == http.MethodPost {
		if out, seen := f.keys[key]; seen {
			return 200, out
		}
	}
	remember := func(out string) (int, string) {
		if key != "" {
			f.keys[key] = out
		}
		return 200, out
	}
	amount, _ := strconv.ParseInt(form.Get("amount"), 10, 64)
	id := strings.TrimPrefix(path, "/v1/payment_intents/")
	switch {
	case method == http.MethodPost && path == "/v1/payment_intents":
		pi := &Intent{ID: f.id("pi"), Amount: amount, Currency: form.Get("currency"), Status: "requires_payment_method", Metadata: metadataOf(form), order: len(f.intents)}
		pi.Secret = pi.ID + "_secret"
		f.intents[pi.ID] = pi
		return remember(f.intentJSON(pi))
	case method == http.MethodGet && path == "/v1/payment_intents/search":
		var out []*Intent
		for _, pi := range f.intents {
			if strings.Contains(query.Get("query"), "'"+pi.Metadata["orderCode"]+"'") {
				out = append(out, pi)
			}
		}
		slices.SortFunc(out, func(a, b *Intent) int { return a.order - b.order })
		rows := []json.RawMessage{}
		for _, pi := range out {
			rows = append(rows, json.RawMessage(f.intentJSON(pi)))
		}
		return 200, text(map[string]any{"object": "search_result", "data": rows, "has_more": false, "next_page": nil})
	case method == http.MethodPost && strings.HasSuffix(id, "/cancel"):
		pi := f.intents[strings.TrimSuffix(id, "/cancel")]
		if pi == nil {
			return 404, missing
		}
		if pi.Status == "succeeded" || pi.Status == "processing" {
			return 400, `{"error":{"type":"invalid_request_error","code":"payment_intent_unexpected_state","message":"cannot be canceled"}}`
		}
		pi.Status = "canceled"
		return remember(f.intentJSON(pi))
	case method == http.MethodGet && strings.HasPrefix(path, "/v1/payment_intents/"):
		if pi := f.intents[id]; pi != nil {
			return 200, f.intentJSON(pi)
		}
		return 404, missing
	case method == http.MethodPost && path == "/v1/refunds":
		r := &refund{ID: f.id("re"), Payment: form.Get("payment_intent"), Amount: amount, Status: "succeeded", Metadata: metadataOf(form), Key: key}
		switch fault {
		case Pending:
			r.Status = "pending"
		case FailedLater, Refused:
			r.Status = "failed"
		case Decline:
			return 400, `{"error":{"type":"invalid_request_error","message":"already refunded"}}`
		}
		f.refunds = append(f.refunds, r)
		if fault != Refused {
			f.effects = append(f.effects, fmt.Sprintf("refund %s %s %d", r.ID, r.Payment, r.Amount))
		}
		return remember(text(refundJSON(r)))
	case method == http.MethodGet && path == "/v1/refunds":
		rows, more, after := []any{}, false, query.Get("starting_after")
		size := f.pageAt
		if size == 0 {
			size = 100
		}
		for _, r := range f.refunds {
			switch {
			case r.Payment != query.Get("payment_intent"):
			case after != "":
				if r.ID == after {
					after = ""
				}
			case len(rows) == size:
				more = true
			default:
				rows = append(rows, refundJSON(r))
			}
		}
		return 200, text(map[string]any{"object": "list", "data": rows, "has_more": more})
	}
	return 404, missing
}

func (f *Fake) nmi(name string, form url.Values, fault Fault) string {
	answer := func(pairs ...string) string {
		v := url.Values{}
		for i := 0; i < len(pairs); i += 2 {
			v.Set(pairs[i], pairs[i+1])
		}
		return v.Encode()
	}
	switch name {
	case "nmi sale", "nmi refund":
		switch fault {
		case Decline:
			return answer("response", "2", "responsetext", "DECLINE", "transactionid", f.id("nmi"), "response_code", "200")
		case Duplicate:
			return answer("response", "3", "responsetext", "Duplicate transaction REFID:1", "transactionid", "", "response_code", "300")
		case Processor:
			return answer("response", "3", "responsetext", "Processor error", "transactionid", f.id("nmi"), "response_code", "400")
		}
		s := &sale{ID: f.id("nmi"), OrderID: form.Get("orderid"), Amount: form.Get("amount"), Condition: "pendingsettlement", Kind: strings.TrimPrefix(name, "nmi ")}
		f.sales = append(f.sales, s)
		kind := "charge"
		if s.Kind == "refund" {
			kind = "refund"
		}
		f.effects = append(f.effects, fmt.Sprintf("%s %s %s", kind, s.ID, s.Amount))
		if fault == NoReference {
			return answer("response", "1", "responsetext", "SUCCESS", "response_code", "100")
		}
		return answer("response", "1", "responsetext", "SUCCESS", "transactionid", s.ID, "response_code", "100", "avsresponse", "Y", "cvvresponse", "M")
	case "nmi query":
		var b strings.Builder
		b.WriteString(`<?xml version="1.0"?><nm_response>`)
		for _, s := range f.sales {
			if s.OrderID != form.Get("order_id") || form.Has("transaction_id") && form.Get("transaction_id") != s.ID {
				continue
			}
			fmt.Fprintf(&b, `<transaction><transaction_id>%s</transaction_id><order_id>%s</order_id><condition>%s</condition><currency>USD</currency>`, s.ID, s.OrderID, s.Condition)
			if s.Card != "" {
				fmt.Fprintf(&b, `<cc_number>%s</cc_number>`, s.Card)
			}
			success := "1"
			if s.Condition == "failed" {
				success = "0"
			}
			fmt.Fprintf(&b, `<action><action_type>%s</action_type><amount>%s</amount><success>%s</success></action></transaction>`, s.Kind, s.Amount, success)
		}
		b.WriteString(`</nm_response>`)
		return b.String()
	}
	return answer("response", "3", "responsetext", "unsupported")
}
