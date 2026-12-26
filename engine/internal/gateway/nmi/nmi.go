// Package nmi is the NMI gateway client: tokenized sales, refunds, the read-only transaction query and the chargeback
// signature. No money request is ever sent twice.
package nmi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

const (
	sandboxHost    = "sandbox.nmi.com"
	productionHost = "secure.nmi.com"
	requestTimeout = 15 * time.Second // connect, headers and body together
)

// Shopper-facing copy. The gateway's own text stays in metadata: it can leak processor and fraud-rule detail.
const (
	DeclineMessage      = "Payment declined. Please try a different card or payment method."
	DuplicateMessage    = "Payment declined: it matches a payment just made with the same card and amount. Check your email for an order confirmation before trying again."
	VerificationMessage = "Payment rejected: the card address or security code did not match. Please check your details or use a different card."
)

// configFault recognises the gateway's misconfiguration texts. alreadySettled recognises a void that came too late, the
// only case where a refund may follow it. duplicate is NMI refusing this sale as a repeat.
var (
	configFault    = regexp.MustCompile(`(?i)authentication failed|security_key|merchant inactive`)
	alreadySettled = regexp.MustCompile(`(?i)settled|batch|too late|original transaction not found`)
	duplicate      = regexp.MustCompile(`(?i)duplicate`)
)

// Client is safe for concurrent use.
type Client struct {
	http    *http.Client
	origin  func(host string) string
	log     *slog.Logger
	timeout time.Duration
}

var _ gateway.Provider = (*Client)(nil)

func New(log *slog.Logger, test gateway.TestEndpoint) (*Client, error) {
	origin, err := test.Origins(sandboxHost, productionHost)
	if err != nil {
		return nil, err
	}
	return &Client{http: gateway.NewHTTPClient(true), origin: origin, log: log, timeout: requestTimeout}, nil
}

func (*Client) Method() gateway.Method { return gateway.NMI }
func (*Client) RequiresRedirect() bool { return false }

// OrderReference is the NMI orderid of a sale: the order code, which staff search by, plus a short attempt suffix so
// each attempt is unique for the duplicate check and the recovery query. The attempt row stores the same value.
func OrderReference(orderCode, attemptID string) string {
	suffix := gateway.SliceUTF16(strings.ReplaceAll(attemptID, "-", ""), 8)
	return gateway.SliceUTF16(orderCode, 64-1-len(suffix)) + "-" + suffix // NMI takes 64 characters; a long code gives way, never the suffix (#476)
}

// host refuses to send a live account anywhere but the production host.
func host(a *gateway.Account) (string, error) {
	switch env := a.Environment(); {
	case env == gateway.Production:
		return productionHost, nil
	case env == gateway.Sandbox && a.Mode == gateway.Test:
		return sandboxHost, nil
	default:
		return "", errors.New("Invalid NMI live environment")
	}
}

// post sends one form and returns the response text. It detaches from the caller's cancellation: a shopper who closes
// the tab must not turn a sale in flight into an unknown one.
func (c *Client) post(ctx context.Context, a *gateway.Account, path string, fields []gateway.Field) (string, error) {
	h, err := host(a)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.origin(h)+path, strings.NewReader(gateway.EncodeForm(fields)))
	if err != nil {
		return "", err
	}
	for k, v := range map[string]string{ // what the source's fetch sends
		"Content-Type": "application/x-www-form-urlencoded", "Accept": "*/*", "Accept-Language": "*",
		"Sec-Fetch-Mode": "cors", "User-Agent": "node"} {
		req.Header.Set(k, v)
	}
	res, err := c.http.Do(gateway.NoReplay(req))
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	return gateway.ReadBody(res)
}

// transact returns an error for every outcome that is not a readable NMI answer. The caller cannot know whether such a
// request took effect.
func (c *Client) transact(ctx context.Context, a *gateway.Account, fields ...gateway.Field) (gateway.Form, error) {
	if a.SecurityKey == "" {
		return nil, gateway.ErrNoNMIKey
	}
	fields = append(fields, gateway.Field{Name: "security_key", Value: a.SecurityKey.Reveal()})
	if a.Mode == gateway.Test && a.Environment() == gateway.Production {
		// Existing merchant accounts test per transaction on the production host. Without this flag it is a real charge.
		fields = append(fields, gateway.Field{Name: "test_mode", Value: "enabled"})
	}
	body, err := c.post(ctx, a, "/api/transact.php", fields)
	if err != nil {
		return nil, err
	}
	form := gateway.ParseForm(body)
	switch text(form.Get("response")) {
	case "1", "2", "3":
		return form, nil
	default:
		return nil, errors.New("Invalid NMI response")
	}
}

func text(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// amount is minor units as the decimal string NMI expects.
func amount(minor int64) string { return fmt.Sprintf("%d.%02d", minor/100, minor%100) }

// warnConfig raises a gateway misconfiguration. The provider's text is not logged.
func (c *Client) warnConfig(ctx context.Context, response *string, where string) {
	if configFault.MatchString(text(response)) {
		c.log.ErrorContext(ctx, "NMI CONFIG FAULT", "where", where)
	}
}

func meta(v any) json.RawMessage {
	b, err := jsonx.Marshal(v)
	if err != nil { // unreachable: only strings, booleans and marshalled identities go in
		return json.RawMessage(`{"needsReconciliation":true,"reason":"metadata_unavailable"}`)
	}
	return b
}

type unresolvedMeta struct {
	NeedsReconciliation bool   `json:"needsReconciliation"`
	Reason              string `json:"reason"`
}

type codes struct {
	AVS *string `json:"avs"`
	CVV *string `json:"cvv"`
}

type refusedMeta struct {
	ResponseText *string `json:"responseText"`
	ResponseCode *string `json:"responseCode"`
	codes
}

func unknownPayment(ref *string, metadata any) gateway.PaymentResult {
	return gateway.PaymentResult{State: gateway.Pending, ProviderRef: ref,
		ErrorMessage: gateway.Ptr("Payment requires reconciliation"), Metadata: meta(metadata)}
}

// saleToken accepts only a non-blank string of at most 4096 units. An object here would be raw card fields.
func saleToken(raw json.RawMessage) (string, bool) {
	var s *string
	if json.Unmarshal(raw, &s) != nil || s == nil || jsnum.Trim(*s) == "" || jsnum.Len(*s) > 4096 {
		return "", false
	}
	return *s, true
}

func billingFields(address map[string]any) []gateway.Field {
	var out []gateway.Field
	for _, f := range [][3]string{
		{"address1", "streetLine1", "line1"}, {"address2", "streetLine2", "line2"}, {"city", "city", ""},
		{"state", "province", ""}, {"zip", "postalCode", ""}, {"country", "countryCode", "country"},
	} {
		v := address[f[1]]
		if v == nil && f[2] != "" {
			v = address[f[2]]
		}
		if s, ok := v.(string); ok {
			out = append(out, gateway.Field{Name: f[0], Value: gateway.SliceUTF16(s, 255)})
		}
	}
	return out
}

// CreatePayment charges a tokenized card once.
func (c *Client) CreatePayment(ctx context.Context, in gateway.PaymentInput) gateway.PaymentResult {
	token, ok := saleToken(in.Token)
	if !ok || in.AttemptID == "" || !gateway.ValidInput(in.Account, gateway.NMI, in.StoreID, in.Amount, in.Currency) {
		return gateway.Fail("NMI requires a payment token and trusted attempt")
	}
	a := in.Account
	form, err := c.transact(ctx, a, append([]gateway.Field{
		{Name: "type", Value: "sale"}, {Name: "payment_token", Value: token},
		{Name: "orderid", Value: OrderReference(in.OrderCode, in.AttemptID)},
		{Name: "orderdescription", Value: gateway.SliceUTF16("Order "+in.OrderCode, 255)},
		{Name: "amount", Value: amount(in.Amount)}, {Name: "currency", Value: in.Currency},
	}, billingFields(in.BillingAddress)...)...)
	if err != nil {
		return unknownPayment(nil, unresolvedMeta{true, "sale_outcome_unknown"})
	}
	ref, response := form.Get("transactionid"), form.Get("responsetext")
	card := codes{form.Get("avsresponse"), form.Get("cvvresponse")}
	refused := refusedMeta{response, form.Get("response_code"), card}
	processed := text(ref) != "" // the gateway created a transaction
	switch text(form.Get("response")) {
	case "1":
		if processed {
			return c.approved(ctx, in, *ref, card)
		}
	case "2":
		return gateway.PaymentResult{State: gateway.Declined, ProviderRef: ref,
			ErrorMessage: gateway.Ptr(DeclineMessage), Metadata: meta(refused)}
	case "3":
		c.warnConfig(ctx, response, "sale")
		// A duplicate rejection refuses this sale: nothing was processed for it, and the earlier identical sale is its
		// own attempt with its own outcome. Any other error without a transaction id processed nothing either.
		if duplicate.MatchString(text(response)) {
			return gateway.PaymentResult{State: gateway.Declined, ProviderRef: ref,
				ErrorMessage: gateway.Ptr(DuplicateMessage), Metadata: meta(struct {
					Reason string `json:"reason"`
					refusedMeta
				}{"duplicate_transaction", refused})}
		}
		if !processed {
			return gateway.PaymentResult{State: gateway.Failed, ErrorMessage: gateway.Ptr(DeclineMessage), Metadata: meta(refused)}
		}
	}
	return unknownPayment(ref, struct {
		unresolvedMeta
		codes
	}{unresolvedMeta{true, "sale_response_requires_reconciliation"}, card})
}

// approved settles the sale, or reverses it when a live card failed address or security-code verification.
func (c *Client) approved(ctx context.Context, in gateway.PaymentInput, ref string, card codes) gateway.PaymentResult {
	a := in.Account
	avs, cvv := text(card.AVS), text(card.CVV)
	if a.Mode != gateway.Live || (avs != "N" && avs != "C" && cvv != "N") {
		return gateway.PaymentResult{State: gateway.Settled, ProviderRef: &ref, Metadata: meta(struct {
			Gateway json.RawMessage `json:"gateway"`
			codes
		}{a.Identity(), card})}
	}
	type reversedMeta struct {
		Reversed  bool    `json:"reversed"`
		Reversal  string  `json:"reversal"`
		RefundRef *string `json:"refundRef,omitempty"`
		codes
		Gateway json.RawMessage `json:"gateway"`
	}
	declined := func(m reversedMeta) gateway.PaymentResult {
		return gateway.PaymentResult{State: gateway.Declined, ProviderRef: &ref,
			ErrorMessage: gateway.Ptr(VerificationMessage), Metadata: meta(m)}
	}
	// The void is sent once. An ambiguous void is not followed by a refund: the missing answer can mean it succeeded.
	if void, err := c.transact(ctx, a, gateway.Field{Name: "type", Value: "void"}, gateway.Field{Name: "transactionid", Value: ref}); err == nil {
		if text(void.Get("response")) == "1" {
			return declined(reversedMeta{true, "void", nil, card, a.Identity()})
		}
		c.warnConfig(ctx, void.Get("responsetext"), "void")
		if alreadySettled.MatchString(text(void.Get("responsetext"))) {
			r := c.RefundPayment(ctx, gateway.RefundInput{Account: a, ProviderRef: ref, Amount: in.Amount,
				Currency: in.Currency, IdempotencyKey: in.AttemptID + ":avs-reversal"})
			if r.State == gateway.Settled {
				return declined(reversedMeta{true, "refund", r.ProviderRef, card, a.Identity()})
			}
		}
	}
	// An approved charge the policy rejected is still live. Keep it reserved instead of guessing.
	c.log.ErrorContext(ctx, "NMI AVS/CVV reversal unconfirmed — manual review", "attemptId", in.AttemptID, "ref", ref, "avs", avs, "cvv", cvv)
	return unknownPayment(&ref, struct {
		unresolvedMeta
		ManualReview bool `json:"manualReview"`
		codes
	}{unresolvedMeta{true, "verification_reversal_unconfirmed"}, true, card})
}

// RefundPayment refunds once. Only an explicit decline is Failed: a processor error, a duplicate or an approval with no
// reference does not prove that no money moved, so the refund stays reserved.
func (c *Client) RefundPayment(ctx context.Context, in gateway.RefundInput) gateway.RefundResult {
	result := func(s gateway.State, ref *string, msg string) gateway.RefundResult {
		return gateway.RefundResult{State: s, ProviderRef: ref, ErrorMessage: &msg}
	}
	if !gateway.ValidInput(in.Account, gateway.NMI, in.StoreID, in.Amount, in.Currency) || in.ProviderRef == "" || in.IdempotencyKey == "" {
		return result(gateway.Failed, nil, "Invalid NMI refund context")
	}
	form, err := c.transact(ctx, in.Account,
		gateway.Field{Name: "type", Value: "refund"}, gateway.Field{Name: "transactionid", Value: in.ProviderRef},
		gateway.Field{Name: "amount", Value: amount(in.Amount)}, gateway.Field{Name: "currency", Value: in.Currency},
		gateway.Field{Name: "orderid", Value: in.IdempotencyKey})
	if err != nil {
		return result(gateway.Pending, nil, "NMI refund outcome is unknown")
	}
	response, ref := text(form.Get("response")), form.Get("transactionid")
	if response == "1" && text(ref) != "" {
		return gateway.RefundResult{State: gateway.Settled, ProviderRef: ref}
	}
	if response == "2" {
		return result(gateway.Failed, nil, "NMI declined the refund")
	}
	c.warnConfig(ctx, form.Get("responsetext"), "refund")
	return result(gateway.Pending, nil, "NMI refund requires reconciliation")
}
