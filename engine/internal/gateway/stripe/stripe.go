package stripe

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Creds is one mode's credential set. An empty field is not configured.
type Creds struct{ SecretKey, WebhookSecret, PublishableKey gateway.Credential }

// EnvCreds is the server-configured set per mode.
type EnvCreds struct{ Test, Live Creds }

// CredsFromEnv reads STRIPE_*: the per-mode variable, else the older single-key one. The single key backs both modes,
// which is why every use checks the mode inside the key.
func CredsFromEnv(get func(string) (string, bool)) EnvCreds {
	pick := func(name, mode string) gateway.Credential {
		if v, ok := get(name + mode); ok {
			return gateway.Credential(v)
		}
		v, _ := get(name)
		return gateway.Credential(v)
	}
	set := func(mode string) Creds {
		return Creds{pick("STRIPE_SECRET_KEY", mode), pick("STRIPE_WEBHOOK_SECRET", mode), pick("STRIPE_PUBLISHABLE_KEY", mode)}
	}
	return EnvCreds{Test: set("_TEST"), Live: set("_LIVE")}
}

// For returns the set for mode, empty for anything but test and live.
func (e EnvCreds) For(mode gateway.Mode) Creds {
	switch mode {
	case gateway.Test:
		return e.Test
	case gateway.Live:
		return e.Live
	default:
		return Creds{}
	}
}

func forMode(key gateway.Credential, mode gateway.Mode, prefixes ...string) bool {
	k := key.Reveal()
	if !mode.Valid() || !strings.Contains(k, "_"+string(mode)+"_") {
		return false
	}
	for _, p := range prefixes {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// Configured is true only for a secret or restricted key of this mode. A test key in the live slot, or a publishable
// key pasted as the secret, reads as not configured.
func (c Creds) Configured(mode gateway.Mode) bool { return forMode(c.SecretKey, mode, "sk_", "rk_") }

// Publishable returns the browser key, or "" when it is not a publishable key of this mode.
func (c Creds) Publishable(mode gateway.Mode) string {
	if !forMode(c.PublishableKey, mode, "pk_") {
		return ""
	}
	return c.PublishableKey.Reveal()
}

// Usable is the one gate for offering Stripe: the server can verify and the browser can confirm.
func (c Creds) Usable(mode gateway.Mode) bool { return c.Configured(mode) && c.Publishable(mode) != "" }

// ModeFromConfig reads stripe.mode from a store config. It is test until the store says live.
func ModeFromConfig(config json.RawMessage) gateway.Mode {
	if toObject(toObject(config)["stripe"]).text("mode") == string(gateway.Live) {
		return gateway.Live
	}
	return gateway.Test
}

// Service is the Stripe provider. It is safe for concurrent use.
type Service struct {
	db     gateway.StoreDB
	key    secrets.Key
	env    EnvCreds
	client *client
}

var _ gateway.Provider = (*Service)(nil)

func New(db gateway.StoreDB, key secrets.Key, env EnvCreds, test gateway.TestEndpoint) (*Service, error) {
	c, err := newClient(test)
	if err != nil {
		return nil, err
	}
	return &Service{db: db, key: key, env: env, client: c}, nil
}

func (*Service) Method() gateway.Method { return gateway.Stripe }
func (*Service) RequiresRedirect() bool { return false }

// Resolve returns the store's credentials for mode, environment first. It opens its own short transaction, so no
// caller holds one across the Stripe call that follows.
func (s *Service) Resolve(ctx context.Context, storeID string, mode gateway.Mode) (Creds, error) {
	c := s.env.For(mode)
	if c.SecretKey != "" && c.WebhookSecret != "" && c.PublishableKey != "" {
		return c, nil
	}
	err := s.db.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		for _, f := range []struct {
			name string
			dst  *gateway.Credential
		}{{"secretKey", &c.SecretKey}, {"webhookSecret", &c.WebhookSecret}, {"publishableKey", &c.PublishableKey}} {
			r, err := secrets.Resolve(ctx, tx, s.key, secrets.Scope{Provider: secrets.Stripe, Mode: string(mode), Field: f.name}, f.dst.Reveal())
			if err != nil {
				return err
			}
			*f.dst = r.Value
		}
		return nil
	})
	if err != nil {
		return Creds{}, err
	}
	return c, nil
}

// StoredWebhookSecret returns the store's own webhook secret, ignoring the environment. An error is an outage, not a
// verdict on a signature: answer 503 so Stripe delivers again.
func (s *Service) StoredWebhookSecret(ctx context.Context, storeID string, mode gateway.Mode) (gateway.Credential, error) {
	var r secrets.Resolved
	err := s.db.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		r, err = secrets.Resolve(ctx, tx, s.key, secrets.Scope{Provider: secrets.Stripe, Mode: string(mode), Field: "webhookSecret"}, "")
		return err
	})
	return r.Value, err
}

func (s *Service) call(ctx context.Context, storeID string, mode gateway.Mode, r request) (object, error) {
	c, err := s.Resolve(ctx, storeID, mode)
	if err != nil {
		return nil, errors.Join(notSent("Stripe credentials are unavailable"), err)
	}
	if c.SecretKey == "" {
		return nil, &gateway.NotConfiguredError{Message: "Stripe secret key is not configured for this store (" + string(mode) + " mode)"}
	}
	return s.client.do(ctx, c.SecretKey, r)
}

// Intent is the part of a PaymentIntent the engine reads. A nil field was absent or not of its type.
type Intent struct {
	ID           string
	Amount       *int64
	Currency     string
	Status       *string
	Metadata     map[string]string
	LatestCharge json.RawMessage // an id, or the charge object when expanded
	// LastPaymentError is Stripe's message for the last failed attempt.
	LastPaymentError *string

	clientSecret string
}

func intentFrom(o object) Intent {
	pi := Intent{ID: o.text("id"), Currency: o.text("currency"), LatestCharge: o["latest_charge"],
		Metadata: map[string]string{}, clientSecret: o.text("client_secret")}
	var n *float64
	if json.Unmarshal(o["amount"], &n) == nil && n != nil {
		if v, ok := jsnum.SafeInteger(*n); ok {
			pi.Amount = &v
		}
	}
	if v, ok := o.str("status"); ok {
		pi.Status = &v
	}
	md := toObject(o["metadata"])
	for k := range md {
		if v, ok := md.str(k); ok {
			pi.Metadata[k] = v
		}
	}
	if v, ok := toObject(o["last_payment_error"]).str("message"); ok {
		pi.LastPaymentError = &v
	}
	return pi
}

// ParseIntent reads a PaymentIntent object, for example from a verified webhook event.
func ParseIntent(raw json.RawMessage) (Intent, error) {
	o := toObject(raw)
	if o == nil {
		return Intent{}, errors.New("not a PaymentIntent object")
	}
	return intentFrom(o), nil
}

// Card is the brand and last four digits shown on a receipt, never more.
type Card struct {
	Brand string `json:"brand"`
	Last4 string `json:"last4"`
}

var last4Shape = regexp.MustCompile(`^[0-9]{4}$`)

func brandName(b string) string {
	switch b {
	case "visa":
		return "Visa"
	case "mastercard":
		return "Mastercard"
	case "amex":
		return "American Express"
	case "discover":
		return "Discover"
	case "diners":
		return "Diners Club"
	case "jcb":
		return "JCB"
	case "unionpay":
		return "UnionPay"
	case "cartes_bancaires":
		return "Cartes Bancaires"
	case "eftpos_au":
		return "eftpos"
	case "interac":
		return "Interac"
	default:
		return ""
	}
}

// CardFacts reads the card that paid from an expanded charge, or nil.
func CardFacts(latestCharge json.RawMessage) *Card {
	card := toObject(toObject(toObject(latestCharge)["payment_method_details"])["card"])
	c := Card{brandName(card.text("brand")), card.text("last4")}
	if c.Brand == "" || !last4Shape.MatchString(c.Last4) {
		return nil
	}
	return &c
}

// modeMetadata records which Stripe mode an outcome was asked under.
func modeMetadata(mode gateway.Mode) json.RawMessage {
	b, _ := jsonx.Marshal(map[string]map[string]gateway.Mode{"gateway": {"mode": mode}})
	return b
}

// VerifyIntent decides a payment from Stripe's own view of the intent. The client only names the intent; an amount,
// currency or order that is not this order's is Failed whatever the client claims. mode is recorded with the outcome
// so a later refund never guesses which Stripe account the money moved through; "" records none.
func VerifyIntent(pi Intent, orderCode string, amount int64, currency string, mode gateway.Mode) gateway.PaymentResult {
	var gw json.RawMessage
	if mode != "" {
		gw, _ = jsonx.Marshal(map[string]gateway.Mode{"mode": mode})
	}
	result := func(s gateway.State, msg *string, m any) gateway.PaymentResult {
		r := gateway.PaymentResult{State: s, ErrorMessage: msg}
		if pi.ID != "" {
			r.ProviderRef = &pi.ID
		}
		if m != nil {
			r.Metadata, _ = jsonx.Marshal(m) // raw messages here were already parsed
		}
		return r
	}
	var identity any
	if gw != nil {
		identity = struct {
			Gateway json.RawMessage `json:"gateway"`
		}{gw}
	}
	code, ok := pi.Metadata["orderCode"]
	foreign := !ok || code != orderCode
	if foreign { // somebody else's payment: its reference is not kept, it would stand in the way of the order it belongs to
		pi.ID = ""
	}
	if pi.Amount == nil || *pi.Amount != amount || pi.Currency == "" || !strings.EqualFold(pi.Currency, currency) {
		return result(gateway.Failed, gateway.Ptr("amount/currency mismatch"), identity)
	}
	if foreign {
		return result(gateway.Failed, gateway.Ptr("order mismatch"), identity)
	}
	status := "undefined"
	if pi.Status != nil {
		status = *pi.Status
	}
	switch status {
	case "succeeded":
		// The row keeps the charge id, never the charge object: that one carries billing details.
		var chargeID *string
		if id, ok := (object{"c": pi.LatestCharge}).str("c"); ok {
			chargeID = &id
		} else if id, ok := toObject(pi.LatestCharge).str("id"); ok {
			chargeID = &id
		}
		return result(gateway.Settled, nil, struct {
			LatestCharge *string         `json:"latest_charge"`
			Card         *Card           `json:"card,omitempty"`
			Gateway      json.RawMessage `json:"gateway,omitempty"`
		}{chargeID, CardFacts(pi.LatestCharge), gw})
	case "requires_capture":
		return result(gateway.Authorized, nil, identity)
	case "processing": // an async method may still settle: never Declined
		return result(gateway.Pending, nil, identity)
	default:
		return result(gateway.Declined, gateway.Ptr("status: "+status), identity)
	}
}

// intentID reads the token of a Stripe payment: the intent id, or an object naming it.
func intentID(token json.RawMessage) string {
	if s, ok := (object{"t": token}).str("t"); ok {
		return s
	}
	return toObject(token).text("paymentIntentId")
}

// CreatePayment verifies an intent the shopper already confirmed in the browser. It never charges.
//
// It only reads, so an error says nothing about whether the card was charged. Two are definite: Stripe's answer that the
// request is invalid, and a store with no key, which cannot have created the intent. Everything else (timeout, dropped
// connection, 5xx, rate limit, a key problem, an unreadable answer) is Pending for the webhook or reconcile to resolve.
func (s *Service) CreatePayment(ctx context.Context, in gateway.PaymentInput) gateway.PaymentResult {
	id := intentID(in.Token)
	switch {
	case id == "":
		return gateway.Fail("missing paymentIntentId")
	case !in.StripeMode.Valid():
		return gateway.Fail("stripeMode is required for Stripe payments")
	case in.StoreID == "":
		return gateway.Fail("storeId is required for Stripe payments")
	}
	pi, err := s.RetrieveIntent(ctx, in.StoreID, in.StripeMode, id)
	if err != nil {
		var e *Error
		if gateway.NotConfigured(err) || (errors.As(err, &e) && e.invalidRequest()) {
			r := gateway.Fail(err.Error())
			r.ProviderRef = &id
			return r
		}
		return gateway.PaymentResult{State: gateway.Pending, ProviderRef: &id, Metadata: modeMetadata(in.StripeMode),
			ErrorMessage: gateway.Ptr("Stripe payment outcome requires reconciliation")}
	}
	if pi.ID != id || pi.Amount == nil || pi.Currency == "" || pi.Status == nil || *pi.Status == "" {
		// Not a readable answer about this intent, so it proves neither payment nor failure (#488).
		return gateway.PaymentResult{State: gateway.Pending, ProviderRef: &id, Metadata: modeMetadata(in.StripeMode),
			ErrorMessage: gateway.Ptr("Stripe payment outcome requires reconciliation")}
	}
	return VerifyIntent(pi, in.OrderCode, in.Amount, in.Currency, in.StripeMode)
}

// RefundAttemptKey is the metadata key that carries our refund attempt id, so a refund webhook can find the attempt
// when the response to the refund request was lost.
const RefundAttemptKey = "sellright_refund_attempt"

// RefundState maps a Stripe refund status. Only an explicit failure or cancel is Failed; requires_action and any
// status not known here are still in flight, and calling them Failed would release the reservation and allow a second
// refund.
func RefundState(status string) gateway.State {
	switch status {
	case "succeeded":
		return gateway.Settled
	case "failed", "canceled":
		return gateway.Failed
	default:
		return gateway.Pending
	}
}

// RefundPayment refunds through Stripe. Every error after the checks below is Pending.
func (s *Service) RefundPayment(ctx context.Context, in gateway.RefundInput) gateway.RefundResult {
	fail := func(m string) gateway.RefundResult {
		return gateway.RefundResult{State: gateway.Failed, ErrorMessage: &m}
	}
	switch {
	case in.ProviderRef == "":
		return fail("no payment_intent to refund")
	case !in.StripeMode.Valid():
		return fail("stripeMode is required for Stripe refunds")
	case in.StoreID == "":
		return fail("storeId is required for Stripe refunds")
	}
	fields := []gateway.Field{{Name: "payment_intent", Value: in.ProviderRef}, {Name: "amount", Value: strconv.FormatInt(in.Amount, 10)}}
	if in.IdempotencyKey != "" {
		fields = append(fields, gateway.Field{Name: "metadata[" + RefundAttemptKey + "]", Value: in.IdempotencyKey})
	}
	o, err := s.call(ctx, in.StoreID, in.StripeMode, request{http.MethodPost, "/v1/refunds", fields, in.IdempotencyKey})
	if err != nil {
		return gateway.RefundResult{State: gateway.Pending, ErrorMessage: gateway.Ptr("Stripe refund outcome requires reconciliation")}
	}
	status := o.text("status")
	r := gateway.RefundResult{State: RefundState(status)}
	if id, ok := o.str("id"); ok {
		r.ProviderRef = &id
	}
	if r.State == gateway.Failed {
		r.ErrorMessage = gateway.Ptr("refund status: " + status)
	}
	return r
}

var expandCharge = []gateway.Field{{Name: "expand[0]", Value: "latest_charge"}}

// RetrieveIntent reads one intent. An error means unresolved, never "not paid".
func (s *Service) RetrieveIntent(ctx context.Context, storeID string, mode gateway.Mode, id string) (Intent, error) {
	o, err := s.call(ctx, storeID, mode, request{method: http.MethodGet, path: "/v1/payment_intents/" + segment(id), fields: expandCharge})
	if err != nil {
		return Intent{}, err
	}
	return intentFrom(o), nil
}

// SearchIntents finds intents minted for an order that were never tracked. Only intents whose metadata names both this
// order and this store are returned. Stripe's index lags by about a minute. An error means unresolved, never "none".
func (s *Service) SearchIntents(ctx context.Context, storeID string, mode gateway.Mode, orderCode string) ([]Intent, error) {
	quoted := strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(orderCode)
	out := []Intent{}
	page := ""
	for range 5 {
		fields := []gateway.Field{{Name: "query", Value: "metadata['orderCode']:'" + quoted + "'"}, {Name: "limit", Value: "100"}}
		if page != "" {
			fields = append(fields, gateway.Field{Name: "page", Value: page})
		}
		o, err := s.call(ctx, storeID, mode, request{method: http.MethodGet, path: "/v1/payment_intents/search", fields: fields})
		if err != nil {
			return nil, err
		}
		rows, err := list(o)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if pi := intentFrom(row); pi.Metadata["orderCode"] == orderCode && pi.Metadata["storeId"] == storeID {
				out = append(out, pi)
			}
		}
		if page = o.text("next_page"); !truthy(o["has_more"]) || page == "" {
			break
		}
	}
	return out, nil
}

// list reads the data array of a list response. A response without one is an error: read as empty it would say that no
// payment or refund exists.
func list(o object) ([]object, error) {
	var rows []json.RawMessage
	if json.Unmarshal(o["data"], &rows) != nil || rows == nil {
		return nil, &Error{Kind: KindInvalidResponse, Message: "Stripe list response has no data"}
	}
	out := make([]object, len(rows))
	for i, r := range rows {
		if out[i] = toObject(r); out[i] == nil {
			return nil, &Error{Kind: KindInvalidResponse, Message: "Stripe list response has an invalid row"}
		}
	}
	return out, nil
}

// CancelIntent cancels an abandoned intent and returns it as Stripe reports it afterwards. When the cancel fails for
// any reason, typically because the intent just succeeded, the intent is read instead.
func (s *Service) CancelIntent(ctx context.Context, storeID string, mode gateway.Mode, id string) (Intent, error) {
	o, err := s.call(ctx, storeID, mode, request{method: http.MethodPost, path: "/v1/payment_intents/" + segment(id) + "/cancel",
		idempotency: "pi-cancel:" + id})
	if err != nil {
		return s.RetrieveIntent(ctx, storeID, mode, id)
	}
	return intentFrom(o), nil
}

// Refund is one Stripe refund of an intent.
type Refund struct {
	ID              string
	Amount          *int64
	Status          string
	Metadata        map[string]string
	PaymentIntentID string
}

// ListRefunds reads up to 100 refunds of an intent. more reports that Stripe has others not returned here.
func (s *Service) ListRefunds(ctx context.Context, storeID string, mode gateway.Mode, intentID string) (refunds []Refund, more bool, err error) {
	o, err := s.call(ctx, storeID, mode, request{method: http.MethodGet, path: "/v1/refunds",
		fields: []gateway.Field{{Name: "payment_intent", Value: intentID}, {Name: "limit", Value: "100"}}})
	if err != nil {
		return nil, false, err
	}
	rows, err := list(o)
	if err != nil {
		return nil, false, err
	}
	refunds = []Refund{}
	for _, row := range rows {
		base := intentFrom(row) // id, amount, status and metadata have the same shape
		r := Refund{ID: base.ID, Amount: base.Amount, Status: row.text("status"), Metadata: base.Metadata, PaymentIntentID: row.text("payment_intent")}
		if r.PaymentIntentID == "" {
			r.PaymentIntentID = toObject(row["payment_intent"]).text("id")
		}
		refunds = append(refunds, r)
	}
	return refunds, truthy(o["has_more"]), nil
}

// NewIntent describes an intent to mint. Amount comes from the order row, never from the client.
type NewIntent struct {
	OrderCode, StoreID string
	Amount             int64
	Currency           string
	Mode               gateway.Mode
	// IdempotencyKey makes a double click or a retry return the same intent. It is also stored as metadata.mintKey so
	// the orphan sweep can match an intent to the row written before it was minted.
	IdempotencyKey string
}

// CreateIntent mints an intent whose metadata binds it to one order of one store.
func (s *Service) CreateIntent(ctx context.Context, in NewIntent) (clientSecret, intentID string, err error) {
	fields := []gateway.Field{{Name: "amount", Value: strconv.FormatInt(in.Amount, 10)}, {Name: "currency", Value: jsnum.Lower(in.Currency)},
		{Name: "metadata[orderCode]", Value: in.OrderCode}, {Name: "metadata[storeId]", Value: in.StoreID}}
	if in.IdempotencyKey != "" {
		fields = append(fields, gateway.Field{Name: "metadata[mintKey]", Value: in.IdempotencyKey})
	}
	fields = append(fields, gateway.Field{Name: "automatic_payment_methods[enabled]", Value: "true"})
	o, err := s.call(ctx, in.StoreID, in.Mode, request{http.MethodPost, "/v1/payment_intents", fields, in.IdempotencyKey})
	if err != nil {
		return "", "", err
	}
	pi := intentFrom(o)
	if pi.ID == "" {
		return "", "", &Error{Kind: KindInvalidResponse, Message: "stripe did not return a payment intent"}
	}
	return pi.clientSecret, pi.ID, nil
}

// SubscriptionCheckout describes a hosted checkout for a recurring plan. CustomerID and CustomerEmail may be "".
type SubscriptionCheckout struct {
	PriceID, SuccessURL, CancelURL, CustomerEmail string
	StoreID, OrderCode, CustomerID                string
	IdempotencyKey                                string
}

// CreateSubscriptionCheckout sets the order metadata on the session and on the subscription. The first resolves the
// checkout event to our order; Stripe copies the second to every invoice.
func (s *Service) CreateSubscriptionCheckout(ctx context.Context, mode gateway.Mode, in SubscriptionCheckout) (url, sessionID string, err error) {
	fields := []gateway.Field{{Name: "mode", Value: "subscription"}, {Name: "line_items[0][price]", Value: in.PriceID},
		{Name: "line_items[0][quantity]", Value: "1"}, {Name: "success_url", Value: in.SuccessURL}, {Name: "cancel_url", Value: in.CancelURL}}
	if in.CustomerEmail != "" {
		fields = append(fields, gateway.Field{Name: "customer_email", Value: in.CustomerEmail})
	}
	for _, prefix := range []string{"subscription_data[metadata]", "metadata"} {
		fields = append(fields, gateway.Field{Name: prefix + "[storeId]", Value: in.StoreID}, gateway.Field{Name: prefix + "[orderCode]", Value: in.OrderCode})
		if in.CustomerID != "" {
			fields = append(fields, gateway.Field{Name: prefix + "[customerId]", Value: in.CustomerID})
		}
	}
	o, err := s.call(ctx, in.StoreID, mode, request{http.MethodPost, "/v1/checkout/sessions", fields, in.IdempotencyKey})
	if err != nil {
		return "", "", err
	}
	if url = o.text("url"); url == "" {
		return "", "", &Error{Kind: KindInvalidResponse, Message: "stripe did not return a checkout url"}
	}
	return url, o.text("id"), nil
}

// CreateBillingPortal opens a customer portal session.
func (s *Service) CreateBillingPortal(ctx context.Context, storeID string, mode gateway.Mode, customerID, returnURL string) (string, error) {
	o, err := s.call(ctx, storeID, mode, request{method: http.MethodPost, path: "/v1/billing_portal/sessions",
		fields: []gateway.Field{{Name: "customer", Value: customerID}, {Name: "return_url", Value: returnURL}}})
	if err != nil {
		return "", err
	}
	if o.text("url") == "" {
		return "", &Error{Kind: KindInvalidResponse, Message: "stripe did not return a portal url"}
	}
	return o.text("url"), nil
}
