package sezzle

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/delivery/idna"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// Item is one line of a checkout page. Quantity times Price, over all items, plus shipping and tax less the discount is
// exactly what is charged.
type Item struct {
	Name     string `json:"name"`
	SKU      string `json:"sku"`
	Quantity int64  `json:"quantity"`
	Price    Money  `json:"price"`
}

// Address passes the order's stored values on as they are. A field the order does not have is not sent.
type Address struct {
	Name       json.RawMessage `json:"name,omitempty"`
	Street     json.RawMessage `json:"street,omitempty"`
	Street2    json.RawMessage `json:"street2,omitempty"`
	City       json.RawMessage `json:"city,omitempty"`
	State      json.RawMessage `json:"state,omitempty"`
	PostalCode json.RawMessage `json:"postal_code,omitempty"`
	Country    json.RawMessage `json:"country_code,omitempty"`
}

type Customer struct {
	Email     string          `json:"email"`
	FirstName json.RawMessage `json:"first_name,omitempty"`
	LastName  json.RawMessage `json:"last_name,omitempty"`
	Shipping  Address         `json:"shipping_address"`
	Billing   Address         `json:"billing_address"`
}

// SessionInput is a checked session. Prepare makes it.
type SessionInput struct {
	Account                 gateway.Account
	AttemptID, Description  string
	DiscountLabel, Currency string
	CompleteURL, CancelURL  string
	Amount                  int64
	Shipping, Tax, Discount int64
	Items                   []Item
	Customer                Customer
}

// Snapshot is what a session is made from: the order as it is billed, and the attempt it is for.
type Snapshot struct {
	Account   gateway.Account
	AttemptID string
	Amount    int64 // what the shopper pays now
	Balance   bool  // for what an edit left to pay: the shopper comes back to the order, not to the checkout

	Code, Currency, ReceiptToken                                 string
	Subtotal, DiscountTotal, ShippingTotal, TaxTotal, GrandTotal int64
	Email                                                        string // the checkout's contact, or the customer's
	Named                                                        bool   // the order has a customer, whose names may be nil
	FirstName, LastName                                          *string
	ShippingAddress, BillingAddress                              json.RawMessage
	StorefrontURL                                                string
	Lines                                                        []Line
	Adjustments                                                  []Adjustment
}

// Line is an order line. One that an edit emptied is left out of the session.
type Line struct {
	Name, SKU           string
	Quantity, UnitPrice int64
}

// Adjustment is what an edit added to the order or took off it, already inside GrandTotal.
type Adjustment struct {
	Label  string
	Amount int64
}

func validEmail(s string) bool {
	local, domain, ok := strings.Cut(s, "@")
	if !ok || local == "" || strings.Contains(domain, "@") || strings.ContainsFunc(s, func(r rune) bool { return jsnum.Trim(string(r)) == "" }) {
		return false
	}
	return len(domain) > 2 && strings.Contains(domain[1:len(domain)-1], ".")
}

// Serves reports why a store with this address and currency cannot take a payment through Sezzle, whatever the order: Sezzle
// sends the shopper back to the store and settles in US dollars. Prepare refuses each order for the same reasons.
func Serves(storefrontURL, currency string, mode gateway.Mode) error {
	if _, err := storefrontOrigin(storefrontURL, mode == gateway.Test); storefrontURL == "" || err != nil {
		return errors.New("Sezzle needs the store's https address: set it in the store's settings")
	}
	if currency != "USD" {
		return errors.New("Sezzle takes US dollars only, and this store sells in " + currency)
	}
	return nil
}

// Prepare checks everything that can be checked here before an attempt that can move money is written down. Its errors
// are shown to the shopper.
func Prepare(in Snapshot) (SessionInput, error) {
	fail := func(message string) (SessionInput, error) { return SessionInput{}, errors.New(message) }
	var adjusted, credits int64
	for _, a := range in.Adjustments {
		adjusted += a.Amount
		if a.Amount < 0 {
			credits -= a.Amount
		}
	}
	if in.StorefrontURL == "" {
		return fail("Storefront URL required")
	}
	origin, err := storefrontOrigin(in.StorefrontURL, in.Account.Mode == gateway.Test)
	if err != nil {
		return SessionInput{}, err
	}
	if !validEmail(in.Email) {
		return fail("Customer email required")
	}
	if in.ReceiptToken == "" || in.Currency != "USD" || in.Amount <= 0 || in.Amount > in.GrandTotal {
		return fail("Invalid payment context")
	}
	code := gateway.Escape(in.Code, "-_.!~*'()")
	page := func(path string, query ...gateway.Field) string {
		if len(query) > 0 {
			path += "?" + gateway.EncodeForm(query)
		}
		return origin + path
	}
	token, attempt := gateway.Field{Name: "rt", Value: in.ReceiptToken}, gateway.Field{Name: "paymentAttempt", Value: in.AttemptID}
	out := SessionInput{Account: in.Account, AttemptID: in.AttemptID, Description: "Order " + in.Code, DiscountLabel: "Order discount", Currency: in.Currency, Amount: in.Amount,
		Shipping: in.ShippingTotal, CompleteURL: page("/checkout/confirmation/"+code, token, attempt), CancelURL: page("/checkout")}
	if in.Balance {
		pay := gateway.Field{Name: "pay", Value: "balance"}
		out.Description, out.DiscountLabel = "Order "+in.Code+" balance", "Previously paid"
		out.CompleteURL, out.CancelURL = page("/orders/"+code, token, pay, attempt), page("/orders/"+code, token, pay)
	}
	var subtotal int64
	for _, l := range in.Lines {
		if l.Quantity == 0 {
			continue
		}
		if l.Quantity < 0 || l.UnitPrice < 0 {
			return fail("Invalid order line")
		}
		out.Items = append(out.Items, Item{l.Name, l.SKU, l.Quantity, Money{l.UnitPrice, in.Currency}})
		subtotal += l.Quantity * l.UnitPrice
	}
	// Prices can include tax. Only the tax that the stored amounts do not contain is added; today's store settings say
	// nothing about an order placed before them.
	out.Tax = in.GrandTotal - (subtotal - in.DiscountTotal + in.ShippingTotal + adjusted)
	if subtotal != in.Subtotal || out.Tax < 0 || out.Tax > in.TaxTotal {
		return fail("Order totals do not reconcile")
	}
	for _, a := range in.Adjustments {
		if a.Amount > 0 {
			out.Items = append(out.Items, Item{a.Label, "adjustment", 1, Money{a.Amount, in.Currency}})
		}
	}
	if len(out.Items) == 0 {
		return fail("Invalid payment context")
	}
	out.Discount = in.DiscountTotal + credits + in.GrandTotal - in.Amount
	billing := in.BillingAddress
	if isNull(billing) {
		billing = in.ShippingAddress
	}
	out.Customer = Customer{Email: in.Email, Shipping: addressOf(in.ShippingAddress), Billing: addressOf(billing)}
	if in.Named {
		out.Customer.FirstName, out.Customer.LastName = nameJSON(in.FirstName), nameJSON(in.LastName)
	}
	return out, nil
}

func isNull(raw json.RawMessage) bool { return len(raw) == 0 || string(raw) == "null" }

func nameJSON(s *string) json.RawMessage {
	b, err := json.Marshal(s)
	if err != nil { // unreachable: a string
		return nil
	}
	return b
}

func addressOf(raw json.RawMessage) Address {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m) // anything but an object has no fields
	either := func(a, b string) json.RawMessage {
		if isNull(m[a]) {
			return m[b]
		}
		return m[a]
	}
	return Address{m["fullName"], either("line1", "streetLine1"), either("line2", "streetLine2"), m["city"], m["province"], m["postalCode"], either("country", "countryCode")}
}

// storefrontOrigin is new URL(raw).origin, for the only addresses a shopper may be sent back to: https, or plain http to
// this machine for a test account.
func storefrontOrigin(raw string, test bool) (string, error) {
	invalid := errors.New("Invalid URL")
	u, err := url.Parse(strings.Trim(raw, "\x00\x01\x02\x03\x04\x05\x06\x07\x08\t\n\v\f\r\x0e\x0f\x10\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f "))
	if err != nil || u.Scheme == "" {
		return "", invalid
	}
	host := u.Hostname()
	scheme := strings.ToLower(u.Scheme)
	if web := scheme == "https" || scheme == "http"; web {
		if host == "" {
			return "", invalid
		}
		if !strings.Contains(host, ":") {
			if host, err = idna.ToASCII(host); err != nil {
				return "", invalid
			}
		}
	}
	local := test && scheme == "http" && (host == "localhost" || host == "127.0.0.1")
	if scheme != "https" && !local || u.User != nil && u.User.String() != "" {
		return "", errors.New("Invalid storefront URL")
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port := u.Port(); port != "" && !(scheme == "https" && port == "443") && !(scheme == "http" && port == "80") {
		host += ":" + port
	}
	return scheme + "://" + host, nil
}
