package shopper

import (
	"context"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Subscriptions are double opt-in: a row is pending until its owner opens the mailed page and confirms there. The mail and
// the row are written together.

const (
	confirmCooldown   = time.Hour
	confirmsPerOwner  = 3 // per address and hour over all lists: the topic is free text and must not buy more mail
	metaKeys          = 20
	subscriberConfirm = "/v1/shop/subscriber/confirm/"
)

var signupBody = reqin.Shape(reqin.Field{Name: "email", Type: trimmedEmail(0)}, reqin.Field{Name: "name", Type: reqin.Optional(reqin.String(reqin.Max(200)))},
	reqin.Field{Name: "kind", Type: reqin.Optional(reqin.Enum("newsletter", "waitlist"))},
	reqin.Field{Name: "topic", Type: reqin.Optional(reqin.String(reqin.Max(64), reqin.Pattern(`^[A-Za-z0-9][A-Za-z0-9:_.-]*$|^$`)))},
	reqin.Field{Name: "source", Type: reqin.Optional(reqin.Enum("storefront", "checkout", "import", "api"))},
	reqin.Field{Name: "meta", Type: reqin.Optional(reqin.Record(reqin.String(reqin.Max(64)), reqin.Union(reqin.String(reqin.Max(500)), reqin.Number(), reqin.Bool()),
		reqin.Refine(func(v any) bool { return len(v.(*reqin.Object).Keys()) <= metaKeys }, "meta may have at most 20 keys")))},
	reqin.Field{Name: "turnstileToken", Type: reqin.Optional(reqin.String(reqin.Max(2048)))}).
	With(reqin.Refine(func(v any) bool {
		o := v.(*reqin.Object)
		return o.Text("kind") != "waitlist" || jsnum.Trim(o.Text("topic")) != ""
	}, `topic is required when kind is "waitlist"`, "topic"))

type signup struct {
	email, kind, topic, source string
	name, meta                 *string // meta is JSON
}

// Subscribe is POST /v1/shop/newsletter-signup. The answer is the same whatever the address's state.
func (s *Service) Subscribe(w http.ResponseWriter, r *http.Request) error {
	in, err := reqin.Body(r, signupBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	ip := s.ClientIP(r)
	if err := s.throttle(r.Context(), "newsletter", ip, 5, func(n int) error {
		e := tooMany("attempts")(n).(*httpx.Error)
		e.RetryAfter = time.Duration(n) * time.Second
		return e
	}); err != nil {
		return err
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	if !s.botPassed(r, st, in.Text("turnstileToken"), ip) {
		return fail(http.StatusForbidden, "BOT_CHECK_FAILED", "verification failed")
	}
	x := signup{email: jsnum.Lower(jsnum.Trim(in.Text("email"))), kind: "newsletter", topic: in.Text("topic"), source: "storefront", name: in.Ptr("name")}
	if in.Has("kind") {
		x.kind = in.Text("kind")
	}
	if in.Has("source") {
		x.source = in.Text("source")
	}
	if in.Has("meta") {
		b, err := jsonx.Marshal(in.Object("meta"))
		if err != nil {
			return err
		}
		meta := string(b)
		x.meta = &meta
	}
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error { return s.subscribe(ctx, tx, st, x) }); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, done{true})
}

// subscribe records a signup. An address already confirmed is left alone; one that had unsubscribed asks again and is mailed
// at once, because only its owner could have unsubscribed it; any other repeat updates the row and mails at most hourly.
func (s *Service) subscribe(ctx context.Context, tx *tenancy.Tx, st *stores.Store, x signup) error {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", "subscriber-confirm:"+st.ID+":"+x.email); err != nil {
		return err
	}
	at := now()
	var recent int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM subscriber WHERE store_id = $1 AND email = $2 AND last_sent_at > $3", st.ID, x.email, at.Add(-confirmCooldown)).Scan(&recent); err != nil {
		return err
	}
	capped := recent >= confirmsPerOwner
	var id, status, token string
	var sent *time.Time
	err := tx.QueryRow(ctx, "SELECT id::text, status, token::text, last_sent_at FROM subscriber WHERE store_id = $1 AND email = $2 AND kind = $3 AND topic = $4 LIMIT 1", st.ID, x.email, x.kind, x.topic).
		Scan(&id, &status, &token, &sent)
	switch {
	case tenancy.NoRows(err):
		sent = &at
		if capped {
			sent = nil
		}
		err := tx.QueryRow(ctx, `INSERT INTO subscriber (store_id, email, name, kind, topic, status, source, meta, last_sent_at) VALUES ($1, $2, $3, $4, $5, 'pending', $6, $7::text::jsonb, $8)
			ON CONFLICT DO NOTHING RETURNING token::text`, st.ID, x.email, x.name, x.kind, x.topic, x.source, x.meta, sent).Scan(&token)
		if tenancy.NoRows(err) || err == nil && capped {
			return nil
		}
		if err != nil {
			return err
		}
	case err != nil || status == "confirmed":
		return err
	default:
		quiet := status != "unsubscribed" && (capped || sent != nil && at.Sub(*sent) < confirmCooldown)
		if status == "unsubscribed" {
			status = "pending"
		}
		if _, err := tx.Exec(ctx, `UPDATE subscriber SET status = $3, unsubscribed_at = NULL, last_sent_at = CASE WHEN $4 THEN last_sent_at ELSE $5 END, source = $6, meta = coalesce($7::text::jsonb, meta), updated_at = $5
			WHERE store_id = $1 AND id = $2`, st.ID, id, status, quiet, at, x.source, x.meta); err != nil || quiet {
			return err
		}
	}
	return s.mailConfirmation(ctx, tx, st, x, token)
}

// mailConfirmation signs the mail and its links as the app the topic names. Links come from configuration only: a Host
// header is the visitor's own word.
func (s *Service) mailConfirmation(ctx context.Context, tx *tenancy.Tx, st *stores.Store, x signup, token string) error {
	from := mail.ForApp(s.cfg.Mail, st.Name, x.topic)
	base := trimSlash(from.StorefrontURL)
	confirm, leave := base+subscriberConfirm+token, base+"/v1/shop/subscriber/unsubscribe/"+token
	if x.kind != "waitlist" {
		return from.Send(ctx, tx, "subscriber_newsletter_confirm", x.email, "", from.SubscriberConfirm(confirm, leave, x.topic))
	}
	fresh, err := storeRow(ctx, tx)
	if err != nil {
		return err
	}
	product := x.topic
	if fresh != nil {
		if label, ok := jsval.Text(jsval.Get(jsval.Parse(fresh.Config), "waitlistLabels", x.topic)); ok {
			product = label
		}
	}
	return from.Send(ctx, tx, "subscriber_waitlist_confirm", x.email, "", from.WaitlistConfirm(confirm, leave, product))
}

func trimSlash(s string) string {
	if n := len(s); n > 0 && s[n-1] == '/' {
		return s[:n-1]
	}
	return s
}

// ConfirmSubscription is POST /v1/shop/subscriber/confirm/{token}. The page that leads here changes nothing, because mail
// scanners open links.
func (s *Service) ConfirmSubscription(w http.ResponseWriter, r *http.Request) error {
	token, err := capability(r)
	if err != nil {
		return reqin.Answer(w, err)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	var n int64
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		n, err = tx.Exec(ctx, "UPDATE subscriber SET status = 'confirmed', confirmed_at = now(), updated_at = now() WHERE store_id = $1 AND token = $2 AND status = 'pending'", st.ID, token)
		return err
	}); err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	if n > 0 {
		return s.page(w, http.StatusOK, "Subscription confirmed", "Thanks — you're confirmed on the "+st.Name+" list. You can close this tab.")
	}
	return s.page(w, http.StatusOK, "Subscription confirmed", "Thanks — your request has been processed. You can close this tab.")
}

// Unsubscribe is POST /v1/shop/subscriber/unsubscribe/{token}, also the one-click target of mail clients (RFC 8058). It
// ends a pending signup too, so that its confirmation link stops working.
func (s *Service) Unsubscribe(w http.ResponseWriter, r *http.Request) error {
	token, err := capability(r)
	if err != nil {
		return reqin.Answer(w, err)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, "UPDATE subscriber SET status = 'unsubscribed', unsubscribed_at = $3, updated_at = $3 WHERE store_id = $1 AND token = $2 AND status IN ('pending', 'confirmed')", st.ID, token, now())
		return err
	}); err != nil {
		return err
	}
	return s.page(w, http.StatusOK, "Unsubscribed", "You have been unsubscribed. You can close this tab.")
}
