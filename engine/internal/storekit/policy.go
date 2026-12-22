package storekit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/licensing"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Proofs are the purchases behind a link. Paired is a second one a policy asked for, or nil.
type Proofs struct {
	Primary Transaction
	Paired  *Transaction
}

// Link is a request to tie a purchase to the signed-in account and activate a device.
type Link struct {
	AppKey, Signed, DeviceIDHash string
	Platform                     string // "" when the app did not say
	Label                        *string
	Body                         json.RawMessage // for the policy's own fields
}

// Device is where a link activates.
type Device struct {
	IDHash, Platform string
	Label            *string
}

// Action is what a notification does to a purchase.
type Action string

const (
	Ignore  Action = "ignore"
	Revoke  Action = "revoke"
	Restore Action = "restore"
	Renew   Action = "renew"
	Expire  Action = "expire"
)

// ActionOf maps Apple's notification types. DID_FAIL_TO_RENEW is ignored on purpose: it starts Apple's grace period, in
// which the subscriber keeps what they paid for and the payment can still succeed.
func ActionOf(notificationType string) Action {
	switch notificationType {
	case "REFUND", "REVOKE":
		return Revoke
	case "REFUND_REVERSED":
		return Restore
	case "DID_RENEW", "RENEWAL_EXTENDED", "RENEWAL_EXTENSION":
		return Renew
	case "EXPIRED", "GRACE_PERIOD_EXPIRED":
		return Expire
	}
	return Ignore
}

// Issue asks a policy for the licence of a purchase. Without a customer it comes from a notification about a purchase
// nobody has linked yet, and no device is involved.
type Issue struct {
	App        App
	Proofs     Proofs // a notification has only Primary, without a purchase date
	Product    *Product
	CustomerID string
	Device     *Device
	Facts      any // what Validate returned
}

// Outcome is how a link ended. Exactly one of the fields is set.
type Outcome struct {
	NotConfigured, SignedOut, Busy bool
	Unverified                     Failure
	Invalid                        *Answer
	Conflict                       bool // the purchase belongs to another account
	Refused                        licensing.Refusal
	Reason                         string // with PlatformRejected
	Code                           string // a policy's own refusal
	Issued                         *Issued
}

// Issued is a linked purchase and the device activated on it.
type Issued struct {
	LicenseID, LicenseKey string
	Product               *Product
	Credential            *Credential
	Disclosed             any // a policy's own facts for its answer
}

// Credential is a device's activation. ActivatedAt and ExpiresAt may be nil.
type Credential struct {
	ActivationID, DeviceIDHash, Token string
	ActivatedAt, ExpiresAt            *time.Time
	Metadata                          json.RawMessage
}

// Answer is an HTTP answer: Body with 200, otherwise Message.
type Answer struct {
	Status  int
	Body    any
	Message string
}

// Change is a notification about to be applied.
type Change struct {
	Purchase  locks.PurchaseID
	LicenseID string // "" when no licence is bound
	AppKey    string
	Action    Action
	Now       time.Time
}

// Policy holds the decisions about one app's purchases. Start from Default and replace what differs. The engine owns
// verification, repeats and locks: a hook that runs in the transaction holds the purchase's locks and must take no others.
type Policy struct {
	ID string
	// AppKeys lists the apps it serves. Empty: every app no other policy serves.
	AppKeys []string
	// Validate runs before the transaction. It may verify another purchase, and must not write. A returned Answer refuses.
	Validate func(ctx context.Context, a App, l Link, primary Transaction, customerID string, verify func(jws string) (Transaction, Failure, error)) (Proofs, any, *Answer, error)
	// Materialize decides whether a notification about an unknown purchase creates its licence, and as which product.
	Materialize func(a App, action Action, productID string) (*Product, bool)
	Issue       func(ctx context.Context, tx *tenancy.Tx, held *locks.Held, i Issue) (Outcome, error)
	// Cascade runs before a change is applied. It returns whether a restored purchase gives back the devices its refund
	// took.
	Cascade func(ctx context.Context, tx *tenancy.Tx, held *locks.Held, c Change) (restoreDevices bool, err error)
	Respond func(o Outcome) Answer
	// Locks adds rows the policy touches to the lock plan.
	Locks locks.Contributor
}

func (p Policy) complete() bool {
	return p.ID != "" && p.Validate != nil && p.Materialize != nil && p.Issue != nil && p.Cascade != nil && p.Respond != nil
}

// Registry finds the policy of an app.
type Registry struct {
	byApp    map[string]Policy
	fallback Policy
	all      []Policy
	licences *licensing.Service
}

// NewRegistry refuses two policies for one app, and two that serve the rest. Without one for the rest it uses Default.
func NewRegistry(licences *licensing.Service, policies ...Policy) (*Registry, error) {
	if licences == nil {
		return nil, errors.New("storekit: a registry needs the licence service")
	}
	r := &Registry{byApp: map[string]Policy{}, all: slices.Clone(policies), licences: licences}
	for _, p := range policies {
		if !p.complete() {
			return nil, fmt.Errorf("StoreKit policy %q lacks a hook", p.ID)
		}
		if len(p.AppKeys) == 0 {
			if r.fallback.ID != "" {
				return nil, fmt.Errorf("StoreKit fallback policy already registered (%s); cannot register %s", r.fallback.ID, p.ID)
			}
			r.fallback = p
		}
		for _, k := range p.AppKeys {
			if other, taken := r.byApp[k]; taken {
				return nil, fmt.Errorf("StoreKit appKey %q already served by policy %s; cannot register %s", k, other.ID, p.ID)
			}
			r.byApp[k] = p
		}
	}
	if r.fallback.ID == "" {
		r.fallback = Default(licences)
	}
	return r, nil
}

func (r *Registry) of(app string) Policy {
	if p, ok := r.byApp[app]; ok {
		return p
	}
	return r.fallback
}

// LockPlans returns what the policies add to the lock plan. Pass it to locks.New: a policy whose rows are not planned
// would lock them out of order.
func (r *Registry) LockPlans() []locks.Contributor {
	var out []locks.Contributor
	for _, p := range r.all {
		if p.Locks != nil {
			out = append(out, p.Locks)
		}
	}
	return out
}

type leaseAnswer struct {
	LeaseID      *string `json:"leaseId"`
	DeviceIDHash string  `json:"deviceIdHash"`
	Pool         string  `json:"pool"`
	Entitlement  *string `json:"entitlement"`
	IssuedAt     *string `json:"issuedAt"`
	ExpiresAt    *string `json:"expiresAt"`
	GraceSeconds int     `json:"graceSeconds"`
	Generation   int     `json:"generation"`
	Signature    *string `json:"signature"`
}

// Respond is the answer shipped apps read. The messages double as error codes, so their text is part of the contract.
func Respond(o Outcome) Answer {
	switch {
	case o.NotConfigured:
		return Answer{Status: 400, Message: "StoreKit purchases are not configured for this app"}
	case o.Unverified != "":
		switch o.Unverified {
		case Malformed, BadSignature:
			return Answer{Status: 400, Message: "the App Store transaction could not be verified"}
		case WrongBundle, WrongProduct:
			return Answer{Status: 400, Message: "this transaction was not issued for this app"}
		case WrongEnvironment:
			return Answer{Status: 400, Message: "unexpected App Store environment"}
		}
		return Answer{Status: 422, Message: "this purchase was refunded or revoked by Apple"}
	case o.SignedOut, o.Conflict:
		return Answer{Status: 401, Message: "not authenticated, or purchase already linked to a different account"}
	case o.Invalid != nil:
		return *o.Invalid
	case o.Busy:
		return Answer{Status: 503, Message: "purchase is being updated; retry shortly"}
	case o.Refused == licensing.Full:
		return Answer{Status: 409, Message: "device seat limit reached"}
	case o.Refused == licensing.PlatformRejected && o.Reason != "":
		return Answer{Status: 400, Message: o.Reason}
	case o.Issued == nil || o.Issued.Credential == nil:
		return Answer{Status: 400, Message: "license could not be activated"}
	}
	c := o.Issued.Credential
	lease := leaseAnswer{LeaseID: &c.ActivationID, DeviceIDHash: c.DeviceIDHash, Pool: "mobile", IssuedAt: iso(c.ActivatedAt), ExpiresAt: iso(c.ExpiresAt)}
	if o.Issued.Product != nil {
		lease.Entitlement = o.Issued.Product.Tier
	}
	return Answer{Status: 200, Body: struct {
		OK    bool        `json:"ok"`
		Token string      `json:"activationToken"`
		Lease leaseAnswer `json:"lease"`
	}{true, c.Token, lease}}
}

// Default is the policy of an app that has none: one purchase, one licence, any product the app is configured to sell.
func Default(licences *licensing.Service) Policy {
	return Policy{
		ID: "sellright-default",
		Validate: func(_ context.Context, _ App, _ Link, primary Transaction, _ string, _ func(string) (Transaction, Failure, error)) (Proofs, any, *Answer, error) {
			return Proofs{Primary: primary}, nil, nil, nil
		},
		Materialize: func(a App, action Action, productID string) (*Product, bool) {
			if action != Renew && action != Restore {
				return nil, false
			}
			if p, ok := a.Products[productID]; ok {
				return &p, true
			}
			return nil, true
		},
		Issue: func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held, i Issue) (Outcome, error) {
			id, key, conflict, err := EnsureLicense(ctx, tx, i.App, i.Proofs.Primary, i.Product, i.CustomerID, time.Now())
			if err != nil || conflict {
				return Outcome{Conflict: conflict}, err
			}
			out := &Issued{LicenseID: id, LicenseKey: key, Product: i.Product}
			if i.Device == nil {
				return Outcome{Issued: out}, nil
			}
			credential, refused, reason, err := ActivateDevice(ctx, tx, licences, i.App.AppKey, key, *i.Device)
			if err != nil || refused != "" {
				return Outcome{Refused: refused, Reason: reason}, err
			}
			out.Credential = credential
			return Outcome{Issued: out}, nil
		},
		Cascade: func(context.Context, *tenancy.Tx, *locks.Held, Change) (bool, error) { return true, nil },
		Respond: Respond,
	}
}
