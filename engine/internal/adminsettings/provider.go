package adminsettings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
)

// provider makes the calls that check or set up an account. None of them moves money.
type provider struct {
	http   *http.Client
	origin func(host string) string
	pause  time.Duration // before the one retry
}

func newProvider(test gateway.TestEndpoint) (provider, error) {
	origin, err := test.Origins("api.stripe.com", "sandbox.nmi.com", "secure.nmi.com", "sandbox.gateway.sezzle.com", "gateway.sezzle.com")
	return provider{http: gateway.NewHTTPClient(false), origin: origin, pause: 500 * time.Millisecond}, err
}

const checkTimeout = 15 * time.Second

// post sends one request and returns a successful answer. Its errors are safe to show: they hold nothing of the request.
func (p provider) post(ctx context.Context, name, url, contentType, body string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return "", errors.New(name + " verification failed")
	}
	req.Header.Set("Content-Type", contentType)
	res, err := p.http.Do(req)
	if err != nil {
		return "", errors.New(name + " could not be reached")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return "", errors.New("Gateway request did not return success")
	}
	text, err := gateway.ReadBody(res)
	if err != nil {
		return "", errors.New(name + " verification failed")
	}
	return text, nil
}

var (
	xmlTricks  = regexp.MustCompile(`(?i)<!DOCTYPE|<!ENTITY`)
	nmiAnswer  = regexp.MustCompile(`(?i)<nm_response>`)
	nmiRefusal = regexp.MustCompile(`(?i)authentication failed|invalid.*security.*key`)
)

// checkNMI asks for the transactions of one second in the year 2000: always none, and refused for a wrong key.
func (p provider) checkNMI(ctx context.Context, key secrets.Secret, mode string) error {
	host := "secure.nmi.com"
	if mode == "test" {
		host = "sandbox.nmi.com"
	}
	text, err := p.post(ctx, "NMI", p.origin(host)+"/api/query.php", "application/x-www-form-urlencoded",
		gateway.EncodeForm([]gateway.Field{{Name: "security_key", Value: key.Reveal()}, {Name: "start_date", Value: "20000101000000"}, {Name: "end_date", Value: "20000101000001"}}))
	switch {
	case err != nil:
		return err
	case xmlTricks.MatchString(text):
		return errors.New("Invalid NMI response")
	case !nmiAnswer.MatchString(text) || nmiRefusal.MatchString(text):
		return errors.New("NMI rejected the security key")
	}
	return nil
}

// checkSezzle asks for a session token.
func (p provider) checkSezzle(ctx context.Context, public, private secrets.Secret, mode string) error {
	host := "gateway.sezzle.com"
	if mode == "sandbox" {
		host = "sandbox.gateway.sezzle.com"
	}
	body, err := jsonx.Marshal(obj{kv("public_key", public.Reveal()), kv("private_key", private.Reveal())})
	if err != nil {
		return err
	}
	text, err := p.post(ctx, "Sezzle", p.origin(host)+"/v2/authentication", "application/json", string(body))
	if err != nil {
		return err
	}
	var answer map[string]any
	if json.Unmarshal([]byte(text), &answer) != nil || answer == nil {
		return errors.New("Sezzle verification failed") // never the text: it is the provider's
	}
	if token, _ := answer["token"].(string); token == "" {
		return errors.New("Sezzle rejected the public/private key pair")
	}
	return nil
}

// Stripe's account calls. internal/gateway/stripe has the payment calls and keeps its client private.

func (p provider) stripe(ctx context.Context, key secrets.Secret, method, path string, fields ...gateway.Field) (json.RawMessage, error) {
	var form strings.Builder
	for i, f := range fields {
		if i > 0 {
			form.WriteByte('&')
		}
		form.WriteString(gateway.Escape(f.Name, "-_.~[]") + "=" + gateway.Escape(f.Value, "-_.~[]"))
	}
	url, body, once := p.origin("api.stripe.com")+path, form.String(), ""
	if method == http.MethodPost {
		once = "sellright-" + adminreq.RandomHex(16) // lets Stripe recognise the retry
	} else if body != "" {
		url, body = url+"?"+body, ""
	}
	raw, again, err := p.stripeOnce(ctx, key, method, url, body, once)
	if again {
		time.Sleep(p.pause)
		raw, _, err = p.stripeOnce(ctx, key, method, url, body, once)
	}
	return raw, err
}

// stripeRefusal words a refusal for the admin: what Stripe wrote stays out of the answer.
func stripeRefusal(status int) error {
	switch status {
	case http.StatusUnauthorized:
		return errors.New("Stripe rejected the key")
	case http.StatusForbidden:
		return errors.New("The Stripe key does not have the permission this needs")
	case http.StatusTooManyRequests:
		return errors.New("Stripe is busy, try again shortly")
	}
	return errors.New("Stripe refused the request")
}

func (p provider) stripeOnce(ctx context.Context, key secrets.Secret, method, url, body, once string) (raw json.RawMessage, again bool, err error) {
	unreachable := errors.New("Stripe could not be reached")
	// A call that was sent is not cut off when the browser goes away: a created endpoint would lose its signing secret.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stripe.RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	if err != nil {
		return nil, false, unreachable
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+key.Reveal())
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Stripe-Version", stripe.APIVersion)
	req.Header.Set("User-Agent", "SellRight-Engine")
	if once != "" {
		req.Header.Set("Idempotency-Key", once)
	}
	res, err := p.http.Do(gateway.NoReplay(req))
	if err != nil {
		return nil, true, unreachable
	}
	defer res.Body.Close()
	raw, err = gateway.ReadCapped(res.Body, 8<<20)
	if err != nil {
		return nil, false, unreachable
	}
	var answer struct {
		Error json.RawMessage `json:"error"`
	}
	known := json.Unmarshal(raw, &answer) == nil
	advice := res.Header.Get("Stripe-Should-Retry")
	again = advice == "true" || advice != "false" && (res.StatusCode == http.StatusConflict || res.StatusCode >= 500)
	if !known || len(answer.Error) > 0 && string(answer.Error) != "null" || res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, again, stripeRefusal(res.StatusCode)
	}
	return raw, false, nil
}

func (p provider) checkStripe(ctx context.Context, key secrets.Secret, mode string) error {
	if !strings.Contains(key.Reveal(), "_"+mode+"_") {
		return errors.New("Key does not look like a Stripe " + mode + " secret key")
	}
	_, err := p.stripe(ctx, key, http.MethodGet, "/v1/balance")
	return err
}

type stripeEndpoint struct {
	ID       string            `json:"id"`
	URL      string            `json:"url"`
	Metadata map[string]string `json:"metadata"`
	Secret   secrets.Secret    `json:"secret"` // only in the answer to its creation
}

const managedBy = "sellright_managed"

type provisioned struct {
	id                 string
	secret             secrets.Secret // set when the endpoint is new
	created, recreated bool
}

// ensureWebhook finds the store's own endpoint or makes one. Stripe shows a signing secret once, so an endpoint whose secret is
// not stored here is replaced.
func (p provider) ensureWebhook(ctx context.Context, key secrets.Secret, marker, url, storedID string) (out provisioned, err error) {
	raw, err := p.stripe(ctx, key, http.MethodGet, "/v1/webhook_endpoints", gateway.Field{Name: "limit", Value: "100"})
	if err != nil {
		return out, err
	}
	var list struct {
		Data []stripeEndpoint `json:"data"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return out, stripeRefusal(http.StatusOK)
	}
	found := ""
	for _, e := range list.Data {
		if e.URL == url && e.Metadata[managedBy] == marker {
			found = e.ID
			break
		}
	}
	if found != "" && found == storedID {
		return provisioned{id: found}, nil
	}
	if found != "" {
		if _, err := p.stripe(ctx, key, http.MethodDelete, "/v1/webhook_endpoints/"+gateway.Escape(found, "-_.!~*'()")); err != nil {
			return out, err
		}
	}
	fields := []gateway.Field{{Name: "url", Value: url}}
	for i, event := range []string{"payment_intent.succeeded", "payment_intent.payment_failed", "charge.refunded", "charge.dispute.created"} {
		fields = append(fields, gateway.Field{Name: fmt.Sprintf("enabled_events[%d]", i), Value: event})
	}
	if raw, err = p.stripe(ctx, key, http.MethodPost, "/v1/webhook_endpoints", append(fields, gateway.Field{Name: "metadata[" + managedBy + "]", Value: marker})...); err != nil {
		return out, err
	}
	var made stripeEndpoint
	if json.Unmarshal(raw, &made) != nil || made.ID == "" || made.Secret == "" {
		return out, errors.New("Stripe did not return a webhook signing secret on create")
	}
	return provisioned{id: made.ID, secret: made.Secret, created: found == "", recreated: found != ""}, nil
}

type domain struct {
	Domain    string  `json:"domain"`
	ID        *string `json:"id"`
	Outcome   string  `json:"outcome"`
	Enabled   bool    `json:"enabled"`
	ApplePay  string  `json:"applePay"`
	GooglePay string  `json:"googlePay"`
	Error     string  `json:"error,omitempty"`
}

type stripeDomain struct {
	ID      string  `json:"id"`
	Name    string  `json:"domain_name"`
	Enabled bool    `json:"enabled"`
	Apple   *wallet `json:"apple_pay"`
	Google  *wallet `json:"google_pay"`
}

type wallet struct {
	Status string `json:"status"`
}

func (w *wallet) state() string {
	if w != nil && (w.Status == "active" || w.Status == "inactive") {
		return w.Status
	}
	return "unknown"
}

// ensureDomain registers one domain for the wallet buttons, or switches on or checks again the registration it has. A failure
// is the answer for this domain only.
func (p provider) ensureDomain(ctx context.Context, key secrets.Secret, name string) domain {
	failed := func(err error) domain {
		return domain{Domain: name, Outcome: "failed", ApplePay: "unknown", GooglePay: "unknown", Error: err.Error()}
	}
	call := func(method, path string, fields ...gateway.Field) (stripeDomain, error) {
		var d stripeDomain
		raw, err := p.stripe(ctx, key, method, path, fields...)
		if err == nil && json.Unmarshal(raw, &d) != nil {
			err = stripeRefusal(http.StatusOK)
		}
		return d, err
	}
	const path = "/v1/payment_method_domains"
	raw, err := p.stripe(ctx, key, http.MethodGet, path, gateway.Field{Name: "domain_name", Value: name}, gateway.Field{Name: "limit", Value: "1"})
	if err != nil {
		return failed(err)
	}
	var list struct {
		Data []stripeDomain `json:"data"`
	}
	if json.Unmarshal(raw, &list) != nil {
		return failed(stripeRefusal(http.StatusOK))
	}
	var d stripeDomain
	for _, x := range list.Data {
		if x.Name == name && d.ID == "" {
			d = x
		}
	}
	outcome, on := "unchanged", gateway.Field{Name: "enabled", Value: "true"}
	one := path + "/" + gateway.Escape(d.ID, "-_.!~*'()")
	switch {
	case d.ID == "":
		outcome = "created"
		d, err = call(http.MethodPost, path, gateway.Field{Name: "domain_name", Value: name}, on)
	case !d.Enabled:
		outcome = "updated"
		d, err = call(http.MethodPost, one, on)
	case d.Apple.state() != "active": // it may have been registered before the shop was live there
		outcome = "updated"
		d, err = call(http.MethodPost, one+"/validate")
	}
	if err != nil {
		return failed(err)
	}
	return domain{Domain: d.Name, ID: &d.ID, Outcome: outcome, Enabled: d.Enabled, ApplePay: d.Apple.state(), GooglePay: d.Google.state()}
}
