// Package effects holds what a settlement causes inside the database: licences, purchase accounts, webhook deliveries,
// push notifications and e-mails, the last three as outbox rows. Everything runs in the caller's transaction, so none of
// it exists unless the settlement commits. Sending is another package's work, after the commit.
package effects

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// DevicePolicy is an app's device-limit rule, as far as issuing a licence needs it.
type DevicePolicy struct {
	Marker      string // stamped on new licences; its absence is what keeps older unlimited licences unlimited
	PooledSeats bool   // issue with 0 seats so the per-pool caps decide
}

// Config is the deployment's mail identity and licence rules. The *ByApp maps are the raw environment values,
// "app=value" pairs separated by commas, semicolons or newlines.
type Config struct {
	StorefrontURL                      string  // STOREFRONT_URL
	SMTPFrom                           string  // SMTP_FROM; "" omits the sender, and the mailer supplies it
	FromByApp, NameByApp, StorefrontBy string  // EMAIL_FROM_BY_APP, EMAIL_NAME_BY_APP, STOREFRONT_URL_BY_APP
	AdminSessionIdleHours              float64 // ADMIN_SESSION_IDLE_HOURS; 0 or less means sessions never idle out
	DevicePolicies                     map[string]DevicePolicy
}

// Service writes the effects.
type Service struct{ cfg Config }

func New(cfg Config) (*Service, error) {
	if !webURL(cfg.StorefrontURL) {
		return nil, errors.New("effects: STOREFRONT_URL must be an http(s) URL")
	}
	return &Service{cfg}, nil
}

const canaryMarker = "health.canary"

var errReserved = errors.New("payload or topic carries the reserved marker " + canaryMarker)

// notReserved keeps canary traffic apart from real deliveries: only the health canary may use its topic or keys.
func notReserved(topic string, payload map[string]any) error {
	_, canary := payload["canary"]
	if topic == canaryMarker || canary || payload["marker"] == canaryMarker {
		return errReserved
	}
	return nil
}

// Email is one outbox row. The rendered message is stored whole, so a retry sends what the shopper's order looked like
// when it was paid. DedupeKey makes a repeated enqueue do nothing.
type Email struct {
	Kind, Recipient, From, DedupeKey string
	Message                          Message
}

// EnqueueEmail reports whether it added a row.
func EnqueueEmail(ctx context.Context, tx *tenancy.Tx, e Email) (bool, error) {
	payload, err := jsonx.Marshal(struct {
		To      string `json:"to"`
		From    string `json:"from,omitempty"`
		Subject string `json:"subject"`
		HTML    string `json:"html"`
		Text    string `json:"text"`
	}{e.Recipient, e.From, e.Message.Subject, e.Message.HTML, e.Message.Text})
	if err != nil {
		return false, err
	}
	n, err := tx.Exec(ctx, `INSERT INTO email_outbox (store_id, kind, recipient, payload, dedupe_key)
		VALUES ($1, $2, $3, $4::text::jsonb, nullif($5, '')) ON CONFLICT DO NOTHING`, tx.StoreID(), e.Kind, e.Recipient, string(payload), e.DedupeKey)
	return n > 0, err
}

type pushKind string

const (
	pushAlert        pushKind = "apns"
	pushLiveActivity pushKind = "live_activity"
)

// enqueuePush queues one row per registered device. Only live registrations count: a device whose admin session ended or
// lost access must not keep receiving order details.
func (s *Service) enqueuePush(ctx context.Context, tx *tenancy.Tx, topic string, kind pushKind, payload map[string]any) error {
	if err := notReserved(topic, payload); err != nil {
		return err
	}
	body, err := jsonx.Marshal(payload)
	if err != nil {
		return err
	}
	stored := topic
	if kind == pushLiveActivity { // the sender picks the APNs push type from the topic
		stored += "#live"
	}
	_, err = tx.Exec(ctx, `INSERT INTO push_outbox (store_id, topic, device_token, environment, payload)
		SELECT $1, $2, d.token, d.environment, $3::text::jsonb FROM admin_device_token d
		WHERE d.store_id = $1 AND d.kind = $4 AND ('*' = ANY(d.topics) OR $5 = ANY(d.topics))
		  AND EXISTS (SELECT 1 FROM "session" ss WHERE ss.id = d.session_id AND ss.admin_user_id = d.admin_user_id AND ss.expires_at > now()
		    AND EXISTS (SELECT 1 FROM admin_user_store aus WHERE aus.admin_user_id = ss.admin_user_id AND aus.store_id = d.store_id)
		    AND ($6::float8 <= 0 OR coalesce(ss.last_seen_at, ss.created_at) > now() - make_interval(secs => $6::float8 * 3600)))`,
		tx.StoreID(), stored, string(body), string(kind), topic, s.cfg.AdminSessionIdleHours)
	return err
}

// Audit writes one audit row for the store.
func Audit(ctx context.Context, tx *tenancy.Tx, actor, entity, entityID, action string, data map[string]any) error {
	b, err := jsonx.Marshal(data)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "INSERT INTO audit_log (store_id, actor, entity, entity_id, action, data) VALUES ($1, $2, $3, $4, $5, $6::text::jsonb)",
		tx.StoreID(), actor, entity, entityID, action, string(b))
	return err
}

func object(raw json.RawMessage) map[string]any {
	var m map[string]any
	_ = json.Unmarshal(raw, &m) // anything but an object reads as no keys
	return m
}

func nested(m map[string]any, key string) map[string]any {
	o, _ := m[key].(map[string]any)
	return o
}

func distinct(in []string) []string {
	var out []string
	for _, s := range in {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
