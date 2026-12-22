package shopper

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Orthic-Labs/sellright/engine/internal/account/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The contact form delivers nothing by itself. It mails the writer a signed link, and the first click hands the message to
// the team: so nobody can write in another person's name.

const (
	contactLinkLife = 24 * time.Hour
	clockSkew       = 5 * time.Minute
)

func sign(key, message string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(message))
	return hex.EncodeToString(m.Sum(nil))
}

type submission struct{ Name, Email, Subject, Message string }

func line(max int64) reqin.Type { return reqin.String(reqin.Trim(), reqin.Min(1), reqin.Max(max)) }

func optional(name string) reqin.Field {
	return reqin.Field{Name: name, Type: reqin.Optional(reqin.String())}
}

var contactBody = reqin.Shape(reqin.Field{Name: "name", Type: line(200)}, reqin.Field{Name: "email", Type: trimmedEmail(320)}, reqin.Field{Name: "subject", Type: line(500)},
	reqin.Field{Name: "message", Type: line(5000)}, optional("turnstileToken"), optional("honeypot"), optional("website"))

func errSecurity() error {
	return fail(http.StatusBadRequest, "SECURITY_CHECK_FAILED", "security verification failed — please try again")
}

// Contact is POST /v1/shop/contact. A filled hidden field is a bot: it gets the usual answer and nothing happens.
func (s *Service) Contact(w http.ResponseWriter, r *http.Request) error {
	in, err := reqin.Body(r, contactBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	accepted := func() error {
		return httpx.WriteJSON(w, http.StatusOK, struct {
			OK      bool   `json:"ok"`
			Message string `json:"message"`
		}{true, "Check your email to confirm your submission."})
	}
	if in.Text("honeypot") != "" || in.Text("website") != "" {
		return accepted()
	}
	ip := s.ClientIP(r)
	if err := s.throttle(r.Context(), "contact", ip, 5, tooMany("submissions")); err != nil {
		return err
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	if !s.botPassed(r, st, in.Text("turnstileToken"), ip) {
		return errSecurity()
	}
	m := submission{in.Text("name"), jsnum.Lower(in.Text("email")), in.Text("subject"), in.Text("message")}
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		var id string
		if err := tx.QueryRow(ctx, "INSERT INTO contact_submission (store_id, name, email, subject, message, remote_ip) VALUES ($1, $2, $3, $4, $5, $6) RETURNING id::text",
			st.ID, m.Name, m.Email, m.Subject, m.Message, ip).Scan(&id); err != nil {
			return err
		}
		ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
		link := strings.TrimSuffix(s.cfg.Mail.StorefrontURL, "/") + "/v1/shop/contact/confirm?id=" + id + "&s=" + jsval.EncodeComponent(st.Slug) + "&ts=" + ts + "&sig=" + sign(s.cfg.LinkSecret, id+":"+ts)
		from := mail.ForApp(s.cfg.Mail, st.Name, "")
		return from.Send(ctx, tx, "contact_confirm", m.Email, "", from.ContactConfirm(m.Name, m.Subject, link))
	}); err != nil {
		return err
	}
	return accepted()
}

// deliver queues the message for the store's inbox and the acknowledgment. prefix makes a repeat do nothing.
func (s *Service) deliver(ctx context.Context, tx *tenancy.Tx, st *stores.Store, m submission, prefix string) error {
	from := mail.ForApp(s.cfg.Mail, st.Name, "")
	team := cmp.Or(configText(st.Config, "notifications", "contactEmail"), configText(st.Config, "contactEmail"), s.cfg.ContactEmail, s.cfg.Mail.SMTPFrom)
	note := from.ContactTeam(m.Name, m.Email, m.Subject, m.Message)
	payload, err := jsonx.Marshal(struct {
		To      string `json:"to"`
		From    string `json:"from,omitempty"`
		ReplyTo string `json:"replyTo"` // a reply from the inbox answers the customer
		Subject string `json:"subject"`
		HTML    string `json:"html"`
		Text    string `json:"text"`
	}{team, from.From, m.Email, note.Subject, note.HTML, note.Text})
	if err != nil {
		return err
	}
	var teamKey, ackKey string
	if prefix != "" {
		teamKey, ackKey = prefix+":team", prefix+":ack"
	}
	if _, err := tx.Exec(ctx, "INSERT INTO email_outbox (store_id, kind, recipient, payload, dedupe_key) VALUES ($1, 'contact_team', $2, $3::text::jsonb, $4) ON CONFLICT DO NOTHING",
		st.ID, team, string(payload), text(teamKey)); err != nil {
		return err
	}
	return from.Send(ctx, tx, "contact_ack", m.Email, ackKey, from.ContactAck(m.Name, m.Subject))
}

const confirmed = "Your message has been confirmed and delivered. We'll get back to you soon."

var confirmQuery = reqin.Shape(reqin.Field{Name: "id", Type: reqin.String(reqin.UUID())}, optional("s"), reqin.Field{Name: "ts", Type: reqin.Coerced(reqin.Int(reqin.Positive()))},
	reqin.Field{Name: "sig", Type: reqin.String(reqin.Pattern("^[0-9a-f]{64}$"))})

// ConfirmContact is GET /v1/shop/contact/confirm, the mailed link. The signature is checked before the database is asked
// anything. Every later click, a mail scanner's included, gets the same page and sends nothing.
func (s *Service) ConfirmContact(w http.ResponseWriter, r *http.Request) error {
	q, err := reqin.Query(r, confirmQuery)
	if err != nil {
		return reqin.Answer(w, err)
	}
	id, ts := q.Text("id"), q.Int("ts")
	if !hmac.Equal([]byte(q.Text("sig")), []byte(sign(s.cfg.LinkSecret, id+":"+strconv.FormatInt(ts, 10)))) {
		return s.page(w, http.StatusForbidden, "Invalid link", "This confirmation link is invalid or has been tampered with.")
	}
	if age := float64(time.Now().UnixMilli()) - float64(ts); age > float64(contactLinkLife.Milliseconds()) || age < -float64(clockSkew.Milliseconds()) {
		return s.page(w, http.StatusGone, "Link expired", "This confirmation link has expired. Please submit the form again.")
	}
	var st *stores.Store
	if slug := q.Text("s"); slug != "" { // the link was made by us, so its store is right on any host
		st, err = s.StoreBySlug(r.Context(), slug)
	} else {
		st, err = s.StoreFor(r)
	}
	if err != nil || st == nil {
		return s.page(w, http.StatusBadRequest, "Invalid link", "This confirmation link is invalid.")
	}
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		var m submission
		err := tx.QueryRow(ctx, `UPDATE contact_submission SET status = 'delivered', delivered_at = now(), updated_at = now() WHERE store_id = $1 AND id = $2 AND status = 'pending'
			RETURNING name, email, subject, message`, st.ID, id).Scan(&m.Name, &m.Email, &m.Subject, &m.Message)
		if tenancy.NoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		return s.deliver(ctx, tx, st, m, "")
	}); err != nil {
		return err
	}
	return s.page(w, http.StatusOK, "Message confirmed", confirmed)
}

// legacyKey verifies links the previous platform mailed to one store before the cutover.
type legacyKey struct {
	secret       string
	issuedBefore int64
}

const lowerUUID = "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"

// legacyKeys reads the per-store keys. The old signatures name no store, so two stores with one effective key could confirm
// each other's messages: then, or when anything is malformed, no key is used at all.
func legacyKeys(raw string) map[string]legacyKey {
	v, err := reqin.Decode([]byte(raw))
	if err != nil {
		return nil
	}
	key := reqin.Shape(reqin.Field{Name: "secret", Type: reqin.String(reqin.Min(1))},
		reqin.Field{Name: "issuedBefore", Type: reqin.Int(reqin.Positive(), reqin.AtMost(jsnum.MaxSafeInteger-contactLinkLife.Milliseconds()))}).Strict()
	all, ok := reqin.Parse(v, reqin.Record(reqin.String(reqin.Pattern(lowerUUID)), key))
	if !ok {
		return nil
	}
	out, used := map[string]legacyKey{}, map[string]bool{}
	for _, store := range all.Keys() {
		k := all.Object(store)
		print := sign(k.Text("secret"), "sellright:legacy-contact:tenant-key-uniqueness") // equal for keys that HMAC treats as one
		if used[print] {
			return nil
		}
		used[print] = true
		out[store] = legacyKey{k.Text("secret"), k.Int("issuedBefore")}
	}
	return out
}

var (
	legacyTime      = regexp.MustCompile(`^[0-9]{1,16}$`)
	legacySignature = regexp.MustCompile(`^[0-9a-f]{64}$`)
	legacyEmail     = `^[^` + jsval.SpaceClass + `@]+@[^` + jsval.SpaceClass + `@]+\.[^` + jsval.SpaceClass + `@]+$`
	legacyMessage   = reqin.Shape(reqin.Field{Name: "name", Type: line(200)}, reqin.Field{Name: "email", Type: reqin.String(reqin.Trim(), reqin.Pattern(legacyEmail))},
		reqin.Field{Name: "subject", Type: reqin.String(reqin.Trim(), reqin.Min(1))}, reqin.Field{Name: "message", Type: line(5000)}).Strict()
	legacyQuery = reqin.Shape(reqin.Field{Name: "data", Type: reqin.String(reqin.Min(1))}, reqin.Field{Name: "ts", Type: reqin.String()}, reqin.Field{Name: "sig", Type: reqin.String()}).Strict()
)

// readLegacy verifies an old link and returns its message, or the status of the refusal. The values are authenticated
// before they are decoded.
func (k legacyKey) read(data, ts, sig string, at time.Time) (m submission, refusal int) {
	n, err := strconv.ParseInt(ts, 10, 64)
	if !legacyTime.MatchString(ts) || !legacySignature.MatchString(sig) || data == "" || strings.Trim(data, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-") != "" ||
		err != nil || n <= 0 || n > jsnum.MaxSafeInteger {
		return m, http.StatusBadRequest
	}
	if !hmac.Equal([]byte(sig), []byte(sign(k.secret, data+":"+ts))) {
		return m, http.StatusForbidden
	}
	now, life := at.UnixMilli(), contactLinkLife.Milliseconds()
	if n > k.issuedBefore || now > k.issuedBefore+life || now-n > life || n-now > clockSkew.Milliseconds() {
		return m, http.StatusGone
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(data)
	if err != nil || !utf8.Valid(raw) {
		return m, http.StatusBadRequest
	}
	v, err := reqin.Decode(bytes.TrimPrefix(raw, []byte("\xEF\xBB\xBF")))
	if err != nil {
		return m, http.StatusBadRequest
	}
	o, ok := reqin.Parse(v, legacyMessage)
	if !ok {
		return m, http.StatusBadRequest
	}
	return submission{o.Text("name"), o.Text("email"), o.Text("subject"), o.Text("message")}, 0
}

// ConfirmLegacyContact is GET /v1/shop/contact/confirm-legacy. The store is the request's, never the link's. The marker
// row is shared with the cutover's importer, so a link already used on the old platform sends nothing.
func (s *Service) ConfirmLegacyContact(w http.ResponseWriter, r *http.Request) error {
	q, err := reqin.Query(r, legacyQuery)
	if err != nil {
		return reqin.Answer(w, err)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	st, err := s.StoreFor(r)
	if err != nil {
		return s.page(w, http.StatusBadRequest, "Invalid link", "This confirmation link is invalid.")
	}
	key, ok := s.legacy[st.ID]
	refusal := http.StatusForbidden
	var m submission
	if ok {
		m, refusal = key.read(q.Text("data"), q.Text("ts"), q.Text("sig"), time.Now())
	}
	if refusal == http.StatusGone {
		return s.page(w, refusal, "Link expired", "This confirmation link has expired. Please submit the form again.")
	}
	if refusal != 0 {
		return s.page(w, refusal, "Invalid link", "This confirmation link is invalid.")
	}
	marker := "legacy-contact:" + st.ID + ":" + q.Text("sig")
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		n, err := tx.Exec(ctx, "INSERT INTO processed_event (id, store_id, type) VALUES ($1, $2, 'legacy_contact_confirm') ON CONFLICT DO NOTHING", marker, st.ID)
		if err != nil || n == 0 {
			return err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO contact_submission (store_id, name, email, subject, message, status, delivered_at) VALUES ($1, $2, $3, $4, $5, 'delivered', now())",
			st.ID, m.Name, m.Email, m.Subject, m.Message); err != nil {
			return err
		}
		return s.deliver(ctx, tx, st, m, marker)
	}); err != nil {
		return err
	}
	return s.page(w, http.StatusOK, "Message confirmed", confirmed)
}
