// Package payments takes payment for an order and finds out what happened to payments nobody heard back from.
//
// Before a provider is asked for money, a payment_attempt row is committed; while it is asked, no transaction is open;
// and an answer that is not clear holds the order until the provider has been asked what it did. A shopper's browser, the
// provider's webhook, the recovery job and staff all record through the same settlement, in any order and any number of
// times, so an order is charged once and fulfilled once.
//
// Capture, release and webhooks of Sezzle sessions are in internal/sezzle, which records through Finish.
package payments

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/nmi"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/sezzle"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Edits is the order-edit side of a payment that an accepted edit waits for.
type Edits interface {
	// PreparedTender is what the staged edit still has to be paid, or nil.
	PreparedTender(ctx context.Context, tx *tenancy.Tx, orderID string) (*Tender, error)
	// BindTender ties the attempt to the edit, and refuses while an earlier one is unresolved.
	BindTender(ctx context.Context, tx *tenancy.Tx, orderID, editID, attemptID string) error
}

type Tender struct {
	EditID, Currency string
	Amount           int64
}

// NoEdits is for an engine that does not serve order edits. A staged edit then reads as pending, which refuses the payment.
type NoEdits struct{}

func (NoEdits) PreparedTender(context.Context, *tenancy.Tx, string) (*Tender, error) { return nil, nil }
func (NoEdits) BindTender(context.Context, *tenancy.Tx, string, string, string) error {
	return errors.New("staged order edits are not served by this engine")
}

// ActivatePreparedOrderEdit is the settlement's side of the same gap: the money is recorded and the edit keeps waiting.
func (NoEdits) ActivatePreparedOrderEdit(context.Context, *tenancy.Tx, settlement.EditActivation) (bool, error) {
	return false, nil
}

// Deps are the collaborators. Only StockChanged may be nil.
type Deps struct {
	DB           *tenancy.DB
	Locker       *locks.Locker
	Policies     *policy.Host
	Reservations *reservation.Service
	Settlement   *settlement.Service
	Refunds      *refunds.Service
	Accounts     *gateway.Accounts
	Stripe       *stripe.Service
	Endpoint     gateway.TestEndpoint // the same value the provider clients were built with
	NMI          *nmi.Client
	Mail         *mail.Service
	Edits        Edits
	Auth         *auth.Service
	Limiter      *ratelimit.Limiter
	ClientIP     func(*http.Request) string
	StoreFor     func(*http.Request) (*stores.Store, error)
	Log          *slog.Logger
	StockChanged func(storeSlug string)
	// IntentDeadline is the age after which an unconfirmed Stripe intent is cancelled (PAYMENT_INTENT_DEADLINE_MIN); 0 is
	// one hour.
	IntentDeadline time.Duration
}

// Service holds one piece of state: when each order was last checked at Stripe on a shopper's request.
type Service struct {
	Deps
	http   *http.Client
	origin string
	sezzle *sezzle.Client

	mu      sync.Mutex
	checked map[string]time.Time
}

const stripeHost = "api.stripe.com"

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Locker == nil || d.Policies == nil || d.Reservations == nil || d.Settlement == nil || d.Refunds == nil || d.Accounts == nil || d.Stripe == nil ||
		d.NMI == nil || d.Mail == nil || d.Edits == nil || d.Auth == nil || d.Limiter == nil || d.ClientIP == nil || d.StoreFor == nil || d.Log == nil {
		return nil, errors.New("payments: a dependency is missing")
	}
	origin, err := d.Endpoint.Origins(stripeHost)
	if err != nil {
		return nil, err
	}
	hosted, err := sezzle.New(d.Endpoint)
	if err != nil {
		return nil, err
	}
	if d.IntentDeadline == 0 {
		d.IntentDeadline = time.Hour
	}
	return &Service{Deps: d, http: gateway.NewHTTPClient(false), origin: origin(stripeHost), sezzle: hosted, checked: map[string]time.Time{}}, nil
}

// Error is a refusal of a gateway payment. Code "" is derived from the message.
type Error struct {
	Status        int
	Message, Code string
	State         *string // the response's state field
}

func (e *Error) Error() string { return e.Message }

func refuse(status int, message string) error { return &Error{Status: status, Message: message} }

func conflict(message string) error { return refuse(http.StatusConflict, message) }

const unavailableMessage = "Payment is temporarily unavailable; retry shortly"

// LockKey is the advisory lock of every payment workflow of an order. The source takes the same one.
func LockKey(storeID, orderCode string) string { return "pay:" + storeID + ":" + orderCode }

func (s *Service) locked(ctx context.Context, storeID, code string, fn func(context.Context) error) error {
	return s.DB.WithAdvisoryLocks(ctx, []string{LockKey(storeID, code)}, fn)
}

func orderSubject(id string) []locks.Subject { return []locks.Subject{locks.OrderSubject{OrderID: id}} }

type order struct {
	id, code, currency                 string
	state                              orderstate.State
	grandTotal                         int64
	customerID, receipt                *string
	metadata, billing, shippingAddress json.RawMessage
	deletedAt                          *time.Time
}

const orderColumns = `id::text, code, state::text, currency, grand_total, customer_id::text, receipt_token, metadata, billing_address, shipping_address, deleted_at`

// findOrder returns nil when where matches nothing. where starts at $2.
func findOrder(ctx context.Context, tx *tenancy.Tx, where string, args ...any) (*order, error) {
	var o order
	var state string
	err := tx.QueryRow(ctx, "SELECT "+orderColumns+` FROM "order" WHERE store_id = $1 AND `+where, append([]any{tx.StoreID()}, args...)...).
		Scan(&o.id, &o.code, &state, &o.currency, &o.grandTotal, &o.customerID, &o.receipt, &o.metadata, &o.billing, &o.shippingAddress, &o.deletedAt)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	o.state, err = orderstate.Parse(state)
	return &o, err
}

func (o *order) policy(storeID string) policy.Order {
	return policy.Order{ID: o.id, StoreID: storeID, Code: o.code, State: o.state, Currency: o.currency, GrandTotal: o.grandTotal, CustomerID: o.customerID, Metadata: o.metadata}
}

// purpose tells a first payment from the balance an edit left on a paid order.
func (o *order) purpose() policy.Purpose {
	if o.state.InPaidLifecycle() {
		return policy.Balance
	}
	return policy.Checkout
}

// owner is how a shopper proves an order is theirs: the receipt token of the checkout, or a session.
type owner struct{ receipt, session string }

func ownerOf(r *http.Request) owner {
	return owner{r.Header.Get("X-Receipt-Token"), auth.CustomerToken(r)}
}

// ownedOrder locks the order, or returns nil for one that does not exist and for one that is somebody else's: the two
// must look the same.
func (s *Service) ownedOrder(ctx context.Context, tx *tenancy.Tx, code string, by owner) (*order, error) {
	o, err := findOrder(ctx, tx, "code = $2 LIMIT 1 FOR UPDATE", code)
	if err != nil || o == nil || o.deletedAt != nil {
		return nil, err
	}
	if by.receipt != "" && o.receipt != nil && *o.receipt != "" && subtle.ConstantTimeCompare([]byte(by.receipt), []byte(*o.receipt)) == 1 {
		return o, nil
	}
	if by.session == "" || o.customerID == nil {
		return nil, nil
	}
	c, err := s.Auth.ResolveCustomer(ctx, tx, by.session, auth.RenewInWindow)
	if err != nil || !auth.CustomerOwnsOrder(c, o.customerID, o.metadata) {
		return nil, err
	}
	return o, nil
}

func assertReconciled(o *order) error {
	if orderstate.ReconciliationRequired(o.metadata) {
		return &reservation.ReconciliationRequiredError{}
	}
	return nil
}

// settledTenders counts the order's settled payments. It names a balance payment: each one that settles moves it on, so
// the next balance is a new payment even when a client repeats its key.
func settledTenders(ctx context.Context, tx *tenancy.Tx, orderID string) (n int64, err error) {
	err = tx.QueryRow(ctx, "SELECT count(*) FROM payment WHERE store_id = $1 AND order_id = $2 AND state = 'Settled'", tx.StoreID(), orderID).Scan(&n)
	return n, err
}

func hashHex(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:])
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func fields(raw json.RawMessage) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return map[string]json.RawMessage{}
	}
	return m
}

func text(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

// with returns the object raw with the named values set.
func with(raw json.RawMessage, pairs ...any) (json.RawMessage, error) {
	m := fields(raw)
	for i := 0; i < len(pairs); i += 2 {
		b, err := jsonx.Marshal(pairs[i+1])
		if err != nil {
			return nil, err
		}
		m[pairs[i].(string)] = b
	}
	return jsonx.Marshal(m)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func null(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

type extra struct {
	key   string
	value any
}

// failWith writes the error envelope with business fields in front of it.
func failWith(w http.ResponseWriter, r *http.Request, status int, code, message string, extras ...extra) error {
	b := []byte{'{'}
	for _, e := range append(extras, extra{"error", struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		RequestID string `json:"requestId,omitempty"`
	}{code, message, httpx.RequestID(r.Context())}}) {
		if len(b) > 1 {
			b = append(b, ',')
		}
		k, err := jsonx.Marshal(e.key)
		if err != nil {
			return err
		}
		v, err := jsonx.Marshal(e.value)
		if err != nil {
			return err
		}
		b = append(append(append(b, k...), ':'), v...)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, err := w.Write(append(b, '}'))
	return err
}

func state(v string) extra { return extra{"state", v} }

func unreconciled(err error) error {
	var e *reservation.ReconciliationRequiredError
	if errors.As(err, &e) {
		return httpx.NewError(http.StatusConflict, reservation.ReconciliationRequiredCode, err.Error())
	}
	return err
}
