package delivery

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	pushDeadline = 15 * time.Second
	pushTokenAge = 50 * time.Minute // Apple refuses a token older than an hour, and a sender that makes one per push
	canaryTopic  = "health.canary"
	liveSuffix   = "#live" // the outbox topic of a Live Activity
)

// PushConfig is the Apple key. Without all four parts nothing is sent and the outbox waits.
type PushConfig struct {
	Key                     secrets.Secret // APNS_KEY_P8, a PEM; "\n" may be escaped
	KeyID, TeamID, BundleID string
	SessionIdleHours        float64 // ADMIN_SESSION_IDLE_HOURS
	Env                     string  // NODE_ENV
}

func PushConfigFromLookup(get func(string) (string, bool), idleHours float64) PushConfig {
	text := func(name string) string { v, _ := get(name); return v }
	return PushConfig{Key: secrets.Secret(text("APNS_KEY_P8")), KeyID: text("APNS_KEY_ID"), TeamID: text("APNS_TEAM_ID"), BundleID: text("APNS_BUNDLE_ID"), SessionIdleHours: idleHours, Env: text("NODE_ENV")}
}

func (c PushConfig) configured() bool {
	return c.Key != "" && c.KeyID != "" && c.TeamID != "" && c.BundleID != ""
}

// Pushes sends due push notifications to Apple.
type Pushes struct {
	db    *tenancy.DB
	cfg   PushConfig
	log   *slog.Logger
	http  *http.Client
	hosts map[string]string
	limit int

	mu     sync.Mutex
	token  string
	minted time.Time
}

// NewPushes returns the sender. A key that cannot be read is an error at the first send, as in the TypeScript engine: the
// rows then wait with that reason.
func NewPushes(db *tenancy.DB, cfg PushConfig, log *slog.Logger, h Hooks) (*Pushes, error) {
	if h.set() && cfg.Env != "test" {
		return nil, errors.New("delivery: network hooks are refused unless NODE_ENV=test")
	}
	dial := h.Dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: pushDeadline}).DialContext
	}
	return &Pushes{db: db, cfg: cfg, log: log, hosts: map[string]string{"production": "https://api.push.apple.com", "sandbox": "https://api.sandbox.push.apple.com"},
		http: &http.Client{Transport: &http.Transport{DialContext: dial, ForceAttemptHTTP2: true, TLSClientConfig: h.tls(), IdleConnTimeout: 30 * time.Second},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

type pushRow struct {
	claimed
	topic, device, environment, payload string
}

// Pass sends every store's due notifications once. pruned counts devices that are gone and were forgotten.
func (p *Pushes) Pass(ctx context.Context) (sent, failed, pruned int, err error) {
	if !p.cfg.configured() {
		return 0, 0, 0, nil
	}
	defer p.http.CloseIdleConnections()
	stores, err := storeIDs(ctx, p.db)
	if err != nil {
		return 0, 0, 0, err
	}
	for _, store := range stores {
		if ctx.Err() != nil {
			break
		}
		var due []pushRow
		if err := p.db.WithStore(ctx, store, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			due, err = collect(ctx, tx, func(scan func(...any) error) (r pushRow, err error) {
				return r, scan(&r.id, &r.topic, &r.device, &r.environment, &r.payload, &r.attempts)
			}, `UPDATE push_outbox po SET status = 'processing', attempts = po.attempts + 1, updated_at = now(), claimed_at = now()
				WHERE po.id = ANY(ARRAY(SELECT id FROM push_outbox
				  WHERE store_id = $1 AND (status = 'pending' AND next_attempt_at <= now() OR status = 'processing' AND updated_at < now() - make_interval(secs => $3))
				  ORDER BY next_attempt_at LIMIT $2 FOR UPDATE SKIP LOCKED))
				RETURNING po.id::text, po.topic, po.device_token, po.environment, po.payload::text, po.attempts`, store, batch(p.limit, outboxBatch), claimLife.Seconds())
			return err
		}); err != nil {
			return sent, failed, pruned, err
		}
		for i, r := range due {
			if ctx.Err() != nil {
				return sent, failed, pruned, p.release(ctx, store, due[i:])
			}
			out, err := p.one(context.WithoutCancel(ctx), store, r)
			if err != nil {
				return sent, failed, pruned, err
			}
			switch out {
			case pushSent:
				sent++
			case pushPruned:
				pruned++
			case pushFailed:
				failed++
			}
		}
	}
	if sent+failed+pruned > 0 {
		p.log.Info("push outbox pass", "sent", sent, "failed", failed, "pruned", pruned)
	}
	return sent, failed, pruned, nil
}

func (p *Pushes) release(ctx context.Context, store string, rows []pushRow) error {
	return p.db.WithStore(context.WithoutCancel(ctx), store, func(ctx context.Context, tx *tenancy.Tx) error {
		for _, r := range rows {
			if _, err := tx.Exec(ctx, "UPDATE push_outbox SET status = 'pending', attempts = attempts - 1, claimed_at = NULL, updated_at = now() WHERE id = $1 AND status = 'processing' AND attempts = $2", r.id, r.attempts); err != nil {
				return err
			}
		}
		return nil
	})
}

type pushOutcome int

const (
	pushStale pushOutcome = iota
	pushSent
	pushFailed
	pushPruned
)

func (p *Pushes) one(ctx context.Context, store string, r pushRow) (pushOutcome, error) {
	// A notification goes only to a device whose staff member is still signed in and still works for the store.
	live := r.topic == canaryTopic
	if err := p.db.WithStore(ctx, store, func(ctx context.Context, tx *tenancy.Tx) error {
		n, err := tx.Exec(ctx, "UPDATE push_outbox SET updated_at = now() WHERE id = $1 AND status = 'processing' AND attempts = $2", r.id, r.attempts)
		if err != nil || n == 0 {
			r.id = ""
			return err
		}
		if live {
			return nil
		}
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM admin_device_token d JOIN session s ON s.id = d.session_id AND s.admin_user_id = d.admin_user_id
			WHERE d.token = $1 AND s.expires_at > now()
			  AND EXISTS (SELECT 1 FROM admin_user_store a WHERE a.admin_user_id = s.admin_user_id AND a.store_id = d.store_id)
			  AND ($2::float8 <= 0 OR coalesce(s.last_seen_at, s.created_at) > now() - make_interval(secs => $2::float8 * 3600)))`, r.device, p.cfg.SessionIdleHours).Scan(&live)
	}); err != nil || r.id == "" {
		return pushStale, err
	}
	if !live {
		return p.finish(ctx, store, r, "device registration or its session ended", true, false)
	}
	status, reason, err := p.post(ctx, r)
	text := strings.TrimSpace(fmt.Sprintf("%d %s", status, reason))
	switch {
	case err != nil:
		return p.finish(ctx, store, r, failureText(err), false, false)
	case status == http.StatusOK:
		return p.finish(ctx, store, r, "", false, false)
	case status == http.StatusGone || reason == "Unregistered" || reason == "BadDeviceToken":
		return p.finish(ctx, store, r, "unregistered ("+text+")", true, true)
	}
	return p.finish(ctx, store, r, "apns "+text, false, false)
}

// finish records an outcome; failure "" is success. final failures are not tried again, and prune forgets the device.
func (p *Pushes) finish(ctx context.Context, store string, r pushRow, failure string, final, prune bool) (out pushOutcome, err error) {
	err = p.db.WithStore(ctx, store, func(ctx context.Context, tx *tenancy.Tx) error {
		if failure == "" {
			n, err := tx.Exec(ctx, "UPDATE push_outbox SET status = 'sent', sent_at = now(), updated_at = now(), last_error = NULL, claimed_at = NULL WHERE id = $1 AND status = 'processing' AND attempts = $2", r.id, r.attempts)
			if n > 0 {
				out = pushSent
			}
			return err
		}
		status := "pending"
		if final || r.attempts >= outboxTries {
			status = "dead"
		}
		n, err := tx.Exec(ctx, `UPDATE push_outbox SET last_error = $3, status = $4, updated_at = now(), claimed_at = NULL, first_failed_at = coalesce(first_failed_at, now()),
			next_attempt_at = CASE WHEN $5 THEN next_attempt_at ELSE now() + make_interval(secs => $6) END
			WHERE id = $1 AND status = 'processing' AND attempts = $2`, r.id, r.attempts, failure, status, final, outboxWait(r.attempts).Seconds())
		if err != nil || n == 0 {
			return err
		}
		out = pushFailed
		if prune {
			n, err = tx.Exec(ctx, "DELETE FROM admin_device_token WHERE token = $1", r.device)
			if n > 0 {
				out = pushPruned
			}
		}
		return err
	})
	return out, err
}

func (p *Pushes) post(ctx context.Context, r pushRow) (status int, reason string, err error) {
	host, ok := p.hosts[r.environment]
	if !ok {
		return 0, "", errors.New("unknown push environment")
	}
	jwt, err := p.provider(time.Now())
	if err != nil {
		return 0, "", err
	}
	body, err := jsval.Canonical(&r.payload)
	if err != nil {
		return 0, "", err
	}
	ctx, cancel := context.WithTimeoutCause(ctx, pushDeadline, fmt.Errorf("apns_deadline_exceeded after %s", millis(pushDeadline)))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, host+"/3/device/"+url.PathEscape(r.device), bytes.NewReader(body))
	if err != nil {
		return 0, "", errors.New("the device token cannot be sent to")
	}
	topic, kind := p.cfg.BundleID, "alert"
	if strings.HasSuffix(r.topic, liveSuffix) {
		topic, kind = topic+".push-type.liveactivity", "liveactivity"
	}
	req.Header.Set("Authorization", "bearer "+jwt)
	req.Header.Set("Apns-Topic", topic)
	req.Header.Set("Apns-Push-Type", kind)
	req.Header.Set("Content-Type", "application/json")
	req.Header["User-Agent"] = []string{""}
	res, err := p.http.Do(req)
	if ctx.Err() != nil {
		return 0, "", context.Cause(ctx)
	}
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) { // its text holds the device token
			err = ue.Err
		}
		return 0, "", err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	var answer struct{ Reason string }
	_ = json.Unmarshal(raw, &answer)
	return res.StatusCode, answer.Reason, nil
}

// provider returns the token that proves the sender to Apple.
func (p *Pushes) provider(now time.Time) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.token != "" && now.Sub(p.minted) < pushTokenAge {
		return p.token, nil
	}
	block, _ := pem.Decode([]byte(strings.ReplaceAll(p.cfg.Key.Reveal(), `\n`, "\n")))
	if block == nil {
		return "", errors.New("APNS_KEY_P8 is not a PEM key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := parsed.(*ecdsa.PrivateKey)
	if err != nil || !ok {
		return "", errors.New("APNS_KEY_P8 is not an EC private key")
	}
	encode := base64.RawURLEncoding.EncodeToString
	header, err := jsonx.Marshal(struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}{"ES256", p.cfg.KeyID})
	if err != nil {
		return "", err
	}
	claims, err := jsonx.Marshal(struct {
		Iss string `json:"iss"`
		Iat int64  `json:"iat"`
	}{p.cfg.TeamID, now.Unix()})
	if err != nil {
		return "", err
	}
	text := encode(header) + "." + encode(claims)
	sum := sha256.Sum256([]byte(text))
	r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
	if err != nil {
		return "", err
	}
	raw := make([]byte, 64)
	r.FillBytes(raw[:32])
	s.FillBytes(raw[32:])
	p.token, p.minted = text+"."+encode(raw), now
	return p.token, nil
}

func (h Hooks) tls() *tls.Config {
	return &tls.Config{RootCAs: h.Roots, ServerName: h.Name, MinVersion: tls.VersionTLS12}
}
