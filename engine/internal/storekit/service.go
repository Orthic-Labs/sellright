package storekit

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/licensing/schema"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Deps are the collaborators. All are required. Locker must have been built with Policies.LockPlans().
type Deps struct {
	DB       *tenancy.DB
	Locker   *locks.Locker
	Policies *Registry
	Verifier *Verifier
	StoreFor func(*http.Request) (*stores.Store, error)
	Auth     *auth.Service
	Limiter  *ratelimit.Limiter
	ClientIP func(*http.Request) string
	Log      *slog.Logger
	// AllowSandbox is STOREKIT_ALLOW_SANDBOX: false refuses every sandbox purchase, whatever the apps allow.
	AllowSandbox bool
}

type Service struct{ Deps }

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Locker == nil || d.Policies == nil || d.Verifier == nil || len(d.Verifier.Roots) == 0 || d.StoreFor == nil || d.Auth == nil || d.Limiter == nil || d.ClientIP == nil || d.Log == nil {
		return nil, errors.New("storekit: a dependency is missing")
	}
	return &Service{d}, nil
}

func iso(t *time.Time) *string { return jsval.ISOOrNil(t) }

func now() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }

func plain(w http.ResponseWriter, status int, message string) error {
	return httpx.WriteJSON(w, status, struct {
		Error string `json:"error"`
	}{message})
}

func received(w http.ResponseWriter) error {
	return httpx.WriteJSON(w, http.StatusOK, struct {
		Received bool `json:"received"`
	}{true})
}

// bundleOf reads the bundle id of a text nobody has verified yet. It only picks the app whose rules then check the text:
// a forged one picks an app it cannot satisfy.
func bundleOf(jws string) string {
	part := strings.Split(jws, ".")
	if len(part) != 3 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(part[1], "="))
	if err != nil {
		return ""
	}
	c := object(raw)
	if data := object(c["data"]); data != nil {
		if id := bytes.TrimSpace(data["bundleId"]); len(id) > 0 && id[0] == '"' {
			return textOf(id)
		}
	}
	return textOf(c["bundleId"])
}

const busy = "purchase is being updated; retry shortly"

// Webhook is POST /v1/webhooks/apple/storekit. Apple's signature is the authentication. Apple sends a notification again
// until it gets a 200, so anything that may succeed later is a 5xx, and one that was applied is never applied twice.
func (s *Service) Webhook(w http.ResponseWriter, r *http.Request) error {
	raw, err := schema.Parsed(r)
	if err != nil {
		var refused *httpx.Error
		if errors.As(err, &refused) {
			return plain(w, http.StatusBadRequest, "malformed request")
		}
		return err
	}
	if string(bytes.TrimSpace(raw)) == "null" {
		return plain(w, http.StatusBadRequest, "malformed request")
	}
	signed := textOf(object(raw)["signedPayload"])
	if signed == "" {
		return plain(w, http.StatusBadRequest, "missing signedPayload")
	}
	bundle := bundleOf(signed)
	if bundle == "" {
		return plain(w, http.StatusBadRequest, "malformed payload")
	}
	ctx := context.WithoutCancel(r.Context()) // Apple hanging up must not leave the work half done
	store, err := storeOfBundle(ctx, s.DB, bundle)
	if err != nil {
		return err
	}
	var app *App
	if store != "" {
		if app, err = s.loadApp(ctx, store, "bundle_id", bundle); err != nil {
			return err
		}
	}
	if app == nil {
		return plain(w, http.StatusBadRequest, "unknown app")
	}
	n, environment, failure, err := s.Verifier.Notification(ctx, signed, *app)
	if err != nil {
		return err
	}
	// A bad text has no name but its own hash; a good one goes by the id Apple signed, which survives a new signature.
	operation := "payload:" + digest(signed)
	if failure != "" {
		s.recordRefused(ctx, store, operation, failure, s.ClientIP(r), app.BundleID)
		if failure == Retryable {
			return plain(w, http.StatusServiceUnavailable, "notification verification temporarily unavailable")
		}
		return plain(w, http.StatusBadRequest, "notification verification failed")
	}
	s.record(ctx, store, event{operation: operation, stage: stageVerify})
	operation = "notification:" + n.UUID
	action := ActionOf(n.Type)
	if action == Ignore || empty(n.OriginalID) {
		if err := s.DB.WithStore(ctx, store, func(ctx context.Context, tx *tenancy.Tx) error {
			first, err := claim(ctx, tx, n)
			if err != nil {
				return err
			}
			done := event{operation: operation, stage: stageReplay}
			if first {
				done.stage = stageApply
			}
			s.recordIn(ctx, tx, done)
			return nil
		}); err != nil {
			return err
		}
		return received(w)
	}
	purchase := locks.PurchaseID{StoreID: store, Environment: environment, OriginalTransactionID: *n.OriginalID}
	err = s.Locker.WithLockedSet(ctx, store, []locks.Subject{locks.NotificationSubject{Purchase: purchase}}, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) error {
		return s.change(ctx, tx, held, *app, purchase, action, n, operation)
	})
	if errors.Is(err, locks.ErrUnstable) {
		return plain(w, http.StatusServiceUnavailable, busy)
	}
	if err != nil { // the claim is rolled back too, so Apple's next attempt does the work
		s.record(ctx, store, event{operation: operation, stage: stageApply, failure: failureText(err)})
		return err
	}
	return received(w)
}

// claim takes the notification's id. false means it was processed before.
func claim(ctx context.Context, tx *tenancy.Tx, n Notification) (bool, error) {
	count, err := tx.Exec(ctx, "INSERT INTO processed_event (id, store_id, type) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING", "apple-storekit:"+n.UUID, tx.StoreID(), "apple.storekit."+n.Type)
	return count > 0, err
}

func (s *Service) change(ctx context.Context, tx *tenancy.Tx, held *locks.Held, app App, purchase locks.PurchaseID, action Action, n Notification, operation string) error {
	first, err := claim(ctx, tx, n)
	if err != nil {
		return err
	}
	if !first {
		s.recordIn(ctx, tx, event{operation: operation, stage: stageReplay})
		return nil
	}
	if err := held.Assert(ctx, tx); err != nil {
		return err
	}
	// Apple does not deliver in order. A notification signed before the last one applied to this purchase would undo what
	// came after it, so nothing of it is applied. The claim stays, and the 200 stops Apple from sending it again.
	if old, err := superseded(ctx, tx, purchase, n.SignedDate); err != nil {
		return err
	} else if old {
		s.recordIn(ctx, tx, event{operation: operation, stage: stageApply, note: ignoredOlder})
		return nil
	}
	if action == Renew || action == Restore {
		if older, err := forgetRefund(ctx, tx, purchase, n.SignedDate); err != nil {
			return err
		} else if older {
			s.recordIn(ctx, tx, event{operation: operation, stage: stageApply, note: ignoredOlder})
			return nil
		}
	}
	policy, at := s.Policies.of(app.AppKey), now()
	c := Change{Purchase: purchase, AppKey: app.AppKey, Action: action, Now: at}
	if ids := held.Plan().LicenseIDs; len(ids) > 0 {
		c.LicenseID = ids[0]
	}
	devices, err := policy.Cascade(ctx, tx, held, c)
	if err != nil {
		return err
	}
	found, err := apply(ctx, tx, s.Policies.licences, purchase, action, n, devices, at)
	if err != nil {
		return err
	}
	if !found {
		// A renewal can be about a purchase no app ever linked here. The policy may record it without an owner; the buyer can
		// still claim it by linking.
		product, yes := policy.Materialize(app, action, *n.Product)
		if yes {
			if err := held.Assert(ctx, tx); err != nil {
				return err
			}
			t := Transaction{ID: *n.TransactionID, OriginalID: purchase.OriginalTransactionID, BundleID: app.BundleID, ProductID: *n.Product, Environment: purchase.Environment,
				ExpiresDate: n.ExpiresDate}
			if _, err := policy.Issue(ctx, tx, held, Issue{App: app, Proofs: Proofs{Primary: t}, Product: product}); err != nil {
				return err
			}
			if _, err := apply(ctx, tx, s.Policies.licences, purchase, action, n, devices, at); err != nil {
				return err
			}
		} else if action == Revoke {
			// The app can still send the purchase Apple signed before the refund, so the refund is kept until then.
			if err := rememberRefund(ctx, tx, app, purchase, n, at); err != nil {
				return err
			}
		}
	}
	s.recordIn(ctx, tx, event{operation: operation, stage: stageApply})
	return nil
}

// LinkPurchase is POST /v1/shop/pro/link-storekit: the app sends the purchase Apple signed, and the signed-in customer
// gets its licence and an activation for this device.
func (s *Service) LinkPurchase(w http.ResponseWriter, r *http.Request) error {
	raw, err := schema.Declared(r)
	if err != nil {
		return err
	}
	var c schema.Checker
	o := c.Object(raw)
	l := Link{Body: raw, AppKey: o.Text("appKey", 1, schema.None, nil), Signed: o.Text("signedTransactionInfo", 20, schema.None, nil), DeviceIDHash: o.Text("deviceIdHash", 32, 128, nil),
		Platform: o.Choice("platform", "macos", "windows", "ios", "ipados", "watchos", "android"), Label: o.Optional("deviceLabel", false, schema.None, 200, nil)}
	if err := c.Err(); err != nil {
		return schema.Answer(w, err)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	policy := s.Policies.of(l.AppKey)
	out, err := s.link(context.WithoutCancel(r.Context()), r, st.ID, l, policy)
	if err != nil {
		return err
	}
	answer := policy.Respond(out)
	if answer.Status != http.StatusOK {
		return httpx.NewError(answer.Status, "", answer.Message)
	}
	return httpx.WriteJSON(w, http.StatusOK, answer.Body)
}

func (s *Service) link(ctx context.Context, r *http.Request, store string, l Link, policy Policy) (out Outcome, err error) {
	app, err := s.loadApp(ctx, store, "app_key", l.AppKey)
	if err != nil {
		return out, err
	}
	if app == nil {
		return Outcome{NotConfigured: true}, nil
	}
	operation := "link:" + digest(l.AppKey+"\n"+l.Signed)
	verify := func(jws string) (Transaction, Failure, error) { return s.Verifier.Transaction(ctx, jws, *app) }
	t, failure, err := verify(l.Signed)
	if err != nil {
		return out, err
	}
	if failure != "" {
		s.recordRefused(ctx, store, operation, failure, s.ClientIP(r), l.AppKey)
		return Outcome{Unverified: failure}, nil
	}
	s.record(ctx, store, event{operation: operation, stage: stageVerify})
	var customer *auth.Customer
	if token := auth.CustomerToken(r); token != "" {
		if err := s.DB.WithStore(ctx, store, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			customer, err = s.Auth.ResolveCustomer(ctx, tx, token, auth.RenewInWindow)
			return err
		}); err != nil {
			return out, err
		}
	}
	if customer == nil {
		return Outcome{SignedOut: true}, nil
	}
	proofs, facts, refused, err := policy.Validate(ctx, *app, l, t, customer.ID, verify)
	if err != nil {
		return out, err
	}
	if refused != nil {
		return Outcome{Invalid: refused}, nil
	}
	identity := func(t Transaction) locks.PurchaseID {
		return locks.PurchaseID{StoreID: store, Environment: t.Environment, OriginalTransactionID: t.OriginalID}
	}
	subject := locks.LinkSubject{Purchases: []locks.PurchaseID{identity(proofs.Primary)}}
	if proofs.Paired != nil {
		subject.Purchases = append(subject.Purchases, identity(*proofs.Paired))
	}
	i := Issue{App: *app, Proofs: proofs, CustomerID: customer.ID, Device: &Device{l.DeviceIDHash, l.Platform, l.Label}, Facts: facts}
	if p, ok := app.Products[proofs.Primary.ProductID]; ok {
		i.Product = &p
	}
	err = s.Locker.WithLockedSet(ctx, store, []locks.Subject{subject}, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) error {
		if err := held.Assert(ctx, tx); err != nil {
			return err
		}
		if out, err = policy.Issue(ctx, tx, held, i); err != nil {
			return err
		}
		s.recordIn(ctx, tx, event{operation: operation, stage: stageApply}) // a full licence or another owner is an answer too
		return nil
	})
	if errors.Is(err, locks.ErrUnstable) {
		return Outcome{Busy: true}, nil
	}
	if err != nil {
		s.record(ctx, store, event{operation: operation, stage: stageApply, failure: failureText(err)})
	}
	return out, err
}
