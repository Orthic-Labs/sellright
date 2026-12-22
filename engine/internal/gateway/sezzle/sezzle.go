// Package sezzle is the Sezzle client: hosted checkout sessions, verification, capture, release and refunds, and the
// signature and shape of Sezzle's webhooks.
//
// Money moves in three calls: capture, release and refund. Each carries a request id that is the same for every repeat
// of one decision, so Sezzle does it once. Each is sent once per call here, and an answer that is not clear is an error
// or Pending: the order is read again to learn what happened.
package sezzle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

const (
	productionHost = "gateway.sezzle.com"
	sandboxHost    = "sandbox.gateway.sezzle.com"
	// A session's page is on these hosts and nowhere else: the shopper is sent there.
	productionCheckout = "checkout.sezzle.com"
	sandboxCheckout    = "sandbox.checkout.sezzle.com"

	authTimeout    = 15 * time.Second
	requestTimeout = 20 * time.Second
)

// Client talks to Sezzle. It is safe for concurrent use and keeps no token: every call signs in, as the source does.
type Client struct {
	http                 *http.Client
	origin               func(host string) string
	authTimeout, timeout time.Duration
}

var _ gateway.Provider = (*Client)(nil)

func New(test gateway.TestEndpoint) (*Client, error) {
	origin, err := test.Origins(productionHost, sandboxHost)
	if err != nil {
		return nil, err
	}
	return &Client{http: gateway.NewHTTPClient(true), origin: origin, authTimeout: authTimeout, timeout: requestTimeout}, nil
}

func (*Client) Method() gateway.Method { return gateway.Sezzle }
func (*Client) RequiresRedirect() bool { return true }

// ErrUnreadable is an answer of Sezzle's that is not the JSON it should be.
var ErrUnreadable = errors.New("Sezzle answer is unreadable")

// failure gives a failed call the text the source stores for it. The transport's own text can hold the URL. reading says
// that the answer had begun.
func failure(err error, reading bool) error {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("The operation was aborted due to timeout")
	case strings.HasPrefix(err.Error(), "gateway "): // from ReadBody: a status, an empty body, a size
		return errors.New("G" + err.Error()[1:])
	case reading:
		return errors.New("terminated")
	}
	return errors.New("fetch failed")
}

func (c *Client) send(ctx context.Context, timeout time.Duration, method, url string, body any, token, requestID string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var payload []byte
	if body != nil {
		var err error
		if payload, err = jsonx.Marshal(body); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(payload))
	if err != nil {
		return errors.New("fetch failed")
	}
	for k, v := range map[string]string{ // what the source's fetch sends
		"Content-Type": "application/json", "Accept": "*/*", "Accept-Language": "*", "Sec-Fetch-Mode": "cors", "User-Agent": "node"} {
		req.Header.Set(k, v)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if requestID != "" {
		req.Header.Set("Sezzle-Request-Id", requestID)
	}
	res, err := c.http.Do(gateway.NoReplay(req))
	if err != nil {
		return failure(err, false)
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 && res.StatusCode < 400 && res.Header.Get("Location") != "" { // a redirect is never followed
		return errors.New("fetch failed")
	}
	text, err := gateway.ReadBody(res)
	if err != nil {
		return failure(err, true)
	}
	raw := bytes.TrimSpace([]byte(text))
	if !json.Valid(raw) {
		return ErrUnreadable
	}
	if out == nil {
		return nil
	}
	if raw[0] != '{' { // some other JSON has none of the fields, and null cannot be asked for them
		if raw[0] == 'n' {
			return ErrUnreadable
		}
		return nil
	}
	if json.Unmarshal(raw, out) != nil {
		return ErrUnreadable
	}
	return nil
}

// request signs in and makes one call. It detaches from the caller's cancellation: a shopper who closes the tab must not
// turn a call that moves money into an unknown one.
func (c *Client) request(ctx context.Context, a *gateway.Account, method, path string, body any, requestID string, out any) error {
	if a.Method != gateway.Sezzle || a.PublicKey == "" || a.PrivateKey == "" {
		return errors.New("Sezzle account is not configured")
	}
	base := c.origin(productionHost)
	if a.Mode == gateway.Test {
		base = c.origin(sandboxHost)
	}
	ctx = context.WithoutCancel(ctx)
	var signedIn struct {
		Token loose `json:"token"`
	}
	keys := struct {
		Public  string `json:"public_key"`
		Private string `json:"private_key"`
	}{a.PublicKey.Reveal(), a.PrivateKey.Reveal()}
	if err := c.send(ctx, c.authTimeout, http.MethodPost, base+"/v2/authentication", keys, "", "", &signedIn); err != nil {
		return err
	}
	if signedIn.Token == "" {
		return errors.New("Sezzle authentication failed")
	}
	return c.send(ctx, c.timeout, method, base+"/v2"+path, body, string(signedIn.Token), requestID, out)
}

func orderPath(ref string) string { return "/order/" + gateway.Escape(ref, "-_.!~*'()") }

// GetOrder reads an order. The caller compares its identity: the answer proves nothing by itself.
func (c *Client) GetOrder(ctx context.Context, a gateway.Account, ref string) (*Order, error) {
	var o Order
	if err := c.request(ctx, &a, http.MethodGet, orderPath(ref), nil, "", &o); err != nil {
		return nil, err
	}
	return &o, nil
}

// CaptureOrder takes the whole authorised amount. requestID is the decision's: a repeat after a lost answer is the same
// capture. The error says only that this call gave no clear answer.
func (c *Client) CaptureOrder(ctx context.Context, a gateway.Account, ref string, m Money, requestID string) error {
	return c.request(ctx, &a, http.MethodPost, orderPath(ref)+"/capture", struct {
		Amount  Money `json:"capture_amount"`
		Partial bool  `json:"partial_capture"`
	}{m, false}, requestID, nil)
}

// ReleaseOrder gives an uncaptured authorisation back.
func (c *Client) ReleaseOrder(ctx context.Context, a gateway.Account, ref string, m Money, requestID string) error {
	return c.request(ctx, &a, http.MethodPost, orderPath(ref)+"/release", m, requestID, nil)
}

// RefundPayment refunds once. Without a clear answer the refund stays reserved.
func (c *Client) RefundPayment(ctx context.Context, in gateway.RefundInput) gateway.RefundResult {
	result := func(s gateway.State, msg string) gateway.RefundResult {
		return gateway.RefundResult{State: s, ErrorMessage: &msg}
	}
	if !gateway.ValidInput(in.Account, gateway.Sezzle, in.StoreID, in.Amount, in.Currency) || in.ProviderRef == "" || in.IdempotencyKey == "" {
		return result(gateway.Failed, "Invalid Sezzle refund context")
	}
	var out struct {
		UUID loose `json:"uuid"`
	}
	if err := c.request(ctx, in.Account, http.MethodPost, orderPath(in.ProviderRef)+"/refund", Money{in.Amount, in.Currency}, in.IdempotencyKey, &out); err != nil {
		return result(gateway.Pending, "Sezzle refund outcome is unknown")
	}
	if out.UUID == "" {
		return result(gateway.Pending, "Sezzle refund requires reconciliation")
	}
	return gateway.RefundResult{State: gateway.Settled, ProviderRef: gateway.Ptr(string(out.UUID))}
}

// Session is a hosted checkout page.
type Session struct{ ProviderRef, CheckoutURL string }

// CreateSession opens the page an attempt is paid on. It moves no money. An error does not mean that there is no session:
// a shopper cannot reach it, but its webhooks can still arrive and are matched by the attempt's id.
func (c *Client) CreateSession(ctx context.Context, in SessionInput) (Session, error) {
	if !gateway.ValidInput(&in.Account, gateway.Sezzle, in.Account.StoreID, in.Amount, in.Currency) || in.AttemptID == "" || len(in.Items) == 0 {
		return Session{}, errors.New("Invalid Sezzle session context")
	}
	total := in.Shipping + in.Tax - in.Discount
	for _, i := range in.Items {
		total += i.Price.Cents * i.Quantity
	}
	if total != in.Amount {
		return Session{}, errors.New("Sezzle session totals do not reconcile")
	}
	type link struct {
		Href   string `json:"href"`
		Method string `json:"method"`
	}
	type discount struct {
		Name   string `json:"name"`
		Amount Money  `json:"amount"`
	}
	type order struct {
		Intent      string     `json:"intent"`
		ReferenceID string     `json:"reference_id"`
		Description string     `json:"description"`
		Items       []Item     `json:"items"`
		Amount      Money      `json:"order_amount"`
		Shipping    Money      `json:"shipping_amount"`
		Tax         Money      `json:"tax_amount"`
		Discounts   []discount `json:"discounts,omitempty"`
	}
	money := func(cents int64) Money { return Money{cents, in.Currency} }
	o := order{"CAPTURE", in.AttemptID, in.Description, in.Items, money(in.Amount), money(in.Shipping), money(in.Tax), nil}
	if in.Discount != 0 {
		o.Discounts = []discount{{in.DiscountLabel, money(in.Discount)}}
	}
	var out struct {
		Order struct {
			UUID        loose `json:"uuid"`
			CheckoutURL loose `json:"checkout_url"`
		} `json:"order"`
	}
	err := c.request(ctx, &in.Account, http.MethodPost, "/session", struct {
		Complete link     `json:"complete_url"`
		Cancel   link     `json:"cancel_url"`
		Customer Customer `json:"customer"`
		Order    order    `json:"order"`
	}{link{in.CompleteURL, "GET"}, link{in.CancelURL, "GET"}, in.Customer, o}, "", &out)
	if err != nil {
		return Session{}, err
	}
	if out.Order.UUID == "" || out.Order.CheckoutURL == "" {
		return Session{}, errors.New("Sezzle session response is incomplete")
	}
	host := productionCheckout
	if in.Account.Mode == gateway.Test {
		host = sandboxCheckout
	}
	u, err := url.Parse(string(out.Order.CheckoutURL))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || !strings.EqualFold(u.Hostname(), host) || u.User != nil || u.Opaque != "" {
		return Session{}, errors.New("Untrusted Sezzle checkout URL")
	}
	u.Host = strings.TrimSuffix(strings.ToLower(u.Host), ":443")
	if u.Path == "" {
		u.Path = "/"
	}
	return Session{string(out.Order.UUID), u.String()}, nil
}

func meta(v any) json.RawMessage {
	b, err := jsonx.Marshal(v)
	if err != nil { // unreachable: only strings, booleans and JSON that was parsed go in
		return json.RawMessage(`{"needsReconciliation":true,"reason":"metadata_unavailable"}`)
	}
	return b
}

func pending(ref, reason string) gateway.PaymentResult {
	return gateway.PaymentResult{State: gateway.Pending, ProviderRef: &ref, ErrorMessage: gateway.Ptr("Sezzle payment requires reconciliation"), Metadata: meta(struct {
		N      bool   `json:"needsReconciliation"`
		Reason string `json:"reason"`
	}{true, reason})}
}

// CreatePayment reports what became of a session: the shopper pays on Sezzle's page, so there is nothing to charge here.
func (c *Client) CreatePayment(ctx context.Context, in gateway.PaymentInput) gateway.PaymentResult {
	result, _ := c.Verify(ctx, in)
	return result
}

// Verify is CreatePayment with the provider's own status, "" when the order could not be read or is not this attempt's.
// Token is the Sezzle order's id and AttemptID the reference the session was opened with.
func (c *Client) Verify(ctx context.Context, in gateway.PaymentInput) (gateway.PaymentResult, string) {
	var ref string
	if json.Unmarshal(in.Token, &ref) != nil || ref == "" || in.AttemptID == "" || !gateway.ValidInput(in.Account, gateway.Sezzle, in.StoreID, in.Amount, in.Currency) {
		return gateway.Fail("Invalid Sezzle verification context"), ""
	}
	o, err := c.GetOrder(ctx, *in.Account, ref)
	if err != nil {
		return pending(ref, "verification_unavailable"), ""
	}
	want := Money{in.Amount, in.Currency}
	if string(o.UUID) != ref || !o.Matches(in.AttemptID, want) {
		return pending(ref, "order_identity_or_amount_mismatch"), ""
	}
	status := o.Status(want, time.Now())
	captured, refs, valid := o.captured(want.Currency)
	type settled struct {
		Gateway json.RawMessage `json:"gateway"`
		Refs    []string        `json:"captureRefs"`
	}
	switch {
	case !valid:
		return pending(ref, "invalid_capture"), status
	case captured != 0 && captured != in.Amount:
		return pending(ref, "partial_or_excess_capture"), status
	case o.disputed() || len(o.Authorization.Refunds) > 0:
		r := pending(ref, "")
		r.Metadata = meta(struct {
			N       bool              `json:"needsReconciliation"`
			Reason  string            `json:"reason"`
			Refs    []string          `json:"captureRefs"`
			Refunds []json.RawMessage `json:"refunds"`
			Dispute json.RawMessage   `json:"dispute"`
		}{true, "refund_or_dispute_requires_reconciliation", refs, o.Authorization.rawRefunds(), orNull(o.Dispute)})
		return r, status
	case captured == 0 && o.refused():
		return gateway.PaymentResult{State: gateway.Declined, ProviderRef: &ref, Metadata: meta(struct {
			Gateway json.RawMessage `json:"gateway"`
			Status  string          `json:"checkoutStatus"`
		}{in.Account.Identity(), string(o.CheckoutStatus)})}, status
	case captured == 0 && o.Expired(time.Now()):
		return pending(ref, "authorization_expired_requires_reconciliation"), status
	}
	state := gateway.Pending
	if captured == in.Amount {
		state = gateway.Settled
	} else if o.Approved() {
		state = gateway.Authorized
	}
	return gateway.PaymentResult{State: state, ProviderRef: &ref, Metadata: meta(settled{in.Account.Identity(), refs})}, status
}
