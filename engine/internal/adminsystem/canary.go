package adminsystem

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

var (
	canaryChannels = []string{"email", "webhook", "push"}
	canaryKinds    = []string{"order_confirmation", "trial_license_key", "shipping_notification", "password_reset"}
	emailShape     = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
)

const (
	canaryTopic  = "health.canary"
	canaryBucket = "health-canary"
	minute       = time.Minute
)

// CanaryStore is the store a canary mail is rendered for.
type CanaryStore struct {
	ID, Name, Currency string
	Config             json.RawMessage
}

// Canary holds what the route cannot do itself. Email renders one of the four fixed fixtures through the real mail templates
// and queues it with the canary marker, returning the outbox row's id.
type Canary struct {
	Outbound *outbound.Client
	Email    func(ctx context.Context, tx *tenancy.Tx, store CanaryStore, to, kind string) (id string, err error)
}

func texts(v any) (out []string) {
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

// EmitCanary is POST /v1/admin/system/canary. One row per channel (and mail kind), through the real outbox paths, addressed
// only to what the store's health.canary settings name. Every refusal comes before the first insert, so nothing is half sent.
func (s *Service) EmitCanary() adminreq.Handler {
	enum := func(values []string) reqin.Type { return reqin.Enum(values...) }
	body := reqin.Shape(field("slot", reqin.Int(reqin.AtLeast(0))), field("channels", reqin.Array(enum(canaryChannels), reqin.Min(1), reqin.Max(int64(len(canaryChannels))))),
		field("kinds", reqin.Optional(reqin.Array(enum(canaryKinds), reqin.Min(1), reqin.Max(int64(len(canaryKinds)))))))
	return s.signedIn(body, func(w http.ResponseWriter, r *http.Request, b *reqin.Object, admin *auth.AdminPrincipal, _ string) error {
		if err := auth.RequireInstallationAdmin(admin); err != nil {
			return err
		}
		st, err := auth.RequireStore(admin, r)
		if err != nil {
			return err
		}
		return s.emit(w, r, b, admin, st)
	})
}

func (s *Service) emit(w http.ResponseWriter, r *http.Request, body *reqin.Object, admin *auth.AdminPrincipal, st *auth.StoreAccess) error {
	ctx := r.Context()
	slot := body.Int("slot")
	channels, kinds := texts(body.Value("channels")), canaryKinds
	if body.Has("kinds") && len(body.List("kinds")) > 0 {
		kinds = nil
		for _, k := range texts(body.Value("kinds")) {
			if !slices.Contains(kinds, k) {
				kinds = append(kinds, k)
			}
		}
	}
	// Each channel's minute is taken before anything is done, so that of two emits at once only one goes through; a
	// request that ends in a refusal or a failure gives back what it took.
	var taken []string
	sent := false
	defer func() {
		if sent {
			return
		}
		release, cancel := settled(ctx)
		defer cancel()
		for _, key := range taken {
			if err := s.Limiter.Backend().Clear(release, canaryBucket, key); err != nil {
				s.Log.Error("canary_budget_release_failed", "err", err.Error())
			}
		}
	}()
	worst := 0
	for i, ch := range channels {
		if slices.Contains(channels[:i], ch) {
			continue
		}
		retry, err := s.Limiter.Backend().Consume(ctx, canaryBucket, st.StoreID+"|"+ch, minute, 1)
		if err != nil {
			return err
		}
		if retry == 0 {
			taken = append(taken, st.StoreID+"|"+ch)
		}
		worst = max(worst, retry)
	}
	if worst > 0 {
		return &adminreq.Detailed{Err: httpxError(http.StatusTooManyRequests, "canary_rate_limited", "canary rate limit: one emit per channel per minute"), Extra: obj{kv("retryAfterSeconds", worst)}}
	}
	// validateCanaryRequest: the schema has settled the rest.
	switch {
	case len(slices.Compact(slices.Sorted(slices.Values(channels)))) != len(channels):
		return coded(http.StatusUnprocessableEntity, "canary_channels_duplicate", "channels", "channels must be unique")
	case body.Has("kinds") && !slices.Contains(channels, "email"):
		return coded(http.StatusUnprocessableEntity, "canary_kinds_without_email", "kinds", "kinds requires the email channel")
	}
	var name, currency string
	var raw json.RawMessage
	if err := s.DB.WithStore(ctx, st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "select name, currency, coalesce(config, '{}') from store where id = $1 limit 1", tx.StoreID()).Scan(&name, &currency, &raw)
	}); err != nil {
		if tenancy.NoRows(err) {
			return coded(http.StatusNotFound, "store_not_found", "", "store not found")
		}
		return err
	}
	cfg := adminreq.Object(mustDecode(raw))
	text := func(key string) string {
		v, _ := adminreq.At(cfg, "health", "canary", key).(string)
		return jsnum.Trim(v)
	}
	email, hook, token, environment := text("email"), text("webhookUrl"), text("pushToken"), text("pushEnvironment")
	skipped, plan := []obj{}, []string{}
	if slices.Contains(channels, "email") {
		if email == "" || !emailShape.MatchString(email) {
			return coded(http.StatusUnprocessableEntity, "canary_email_not_configured", "health.canary.email", "health.canary.email is not configured")
		}
		plan = append(plan, "email")
	}
	if slices.Contains(channels, "webhook") {
		if hook == "" {
			return coded(http.StatusUnprocessableEntity, "canary_webhook_not_configured", "health.canary.webhookUrl", "health.canary.webhookUrl is not configured")
		}
		if _, err := s.Canary.Outbound.AssertSafe(ctx, hook); err != nil {
			return coded(http.StatusUnprocessableEntity, "canary_webhook_url_unsafe", "health.canary.webhookUrl", "health.canary.webhookUrl refused: "+err.Error())
		}
		plan = append(plan, "webhook")
	}
	if slices.Contains(channels, "push") {
		switch {
		case !s.PushEnabled:
			skipped = append(skipped, obj{kv("channel", "push"), kv("reason", "push_jobs_disabled")})
		case token == "":
			return coded(http.StatusUnprocessableEntity, "canary_push_not_configured", "health.canary.pushToken", "health.canary.pushToken is not configured")
		default:
			plan = append(plan, "push")
		}
	}
	if environment == "" {
		environment = s.APNSDefault
	}
	rows := []obj{}
	store := CanaryStore{ID: st.StoreID, Name: name, Currency: currency, Config: raw}
	if err := s.DB.WithStore(ctx, st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows = rows[:0]
		if slices.Contains(plan, "email") {
			for _, kind := range kinds {
				id, err := s.Canary.Email(ctx, tx, store, email, kind)
				if err != nil {
					return err
				}
				rows = append(rows, obj{kv("channel", "email"), kv("kind", kind), kv("id", id)})
			}
		}
		if slices.Contains(plan, "webhook") {
			endpoint, err := canaryEndpoint(ctx, tx, hook)
			if err != nil {
				return err
			}
			id, err := events.EmitCanary(ctx, tx, endpoint, map[string]any{"slot": slot, "emittedAt": jsval.ISO(s.nowMS())})
			if err != nil {
				return err
			}
			rows = append(rows, obj{kv("channel", "webhook"), kv("id", id)})
		}
		if slices.Contains(plan, "push") {
			payload, err := jsonx.Marshal(obj{kv("aps", obj{kv("alert", obj{kv("title", "Health canary"), kv("body", "slot "+itoa(slot))})}), kv("slot", slot), kv("canary", true), kv("marker", canaryTopic)})
			if err != nil {
				return err
			}
			var id string
			if err := tx.QueryRow(ctx, "insert into push_outbox (store_id, topic, device_token, environment, payload) values ($1, $2, $3, $4, $5::text::jsonb) returning id::text",
				tx.StoreID(), canaryTopic, token, environment, string(payload)).Scan(&id); err != nil {
				return err
			}
			rows = append(rows, obj{kv("channel", "push"), kv("id", id)})
		}
		return nil
	}); err != nil {
		return err
	}
	sent = true // the rows are committed: the minute stays spent
	if err := s.installationAudit(ctx, admin, "health_canary_emit"); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, obj{kv("slot", slot), kv("rows", rows), kv("skipped", skipped)})
}

// canaryEndpoint is the store's one canary endpoint: subscribed to the canary topic alone, made here, because a merchant cannot
// subscribe to a reserved topic.
func canaryEndpoint(ctx context.Context, tx *tenancy.Tx, url string) (id string, err error) {
	var enabled bool
	err = tx.QueryRow(ctx, "select id::text, enabled from webhook_endpoint where store_id = $1 and url = $2 and topics @> ARRAY[$3]::text[] limit 1", tx.StoreID(), url, canaryTopic).Scan(&id, &enabled)
	switch {
	case err == nil:
		if !enabled {
			_, err = tx.Exec(ctx, "update webhook_endpoint set enabled = true where id = $1", id)
		}
		return id, err
	case !tenancy.NoRows(err):
		return "", err
	}
	secret := make([]byte, 24)
	_, _ = rand.Read(secret)
	err = tx.QueryRow(ctx, "insert into webhook_endpoint (store_id, url, topics, secret) values ($1, $2, ARRAY[$3]::text[], $4) returning id::text", tx.StoreID(), url, canaryTopic, hex.EncodeToString(secret)).Scan(&id)
	return id, err
}
