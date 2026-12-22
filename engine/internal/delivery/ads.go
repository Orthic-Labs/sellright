package delivery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/delivery/phone"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Ads reports each order paid with real money to OpenAI once, from the server, so that a conversion counts although the
// shopper's browser blocks the pixel. The event id is the one the shop's page sends, and OpenAI drops the second.
//
// Names, e-mail addresses and telephone numbers leave this process only as hashes. The network address and browser of the
// shopper are kept on the order for this one purpose and removed once OpenAI has taken the event.
type Ads struct {
	db    *tenancy.DB
	cfg   AdsConfig
	log   *slog.Logger
	phone *phone.Parser
	http  *http.Client
	now   func() time.Time
	limit int
}

// AdsConfig is off without a pixel id and a key.
type AdsConfig struct {
	PixelID       string         // OPENAI_CAPI_PIXEL_ID
	Key           secrets.Secret // OPENAI_CAPI_KEY
	ValidateOnly  bool           // OPENAI_CAPI_VALIDATE_ONLY, on unless "0"
	StorefrontURL string
	StoreSlug     string // STORE_SLUG; "" reports every store
	Env           string
}

func AdsConfigFromLookup(get func(string) (string, bool), storefrontURL string) AdsConfig {
	text := func(name string) string { v, _ := get(name); return v }
	return AdsConfig{PixelID: jsnum.Trim(text("OPENAI_CAPI_PIXEL_ID")), Key: secrets.Secret(jsnum.Trim(text("OPENAI_CAPI_KEY"))), ValidateOnly: text("OPENAI_CAPI_VALIDATE_ONLY") != "0",
		StorefrontURL: strings.TrimRight(storefrontURL, "/"), StoreSlug: text("STORE_SLUG"), Env: text("NODE_ENV")}
}

// Configured says whether the job exists at all.
func (c AdsConfig) Configured() bool { return c.PixelID != "" && c.Key != "" }

const (
	adsEndpoint = "https://bzr.openai.com/v1/events"
	adsWindow   = 7*24*time.Hour - 30*time.Minute // OpenAI takes events of the last seven days
	adsTries    = 8
	adsTimeout  = 15 * time.Second
	adsBatch    = 50
)

func adsWait(tries int) time.Duration {
	return min(5*time.Minute<<max(0, min(tries, 20)-1), 6*time.Hour)
}

func NewAds(db *tenancy.DB, cfg AdsConfig, log *slog.Logger, h Hooks) (*Ads, error) {
	if h.set() && cfg.Env != "test" {
		return nil, errors.New("delivery: network hooks are refused unless NODE_ENV=test")
	}
	p, err := phone.New()
	if err != nil {
		return nil, err
	}
	t := &http.Transport{DisableKeepAlives: true, TLSClientConfig: h.tls()}
	if h.Dial != nil {
		t.DialContext = h.Dial
	}
	return &Ads{db: db, cfg: cfg, log: log, phone: p, now: time.Now,
		http: &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("unexpected redirect") }}}, nil
}

// ── what is sent ──

func hash(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

var (
	mailShape   = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
	punctuation = regexp.MustCompile("[\\s\\x{FEFF}\\p{Z}!-/:-@\\[-`{-~]")
	phoneMarks  = regexp.MustCompile(`[\s().-]`)
	phoneShape  = regexp.MustCompile(`^\d{8,15}$`)
	twoLetters  = regexp.MustCompile(`^[A-Z]{2}$`)
	blanks      = regexp.MustCompile(`[\s\x{FEFF}\p{Z}]+`)
)

func (a *Ads) phoneDigits(v, country any) string {
	raw, _ := v.(string)
	if raw = jsnum.Trim(raw); raw == "" {
		return ""
	}
	home, _ := country.(string)
	if home = strings.ToUpper(home); !twoLetters.MatchString(home) {
		home = "US"
	}
	digits := a.phone.International(raw, home)
	if digits == "" {
		digits = strings.TrimLeft(strings.TrimPrefix(phoneMarks.ReplaceAllString(raw, ""), "+"), "0")
	}
	if !phoneShape.MatchString(digits) {
		return ""
	}
	return digits
}

func mailOf(v any) string {
	s, _ := v.(string)
	if s = jsnum.Lower(jsnum.Trim(s)); !mailShape.MatchString(s) {
		return ""
	}
	return s
}

func nameOf(v any) string {
	s, _ := v.(string)
	return punctuation.ReplaceAllString(jsnum.Lower(s), "")
}

func splitName(v any) (first, last string) {
	s, _ := v.(string)
	if parts := blanks.Split(jsnum.Trim(s), -1); parts[0] != "" {
		return parts[0], strings.Join(parts[1:], " ")
	}
	return "", ""
}

// three keeps the distinct values that are not empty, at most three.
func three(values []string, f func(string) string) (out []string) {
	for _, v := range values {
		if v == "" {
			continue
		}
		if v = f(v); !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out[:min(3, len(out))]
}

func cut(n int) func(string) string {
	return func(s string) string {
		if u := utf16.Encode([]rune(s)); len(u) > n {
			return string(utf16.Decode(u[:n]))
		}
		return s
	}
}

type adsOrder struct {
	id, code, currency  string
	paidAt              time.Time
	total               int64
	tries               int
	metadata, ship, bil map[string]any
	customer            struct{ id, email, phone, first, last *string }
	lines               []adsLine
}

type adsLine struct {
	sku, product, variant *string
	quantity, total       int64
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func trimmed(values ...any) []string {
	out := make([]string, len(values))
	for i, v := range values {
		s, _ := v.(string)
		out[i] = jsnum.Trim(s)
	}
	return out
}

func or(a, b any) any {
	if a != nil {
		return a
	}
	return b
}

func (a *Ads) event(o adsOrder, sourceURL string) jsval.Fields {
	match, _ := o.metadata["adMatch"].(map[string]any)
	contact, _ := o.metadata["contact"].(map[string]any)
	attribution, _ := o.metadata["attribution"].(map[string]any)
	c := o.customer
	country := or(o.ship["country"], o.bil["country"])
	first, last := splitName(or(o.ship["fullName"], o.bil["fullName"]))
	if str(c.first) != "" {
		first = ""
	}
	if str(c.last) != "" {
		last = ""
	}
	user := jsval.Fields{}
	add := func(key string, values []string) {
		if len(values) > 0 {
			user = append(user, jsval.Field{Key: key, Value: values})
		}
	}
	add("emails_sha256", three([]string{mailOf(contact["email"]), mailOf(str(c.email))}, hash))
	add("phone_numbers_sha256", three([]string{a.phoneDigits(o.ship["phone"], country), a.phoneDigits(o.bil["phone"], or(o.bil["country"], country)), a.phoneDigits(str(c.phone), country)}, hash))
	add("external_ids_sha256", three(trimmed(str(c.id), match["visitorId"]), hash))
	add("first_names_sha256", three([]string{nameOf(str(c.first)), nameOf(first)}, hash))
	add("last_names_sha256", three([]string{nameOf(str(c.last)), nameOf(last)}, hash))
	var countries []string
	for _, v := range three(trimmed(o.ship["country"], o.bil["country"]), cut(2)) {
		if v = strings.ToUpper(v); twoLetters.MatchString(v) {
			countries = append(countries, v)
		}
	}
	add("countries", countries)
	add("regions", three(trimmed(o.ship["province"], o.bil["province"]), cut(128)))
	add("cities", three(trimmed(o.ship["city"], o.bil["city"]), cut(128)))
	add("postal_codes", three(trimmed(o.ship["postalCode"], o.bil["postalCode"]), cut(32)))
	for _, k := range [][2]string{{"obref", "obref"}, {"ip", "ip_address"}, {"userAgent", "user_agent"}} {
		if v, _ := match[k[0]].(string); v != "" {
			user = append(user, jsval.Field{Key: k[1], Value: v})
		}
	}
	contents := []jsval.Fields{}
	for _, l := range o.lines {
		if l.quantity <= 0 || len(contents) == 50 {
			continue
		}
		name := l.variant
		if str(l.product) != "" {
			name = l.product
		}
		id := str(l.sku)
		if id == "" {
			id = str(name)
		}
		if id == "" {
			id = "item"
		}
		item := jsval.Fields{{Key: "id", Value: id}}
		if str(name) != "" {
			item = append(item, jsval.Field{Key: "name", Value: *name})
		}
		contents = append(contents, append(item, jsval.Field{Key: "content_type", Value: "product"}, jsval.Field{Key: "quantity", Value: l.quantity},
			jsval.Field{Key: "amount", Value: int64(jsnum.Round(float64(l.total) / float64(l.quantity)))}, jsval.Field{Key: "currency", Value: o.currency}))
	}
	e := jsval.Fields{{Key: "id", Value: "purchase_" + o.code}, {Key: "type", Value: "order_created"}, {Key: "timestamp_ms", Value: o.paidAt.UnixMilli()}}
	if ref, _ := attribution["oppref"].(string); ref != "" {
		e = append(e, jsval.Field{Key: "oppref", Value: ref})
	}
	return append(e, jsval.Field{Key: "source_url", Value: sourceURL}, jsval.Field{Key: "action_source", Value: "web"}, jsval.Field{Key: "user", Value: user},
		jsval.Field{Key: "data", Value: jsval.Fields{{Key: "type", Value: "contents"}, {Key: "amount", Value: o.total}, {Key: "currency", Value: o.currency}, {Key: "contents", Value: contents}}})
}

// ── the pass ──

type adsAnswer struct {
	accepted, final bool
	status          *int
	detail          string
}

var (
	bearer   = regexp.MustCompile(`(?i)Bearer\s+\S+`)
	anyEmail = regexp.MustCompile(`[^\s"@]+@[^\s"@]+`)
)

// note is what may be kept of an answer: short, and without anything like a key or an address.
func note(s string) string {
	return cut(300)(anyEmail.ReplaceAllString(bearer.ReplaceAllString(blanks.ReplaceAllString(s, " "), "Bearer ***"), "***@***"))
}

func (a *Ads) send(ctx context.Context, e jsval.Fields) (adsAnswer, error) {
	body, err := jsonx.Marshal(jsval.Fields{{Key: "validate_only", Value: a.cfg.ValidateOnly}, {Key: "integration_source", Value: "sellright"}, {Key: "events", Value: []jsval.Fields{e}}})
	if err != nil {
		return adsAnswer{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, adsTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, adsEndpoint+"?pid="+url.QueryEscape(a.cfg.PixelID), bytes.NewReader(body))
	if err != nil {
		return adsAnswer{}, err
	}
	req.Header.Set("Authorization", "Bearer "+a.cfg.Key.Reveal())
	req.Header.Set("Content-Type", "application/json")
	res, err := a.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return adsAnswer{detail: "TimeoutError: The operation was aborted due to timeout"}, nil
		}
		return adsAnswer{detail: "TypeError: fetch failed"}, nil
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	s := res.StatusCode
	switch {
	case s >= 200 && s < 300:
		return adsAnswer{accepted: true}, nil
	case s == 408 || s == 429 || s >= 500:
		return adsAnswer{status: &s, detail: note(string(raw))}, nil
	}
	return adsAnswer{final: true, status: &s, detail: note(string(raw))}, nil
}

// Pass reports every due order once. The order's state is written after each, so a crash repeats at most one event.
func (a *Ads) Pass(ctx context.Context) (accepted, waiting, refused int, err error) {
	now := a.now()
	var stores [][2]string
	if err := a.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		stores, err = collect(ctx, tx, func(scan func(...any) error) (s [2]string, err error) { return s, scan(&s[0], &s[1]) }, "SELECT id::text, slug FROM store WHERE $1 = '' OR slug = $1 ORDER BY id", a.cfg.StoreSlug)
		return err
	}); err != nil {
		return 0, 0, 0, err
	}
	for _, st := range stores {
		var due []adsOrder
		if err := a.db.WithStore(ctx, st[0], func(ctx context.Context, tx *tenancy.Tx) (err error) {
			// An order of a store counts once it has a settled live payment and no settled test payment.
			due, err = collect(ctx, tx, func(scan func(...any) error) (o adsOrder, err error) { return o, scan(&o.id, &o.tries) },
				`SELECT o.id::text, coalesce((o.metadata->'openaiCapi'->>'tries')::int, 0) FROM "order" o
				WHERE o.store_id = $1 AND o.state IN ('Paid', 'PartiallyRefunded', 'Refunded') AND o.deleted_at IS NULL AND NOT o.is_demo
				  AND o.placed_at IS NOT NULL AND o.placed_at > $2
				  AND EXISTS (SELECT 1 FROM payment_attempt pa WHERE pa.order_id = o.id AND pa.status = 'settled' AND pa.mode = 'live')
				  AND NOT EXISTS (SELECT 1 FROM payment_attempt pa WHERE pa.order_id = o.id AND pa.status = 'settled' AND pa.mode = 'test')
				  AND (o.metadata->'openaiCapi' IS NULL
				    OR o.metadata->'openaiCapi'->>'status' = 'retry' AND (o.metadata->'openaiCapi'->>'nextAt')::timestamptz <= $3
				    OR o.metadata->'openaiCapi'->>'status' = 'validated' AND NOT $4::boolean)
				ORDER BY o.placed_at LIMIT $5`, st[0], now.Add(-adsWindow), now, a.cfg.ValidateOnly, cmpOr(a.limit, adsBatch))
			return err
		}); err != nil {
			return accepted, waiting, refused, err
		}
		for _, o := range due {
			if ctx.Err() != nil {
				return accepted, waiting, refused, nil
			}
			found, err := a.load(ctx, st[0], &o)
			if err != nil {
				return accepted, waiting, refused, err
			}
			if !found {
				continue
			}
			answer, err := a.send(context.WithoutCancel(ctx), a.event(o, a.cfg.StorefrontURL+"/checkout/confirmation/"+escapeComponent(o.code)))
			if err != nil {
				return accepted, waiting, refused, err
			}
			status, err := a.record(context.WithoutCancel(ctx), st[0], o, answer, now)
			if err != nil {
				return accepted, waiting, refused, err
			}
			switch status {
			case "sent", "validated":
				accepted++
			case "retry":
				waiting++
			default:
				refused++
			}
			a.log.Info("openai-capi", "store", st[1], "order", o.code, "status", status, "validateOnly", a.cfg.ValidateOnly, "detail", answer.detail)
		}
	}
	return accepted, waiting, refused, nil
}

func (a *Ads) load(ctx context.Context, store string, o *adsOrder) (found bool, err error) {
	err = a.db.WithStore(ctx, store, func(ctx context.Context, tx *tenancy.Tx) error {
		var meta, ship, bill []byte
		c := &o.customer
		err := tx.QueryRow(ctx, `SELECT o.code, o.placed_at, o.currency, o.grand_total, o.metadata, o.shipping_address, o.billing_address, c.id::text, c.email, c.phone, c.first_name, c.last_name
			FROM "order" o LEFT JOIN customer c ON c.id = o.customer_id WHERE o.id = $1`, o.id).
			Scan(&o.code, &o.paidAt, &o.currency, &o.total, &meta, &ship, &bill, &c.id, &c.email, &c.phone, &c.first, &c.last)
		if err != nil {
			if tenancy.NoRows(err) {
				return nil
			}
			return err
		}
		found = true
		_, _, _ = json.Unmarshal(meta, &o.metadata), json.Unmarshal(ship, &o.ship), json.Unmarshal(bill, &o.bil)
		o.lines, err = collect(ctx, tx, func(scan func(...any) error) (l adsLine, err error) {
			return l, scan(&l.sku, &l.product, &l.variant, &l.quantity, &l.total)
		}, "SELECT variant_sku, product_name, variant_name, quantity - edit_removed_qty, line_total FROM order_line WHERE order_id = $1 ORDER BY id", o.id)
		return err
	})
	return found, err
}

func (a *Ads) record(ctx context.Context, store string, o adsOrder, r adsAnswer, now time.Time) (string, error) {
	iso := func(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
	tries := o.tries + 1
	status := "retry"
	switch {
	case r.accepted && a.cfg.ValidateOnly:
		status = "validated"
	case r.accepted:
		status = "sent"
	case r.final:
		status = "rejected"
	case tries >= adsTries:
		status = "failed"
	}
	state := map[string]any{"status": status, "tries": tries, "at": iso(now)}
	if !r.accepted {
		state["httpStatus"], state["detail"] = r.status, r.detail
	}
	if status == "retry" {
		state["nextAt"] = iso(now.Add(adsWait(tries)))
	}
	b, err := jsonx.Marshal(state)
	if err != nil {
		return "", err
	}
	return status, a.db.WithStore(ctx, store, func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE "order" SET metadata = jsonb_set(CASE WHEN $2::boolean THEN coalesce(metadata, '{}'::jsonb) #- '{adMatch,ip}' #- '{adMatch,userAgent}' ELSE coalesce(metadata, '{}'::jsonb) END,
			'{openaiCapi}', $3::text::jsonb) WHERE id = $1`, o.id, status == "sent", string(b))
		return err
	})
}

// escapeComponent is encodeURIComponent.
func escapeComponent(s string) string {
	return strings.NewReplacer("+", "%20", "%21", "!", "%27", "'", "%28", "(", "%29", ")", "%2A", "*").Replace(url.QueryEscape(s))
}
