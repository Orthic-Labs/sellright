package shopper

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/storekeys"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// SheerID proves that a customer is a student, a teacher, in the military and so on, which some coupons require. The
// customer verifies on SheerID's pages; its webhook then names the attempt, and we ask SheerID for the outcome instead of
// believing the webhook.
//
// sheerid_verification holds the attempts. Three columns of customer repeat the outcome for the coupon rules and are
// recomputed after every change. Imported customers have entries there without an attempt; those are kept until they expire.

type sheerConfig struct {
	set                                                bool
	program, theme, webhookSecret, clientID, clientKey string
	base, authURL, verifyBase                          string
	days                                               *float64
	segments                                           map[string]any
	rawSegments                                        any
}

func readSheerConfig(config json.RawMessage) (c sheerConfig) {
	v, ok := jsval.Get(jsval.Parse(config), "sheerid").(map[string]any)
	if !ok {
		return c
	}
	t := func(k string) string { s, _ := jsval.Text(v[k]); return s }
	c = sheerConfig{set: true, program: t("programId"), theme: t("theme"), webhookSecret: t("webhookSecret"), clientID: t("clientId"), clientKey: t("clientSecret"),
		base: strings.TrimRight(cmp.Or(t("baseUrl"), "https://services.sheerid.com"), "/"), authURL: cmp.Or(t("authUrl"), "https://auth.sheerid.com/oauth/token"), rawSegments: v["segments"]}
	c.verifyBase = strings.TrimRight(cmp.Or(t("verifyBaseUrl"), c.base+"/verify"), "/")
	if n, ok := v["verificationTtlDays"].(float64); ok {
		c.days = &n
	}
	c.segments, _ = v["segments"].(map[string]any)
	return c
}

// openSheerConfig is readSheerConfig with the keys, which are sealed.
func (s *Service) openSheerConfig(ctx context.Context, tx *tenancy.Tx, config json.RawMessage) (c sheerConfig, err error) {
	c = readSheerConfig(config)
	if !c.set {
		return c, nil
	}
	if c.webhookSecret, err = storekeys.Open(ctx, tx, s.Key, storekeys.SheerIDWebhook, c.webhookSecret); err != nil {
		return c, err
	}
	c.clientKey, err = storekeys.Open(ctx, tx, s.Key, storekeys.SheerIDClient, c.clientKey)
	return c, err
}

// segment maps SheerID's segment to our category and its discount. An unknown one maps to nothing and grants nothing.
func (c sheerConfig) segment(name string) (category *string, percent *float64) {
	known := map[string]struct {
		category string
		percent  float64
	}{"military": {"military", 20}, "first_responder": {"first_responder", 20}, "teacher": {"teacher", 15}, "student": {"student", 15}, "medical": {"medical", 20},
		"healthcare": {"medical", 20}, "senior": {"senior", 15}}
	if own, ok := c.segments[name]; ok {
		if s, ok := jsval.Text(jsval.Get(own, "category")); ok {
			category = &s
		}
		if n, ok := jsval.Get(own, "discountPercent").(float64); ok {
			percent = &n
		}
		return category, percent
	}
	if k, ok := known[name]; ok {
		return &k.category, &k.percent
	}
	return nil, nil
}

func (c sheerConfig) life() time.Duration {
	days := 365.0
	if c.days != nil {
		days = *c.days
	}
	return time.Duration(math.Max(1, days) * 24 * float64(time.Hour))
}

// verifyURL is the hosted page. The customer id in it is how the outcome finds the customer again.
func (c sheerConfig) verifyURL(program, customerID string) string {
	form := func(s string) string {
		return strings.NewReplacer("~", "%7E", "%2A", "*").Replace(url.QueryEscape(s))
	}
	u := c.verifyBase + "/" + jsval.EncodeComponent(program) + "/?metadata=" + form(`{"customerId":"`+customerID+`"}`)
	if c.theme != "" {
		u += "&theme=" + form(c.theme)
	}
	return u
}

func (s *Service) customer(ctx context.Context, tx *tenancy.Tx, r *http.Request) (*auth.Customer, error) {
	c, err := s.Auth.ResolveCustomer(ctx, tx, auth.CustomerToken(r), auth.RenewNever)
	if err == nil && c == nil {
		err = httpx.NewError(http.StatusUnauthorized, "", "not authenticated")
	}
	return c, err
}

var startBody = reqin.Shape(reqin.Field{Name: "programId", Type: reqin.Optional(reqin.String(reqin.Min(1), reqin.Max(128)))})

// StartVerification is POST /v1/shop/sheerid/start.
func (s *Service) StartVerification(w http.ResponseWriter, r *http.Request) error {
	in, err := reqin.Body(r, startBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	cfg := readSheerConfig(st.Config)
	program := cmp.Or(in.Text("programId"), cfg.program)
	if !cfg.set || program == "" {
		return httpx.NewError(http.StatusConflict, "", "SheerID is not configured for this store")
	}
	var out struct {
		ID  string `json:"verificationId"`
		URL string `json:"verificationUrl"`
	}
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		c, err := s.customer(ctx, tx, r)
		if err != nil {
			return err
		}
		out.URL = cfg.verifyURL(program, c.ID)
		return tx.QueryRow(ctx, "INSERT INTO sheerid_verification (store_id, customer_id, program_id, status) VALUES ($1, $2, $3, 'pending') RETURNING id::text", st.ID, c.ID, program).Scan(&out.ID)
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

type verification struct {
	Program   string  `json:"programId"`
	Category  *string `json:"category"`
	Status    string  `json:"status"`
	ExpiresAt *string `json:"expiresAt"`
	CreatedAt string  `json:"createdAt"`
}

// VerificationStatus is GET /v1/shop/sheerid/status. It recomputes first, so that an expired verification is gone even if the
// sweep has not run.
func (s *Service) VerificationStatus(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	var out struct {
		Active []string       `json:"activeVerifications"`
		List   []verification `json:"verifications"`
	}
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		c, err := s.customer(ctx, tx, r)
		if err != nil {
			return err
		}
		if out.Active, err = recompute(ctx, tx, c.ID); err != nil {
			return err
		}
		out.List, err = collect(ctx, tx, func(scan func(...any) error) (v verification, err error) {
			var expires *time.Time
			var created time.Time
			err = scan(&v.Program, &v.Category, &v.Status, &expires, &created)
			v.ExpiresAt, v.CreatedAt = jsval.ISOOrNil(expires), jsval.ISO(created)
			return v, err
		}, "SELECT program_id, category, status, expires_at, created_at FROM sheerid_verification WHERE store_id = $1 AND customer_id = $2 ORDER BY created_at DESC", st.ID, c.ID)
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

// entries reads customer.sheerid_verifications; ok is false for an unknown customer.
func entries(ctx context.Context, tx *tenancy.Tx, customerID string) (list []any, ok bool, err error) {
	var raw json.RawMessage
	err = tx.QueryRow(ctx, "SELECT sheerid_verifications FROM customer WHERE store_id = $1 AND id = $2 LIMIT 1", tx.StoreID(), customerID).Scan(&raw)
	if tenancy.NoRows(err) {
		return nil, false, nil
	}
	list, _ = jsval.Parse(raw).([]any)
	return list, err == nil, err
}

func field(entry any, name string) string { s, _ := jsval.Text(jsval.Get(entry, name)); return s }

func jsonText(v any) (string, error) { b, err := jsonx.Marshal(v); return string(b), err }

func expired(at string, now time.Time) bool {
	for _, layout := range []string{time.RFC3339Nano, time.DateOnly} {
		if t, err := time.Parse(layout, at); err == nil {
			return !t.After(now)
		}
	}
	return false // an unreadable date does not expire, as in the source
}

// recompute rebuilds the customer's three columns from the attempts and the imported entries, and returns the categories
// that hold now.
func recompute(ctx context.Context, tx *tenancy.Tx, customerID string) ([]string, error) {
	old, ok, err := entries(ctx, tx, customerID)
	if err != nil || !ok {
		return []string{}, err
	}
	type attempt struct {
		id, category    *string
		program, status string
		percent         *int64
		updated         time.Time
		expires         *time.Time
	}
	attempts, err := collect(ctx, tx, func(scan func(...any) error) (a attempt, err error) {
		return a, scan(&a.id, &a.category, &a.program, &a.status, &a.percent, &a.updated, &a.expires)
	}, "SELECT verification_id, category, program_id, status, discount_percent, updated_at, expires_at FROM sheerid_verification WHERE store_id = $1 AND customer_id = $2", tx.StoreID(), customerID)
	if err != nil {
		return nil, err
	}
	at, managed := time.Now(), map[string]bool{}
	for _, a := range attempts {
		if a.id != nil {
			managed[*a.id] = true
		}
	}
	keep, active, metadata := []any{}, []string{}, map[string]any{}
	add := func(e map[string]any) {
		keep = append(keep, e)
		category := jsval.String(e["category"])
		if !slices.Contains(active, category) {
			active = append(active, category)
		}
		m := map[string]any{}
		for from, to := range map[string]string{"discountPercent": "discountPercent", "expiresAt": "expiresAt", "verifiedAt": "lastVerified"} {
			if v, ok := e[from]; ok {
				m[to] = v
			}
		}
		metadata[category] = m
	}
	for _, x := range old {
		e, _ := x.(map[string]any)
		if id := field(e, "verificationId"); id != "" && managed[id] || field(e, "expiresAt") != "" && expired(field(e, "expiresAt"), at) {
			continue
		}
		if e["status"] == "verified" && jsval.Truthy(e["category"]) {
			add(e)
		}
	}
	for _, a := range attempts {
		if a.status != "success" || a.category == nil || *a.category == "" || a.expires != nil && !a.expires.After(at) {
			continue
		}
		percent := int64(0)
		if a.percent != nil {
			percent = *a.percent
		}
		add(map[string]any{"programId": a.program, "category": *a.category, "verificationId": a.id, "status": "verified", "discountPercent": percent, "verifiedAt": jsval.ISO(a.updated), "expiresAt": jsval.ISOOrNil(a.expires)})
	}
	list, err := jsonText(keep)
	if err != nil {
		return nil, err
	}
	meta, err := jsonText(metadata)
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, "UPDATE customer SET sheerid_verifications = $3::text::jsonb, active_verifications = $4, verification_metadata = $5::text::jsonb, updated_at = $6 WHERE store_id = $1 AND id = $2",
		tx.StoreID(), customerID, list, active, meta, now())
	return active, err
}

func setEntries(ctx context.Context, tx *tenancy.Tx, customerID string, list []any) error {
	raw, err := jsonText(append([]any{}, list...))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE customer SET sheerid_verifications = $3::text::jsonb WHERE store_id = $1 AND id = $2", tx.StoreID(), customerID, raw)
	return err
}

func auditCustomer(ctx context.Context, tx *tenancy.Tx, actor, customerID, action string, data any) error {
	raw, err := jsonText(data)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "INSERT INTO audit_log (store_id, actor, entity, entity_id, action, data) VALUES ($1, $2, 'customer', $3, $4, $5::text::jsonb)", tx.StoreID(), actor, customerID, action, raw)
	return err
}

// revoke withdraws one category, imported entries included.
func revoke(ctx context.Context, tx *tenancy.Tx, customerID, category, actor string) (int64, error) {
	n, err := tx.Exec(ctx, "UPDATE sheerid_verification SET status = 'revoked', updated_at = $4 WHERE store_id = $1 AND customer_id = $2 AND category = $3 AND status = 'success'", tx.StoreID(), customerID, category, now())
	if err != nil {
		return 0, err
	}
	list, ok, err := entries(ctx, tx, customerID)
	if err != nil {
		return 0, err
	}
	if ok {
		if err := setEntries(ctx, tx, customerID, slices.DeleteFunc(list, func(e any) bool { return field(e, "category") == category })); err != nil {
			return 0, err
		}
	}
	if _, err := recompute(ctx, tx, customerID); err != nil {
		return 0, err
	}
	return n, auditCustomer(ctx, tx, actor, customerID, "verification_revoked", map[string]any{"category": category, "rows": n})
}

// ── webhook ──

// SheerIDWebhook is POST /v1/webhooks/sheerid/{storeId}. The signature over the raw body, with the store's own secret, is the
// authentication. A store without a secret accepts nothing.
func (s *Service) SheerIDWebhook(w http.ResponseWriter, r *http.Request) error {
	storeID := r.PathValue("storeId")
	if !reqin.IsUUID(storeID) {
		return fail(http.StatusNotFound, "UNKNOWN_STORE", "unknown store")
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if len(raw) > 262144 {
		return fail(http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "payload too large")
	}
	var cfg sheerConfig
	if err := s.DB.WithStore(r.Context(), storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		st, err := storeRow(ctx, tx)
		if st != nil {
			cfg, err = s.openSheerConfig(ctx, tx, st.Config)
		}
		return err
	}); err != nil {
		return err
	}
	sent, _ := auth.Header(r, "X-Sheerid-Signature")
	// The other engine signs the body's text: bytes that are not text, or a byte order mark, never match there.
	if cfg.webhookSecret == "" || !utf8.Valid(raw) || bytes.HasPrefix(raw, []byte("\xEF\xBB\xBF")) || !hmac.Equal([]byte(strings.ToLower(sent)), []byte(sign(cfg.webhookSecret, string(raw)))) {
		return fail(http.StatusUnauthorized, "INVALID_SIGNATURE", "invalid signature")
	}
	if !json.Valid(raw) {
		return fail(http.StatusBadRequest, "INVALID_EVENT", "invalid event")
	}
	id := ""
	if v := jsval.Get(jsval.Parse(raw), "verificationId"); v != nil {
		id = jsval.String(v)
	}
	if id == "" {
		return fail(http.StatusBadRequest, "VERIFICATION_ID_REQUIRED", "verificationId required")
	}
	if cfg.clientID == "" || cfg.clientKey == "" {
		return fail(http.StatusServiceUnavailable, "SHEERID_NOT_CONFIGURED", "SheerID API credentials not configured")
	}
	details, err := s.sheerDetails(r.Context(), cfg, id) // before the transaction: it may take seconds
	if err != nil {
		return err
	}
	var result outcome
	if err := s.DB.WithStore(r.Context(), storeID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		result, err = applyDetails(ctx, tx, details, cfg)
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		Received bool    `json:"received"`
		Result   outcome `json:"result"`
	}{true, result})
}

func (s *Service) sheerCall(ctx context.Context, what string, req outbound.Request) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := s.SheerID.Do(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("SheerID %s failed: %w", what, err)
	}
	if res.Status/100 != 2 {
		return nil, fmt.Errorf("SheerID %s failed: HTTP %d", what, res.Status)
	}
	if !json.Valid(res.Body) {
		return nil, fail(http.StatusBadGateway, "UPSTREAM_UNAVAILABLE", "SheerID sent an unreadable answer")
	}
	return jsval.Parse(res.Body), nil
}

func (s *Service) sheerDetails(ctx context.Context, cfg sheerConfig, id string) (any, error) {
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {cfg.clientID}, "client_secret": {cfg.clientKey}, "audience": {"https://services.sheerid.com/rest/"}}
	token, err := s.sheerCall(ctx, "auth", outbound.Request{Method: http.MethodPost, URL: cfg.authURL, Header: http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, Body: []byte(form.Encode())})
	if err != nil {
		return nil, err
	}
	access := field(token, "access_token")
	if access == "" {
		return nil, errors.New("SheerID auth returned no access_token")
	}
	return s.sheerCall(ctx, "verification details", outbound.Request{URL: cfg.base + "/rest/v2/verification/" + jsval.EncodeComponent(id) + "/details",
		Header: http.Header{"Authorization": {"Bearer " + access}, "Content-Type": {"application/json"}}})
}

type outcome struct {
	Outcome        string  `json:"outcome"`
	CustomerID     *string `json:"customerId,omitempty"`
	Category       *string `json:"category,omitempty"`
	VerificationID string  `json:"verificationId"`
	Reason         string  `json:"reason,omitempty"`
}

// applyDetails records the outcome of one attempt. An attempt that has ended is only reported again. A failure withdraws the
// category even if an earlier attempt had granted it.
func applyDetails(ctx context.Context, tx *tenancy.Tx, details any, cfg sheerConfig) (o outcome, err error) {
	if v := jsval.Get(details, "verificationId"); v != nil {
		o.VerificationID = jsval.String(v)
	}
	if o.VerificationID == "" {
		return o, errors.New("verificationId missing from SheerID details")
	}
	var rowID, status, program string
	err = tx.QueryRow(ctx, "SELECT id::text, status, program_id, customer_id::text, category FROM sheerid_verification WHERE verification_id = $1 AND store_id = $2 LIMIT 1", o.VerificationID, tx.StoreID()).
		Scan(&rowID, &status, &program, &o.CustomerID, &o.Category)
	known := err == nil
	if err != nil && !tenancy.NoRows(err) {
		return o, err
	}
	if known && status != "pending" {
		o.Outcome, o.Reason = status, "duplicate delivery"
		if status == "success" {
			o.Outcome = "verified"
		}
		return o, nil
	}
	step, segment := field(jsval.Get(details, "lastResponse"), "currentStep"), field(jsval.Get(details, "lastResponse"), "segment")
	if step == "" {
		return o, errors.New("currentStep missing from SheerID details")
	}
	o.CustomerID = text(field(jsval.Get(details, "personInfo", "metadata"), "customerId"))
	if o.CustomerID != nil && *o.CustomerID == "anonymous" {
		o.CustomerID = nil
	}
	category, percent := cfg.segment(segment)
	o.Category = category
	if !known {
		program = cmp.Or(cfg.program, segment, "unknown")
	}
	ok := step == "success" && category != nil && *category != "" && o.CustomerID != nil
	status, at := "failed", now()
	var expires *time.Time
	if ok {
		t := at.Add(cfg.life())
		status, expires = "success", &t
	}
	note := map[string]any{"currentStep": step, "subSegment": jsval.Get(details, "lastResponse", "subSegment")}
	if segment != "" {
		note["segment"] = segment
	}
	noted, err := jsonText(note)
	if err != nil {
		return o, err
	}
	values := []any{tx.StoreID(), o.VerificationID, o.CustomerID, category, percent, program, status, expires, noted, at}
	const set = "verification_id = $2, customer_id = $3, category = $4, discount_percent = $5, program_id = $6, status = $7, expires_at = $8, details = $9::text::jsonb, updated_at = $10"
	n := int64(0)
	switch {
	case known:
		n, err = tx.Exec(ctx, "UPDATE sheerid_verification SET "+set+" WHERE store_id = $1 AND id = $11", append(values, rowID)...)
	case o.CustomerID != nil: // the customer's latest attempt that SheerID has not named yet is this one
		n, err = tx.Exec(ctx, "UPDATE sheerid_verification SET "+set+` WHERE id = (SELECT id FROM sheerid_verification WHERE store_id = $1 AND customer_id = $3 AND status = 'pending' AND verification_id IS NULL
			ORDER BY created_at DESC LIMIT 1)`, values...)
	}
	if err == nil && n == 0 {
		_, err = tx.Exec(ctx, `INSERT INTO sheerid_verification (store_id, verification_id, customer_id, category, discount_percent, program_id, status, expires_at, details, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::text::jsonb, $10)`, values...)
	}
	if err != nil {
		return o, err
	}
	if o.CustomerID == nil {
		return outcome{Outcome: "skipped", VerificationID: o.VerificationID, Reason: "no customer metadata"}, nil
	}
	if !ok && category != nil && *category != "" {
		_, err = revoke(ctx, tx, *o.CustomerID, *category, "sheerid:webhook")
	} else {
		_, err = recompute(ctx, tx, *o.CustomerID)
	}
	if err != nil {
		return o, err
	}
	o.Outcome = "failed"
	action := "verification_failed"
	if ok {
		o.Outcome, action = "verified", "verification_succeeded"
	}
	data := map[string]any{"verificationId": o.VerificationID, "category": category}
	if segment != "" {
		data["segment"] = segment
	}
	if err := auditCustomer(ctx, tx, "sheerid:webhook", *o.CustomerID, action, data); err != nil || !ok {
		return o, err
	}
	return o, events.Emit(ctx, tx, "customer.verified", jsval.Fields{{Key: "customerId", Value: *o.CustomerID}, {Key: "category", Value: *category}, {Key: "verificationId", Value: o.VerificationID}})
}

// SweepVerifications ends the verifications of one store whose time is over and returns how many.
func (s *Service) SweepVerifications(ctx context.Context, storeID string) (n int, err error) {
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		stale, err := collect(ctx, tx, func(scan func(...any) error) (id *string, err error) { return id, scan(&id) },
			"UPDATE sheerid_verification SET status = 'expired', updated_at = $2 WHERE store_id = $1 AND status = 'success' AND expires_at IS NOT NULL AND expires_at < now() RETURNING customer_id::text", storeID, now())
		if err != nil {
			return err
		}
		n = len(stale)
		seen := map[string]bool{}
		for _, id := range stale {
			if id == nil || seen[*id] {
				continue
			}
			seen[*id] = true
			if _, err := recompute(ctx, tx, *id); err != nil {
				return err
			}
		}
		return nil
	})
	return n, err
}

// ── admin ──

const verificationPermission = "customer_verification"

type access int

const (
	reading access = iota
	managing
	verifying // may change a customer's eligibility
)

func (s *Service) staff(r *http.Request, need access) (*auth.AdminPrincipal, *auth.StoreAccess, error) {
	admin, _, err := s.Auth.RequireAdmin(r)
	if err != nil {
		return nil, nil, err
	}
	st, err := auth.RequireStore(admin, r)
	if err != nil {
		return nil, nil, err
	}
	switch need {
	case reading:
	case managing:
		err = auth.RequireManage(st)
	case verifying:
		if err = auth.RequireWrite(st); err == nil {
			err = auth.RequirePermission(st, verificationPermission)
		}
	default:
		err = errors.New("shopper: unknown access")
	}
	return admin, st, err
}

func errCustomer() error { return httpx.NewError(http.StatusNotFound, "", "customer not found") }

// SheerIDConfig is GET /v1/admin/sheerid/config. It says that secrets are set, never what they are.
func (s *Service) SheerIDConfig(w http.ResponseWriter, r *http.Request) error {
	_, st, err := s.staff(r, reading)
	if err != nil {
		return err
	}
	var cfg sheerConfig
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		row, err := storeRow(ctx, tx)
		if row != nil {
			cfg, err = s.openSheerConfig(ctx, tx, row.Config)
		}
		return err
	}); err != nil {
		return err
	}
	days := 365.0
	if cfg.days != nil {
		days = *cfg.days
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		StoreID     string  `json:"storeId"`
		Configured  bool    `json:"configured"`
		Program     *string `json:"programId"`
		Theme       *string `json:"theme"`
		Webhook     bool    `json:"hasWebhookSecret"`
		Credentials bool    `json:"hasClientCredentials"`
		Days        float64 `json:"verificationTtlDays"`
		Segments    any     `json:"segments"`
	}{st.StoreID, cfg.program != "", text(cfg.program), text(cfg.theme), cfg.webhookSecret != "", cfg.clientID != "" && cfg.clientKey != "", days, cfg.rawSegments})
}

func secretText(max int64) reqin.Type { return reqin.Nullish(reqin.String(reqin.Max(max))) }

var webURL = reqin.Nullish(reqin.String(reqin.URL(), reqin.Max(512)))

var sheerBody = reqin.Shape(reqin.Field{Name: "programId", Type: reqin.Nullish(reqin.String(reqin.Min(1), reqin.Max(128)))}, reqin.Field{Name: "theme", Type: secretText(128)},
	reqin.Field{Name: "webhookSecret", Type: secretText(256)}, reqin.Field{Name: "clientId", Type: secretText(256)}, reqin.Field{Name: "clientSecret", Type: secretText(256)},
	reqin.Field{Name: "baseUrl", Type: webURL}, reqin.Field{Name: "authUrl", Type: webURL}, reqin.Field{Name: "verifyBaseUrl", Type: webURL},
	reqin.Field{Name: "verificationTtlDays", Type: reqin.Nullish(reqin.Int(reqin.AtLeast(1), reqin.AtMost(3650)))},
	reqin.Field{Name: "segments", Type: reqin.Nullish(reqin.Record(reqin.String(), reqin.Shape(reqin.Field{Name: "category", Type: reqin.Optional(reqin.String())},
		reqin.Field{Name: "discountPercent", Type: reqin.Optional(reqin.Int(reqin.AtLeast(0), reqin.AtMost(100)))})))})

// SetSheerIDConfig is PATCH /v1/admin/sheerid/config. An absent field stays, null clears it.
func (s *Service) SetSheerIDConfig(w http.ResponseWriter, r *http.Request) error {
	in, err := reqin.Body(r, sheerBody)
	if err != nil {
		return reqin.AdminError(err)
	}
	admin, st, err := s.staff(r, managing)
	if err != nil {
		return err
	}
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		var raw json.RawMessage
		if err := tx.QueryRow(ctx, "SELECT coalesce(config, '{}'::jsonb) FROM store WHERE id = $1 LIMIT 1 FOR UPDATE", st.StoreID).Scan(&raw); err != nil {
			return err
		}
		own := map[string]json.RawMessage{} // the rest of the config stays as it is, numbers included
		var config map[string]json.RawMessage
		if err := json.Unmarshal(raw, &config); err != nil {
			return err
		}
		_ = json.Unmarshal(config["sheerid"], &own)
		own = maps.Clone(own)
		if own == nil {
			own = map[string]json.RawMessage{}
		}
		for _, k := range in.Keys() {
			v := in.Value(k)
			if n, ok := map[string]storekeys.Name{"webhookSecret": storekeys.SheerIDWebhook, "clientSecret": storekeys.SheerIDClient}[k]; ok {
				if err := storekeys.Save(ctx, tx, s.Key, n, in.Text(k), admin.Email); err != nil {
					return err
				}
				v = nil // never in the config
			}
			if v == nil {
				delete(own, k)
				continue
			}
			b, err := jsonx.Marshal(v)
			if err != nil {
				return err
			}
			own[k] = b
		}
		b, err := json.Marshal(own)
		if err != nil {
			return err
		}
		config["sheerid"] = b
		if b, err = json.Marshal(config); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE store SET config = $2::text::jsonb WHERE id = $1", st.StoreID, string(b)); err != nil {
			return err
		}
		note, err := jsonText(map[string]any{"programId": jsval.Parse(own["programId"])})
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO audit_log (store_id, actor, entity, entity_id, action, data) VALUES ($1::uuid, $2, 'store', $1::text, 'sheerid_config', $3::text::jsonb)", st.StoreID, admin.Email, note)
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, done{true})
}

type adminVerification struct {
	ID             string  `json:"id"`
	CustomerID     *string `json:"customerId"`
	VerificationID *string `json:"verificationId"`
	Program        string  `json:"programId"`
	Category       *string `json:"category"`
	Status         string  `json:"status"`
	Percent        *int64  `json:"discountPercent"`
	ExpiresAt      *string `json:"expiresAt"`
	CreatedAt      string  `json:"createdAt"`
	Email          *string `json:"email"`
}

var statusQuery = reqin.Shape(reqin.Field{Name: "status", Type: reqin.Optional(reqin.Enum("pending", "success", "failed", "revoked", "expired"))})

// Verifications is GET /v1/admin/sheerid/verifications: the newest 200.
func (s *Service) Verifications(w http.ResponseWriter, r *http.Request) error {
	q, err := reqin.Query(r, statusQuery)
	if err != nil {
		return reqin.AdminError(err)
	}
	_, st, err := s.staff(r, reading)
	if err != nil {
		return err
	}
	var out struct {
		Items []adminVerification `json:"items"`
	}
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		out.Items, err = collect(ctx, tx, func(scan func(...any) error) (v adminVerification, err error) {
			var expires *time.Time
			var created time.Time
			err = scan(&v.ID, &v.CustomerID, &v.VerificationID, &v.Program, &v.Category, &v.Status, &v.Percent, &expires, &created, &v.Email)
			v.ExpiresAt, v.CreatedAt = jsval.ISOOrNil(expires), jsval.ISO(created)
			return v, err
		}, `SELECT v.id::text, v.customer_id::text, v.verification_id, v.program_id, v.category, v.status, v.discount_percent, v.expires_at, v.created_at, c.email
			FROM sheerid_verification v LEFT JOIN customer c ON c.id = v.customer_id WHERE v.store_id = $1 AND ($2 = '' OR v.status = $2) ORDER BY v.created_at DESC LIMIT 200`, st.StoreID, q.Text("status"))
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

func customerExists(ctx context.Context, tx *tenancy.Tx, id string) error {
	_, ok, err := entries(ctx, tx, id)
	if err == nil && !ok {
		err = errCustomer()
	}
	return err
}

var revokeBody = reqin.Shape(reqin.Field{Name: "customerId", Type: reqin.String(reqin.UUID())}, reqin.Field{Name: "category", Type: reqin.String(reqin.Min(1), reqin.Max(64))})

// RevokeVerification is POST /v1/admin/sheerid/revoke.
func (s *Service) RevokeVerification(w http.ResponseWriter, r *http.Request) error {
	in, err := reqin.Body(r, revokeBody)
	if err != nil {
		return reqin.AdminError(err)
	}
	admin, st, err := s.staff(r, verifying)
	if err != nil {
		return err
	}
	var out struct {
		Revoked int64 `json:"revoked"`
	}
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		if err = customerExists(ctx, tx, in.Text("customerId")); err == nil {
			out.Revoked, err = revoke(ctx, tx, in.Text("customerId"), in.Text("category"), admin.Email)
		}
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

type verifiedEntry struct {
	Category   string   `json:"category"`
	Program    *string  `json:"programId"`
	Percent    *float64 `json:"discountPercent"`
	VerifiedAt *string  `json:"verifiedAt"`
	ExpiresAt  *string  `json:"expiresAt"`
	Source     string   `json:"source"`
}

type attemptOut struct {
	ID             string  `json:"id"`
	Category       *string `json:"category"`
	Status         string  `json:"status"`
	CreatedAt      string  `json:"createdAt"`
	ExpiresAt      *string `json:"expiresAt"`
	verificationID *string
}

type change struct {
	Action     string   `json:"action"`
	Actor      *string  `json:"actor"`
	At         string   `json:"at"`
	Categories []string `json:"categories"`
	Reason     *string  `json:"reason"`
}

func texts(v any) []string {
	out := []string{}
	list, _ := v.([]any)
	for _, x := range list {
		if s, ok := jsval.Text(x); ok {
			out = append(out, s)
		}
	}
	return out
}

func ptr(v any) *string {
	if s, ok := jsval.Text(v); ok {
		return &s
	}
	return nil
}

func adminCustomerID(r *http.Request) (string, error) {
	return reqin.Param(r, "id", reqin.String(reqin.UUID()))
}

// CustomerVerification is GET /v1/admin/customers/{id}/verification.
func (s *Service) CustomerVerification(w http.ResponseWriter, r *http.Request) error {
	id, err := adminCustomerID(r)
	if err != nil {
		return reqin.AdminError(err)
	}
	_, st, err := s.staff(r, reading)
	if err != nil {
		return err
	}
	out := struct {
		CustomerID string          `json:"customerId"`
		Active     []string        `json:"active"`
		Entries    []verifiedEntry `json:"entries"`
		Attempts   []attemptOut    `json:"attempts"`
		History    []change        `json:"history"`
		CanClear   bool            `json:"canClear"`
	}{CustomerID: id, Entries: []verifiedEntry{}, CanClear: auth.RequireWrite(st) == nil && auth.HasPermission(st, verificationPermission)}
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT coalesce(active_verifications, '{}') FROM customer WHERE store_id = $1 AND id = $2 LIMIT 1", st.StoreID, id).Scan(&out.Active); err != nil {
			if tenancy.NoRows(err) {
				return errCustomer()
			}
			return err
		}
		list, _, err := entries(ctx, tx, id)
		if err != nil {
			return err
		}
		if out.Attempts, err = collect(ctx, tx, func(scan func(...any) error) (a attemptOut, err error) {
			var created time.Time
			var expires *time.Time
			err = scan(&a.ID, &a.Category, &a.Status, &created, &expires, &a.verificationID)
			a.CreatedAt, a.ExpiresAt = jsval.ISO(created), jsval.ISOOrNil(expires)
			return a, err
		}, "SELECT id::text, category, status, created_at, expires_at, verification_id FROM sheerid_verification WHERE store_id = $1 AND customer_id = $2 ORDER BY created_at DESC LIMIT 20", st.StoreID, id); err != nil {
			return err
		}
		for _, e := range list {
			if _, ok := jsval.Text(jsval.Get(e, "category")); !ok {
				continue
			}
			v := verifiedEntry{Category: field(e, "category"), Program: ptr(jsval.Get(e, "programId")), VerifiedAt: ptr(jsval.Get(e, "verifiedAt")), ExpiresAt: ptr(jsval.Get(e, "expiresAt")), Source: "imported"}
			if n, ok := jsval.Get(e, "discountPercent").(float64); ok {
				v.Percent = &n
			}
			if own := field(e, "verificationId"); own != "" && slices.ContainsFunc(out.Attempts, func(a attemptOut) bool { return a.verificationID != nil && *a.verificationID == own }) {
				v.Source = "sheerid"
			}
			out.Entries = append(out.Entries, v)
		}
		out.History, err = collect(ctx, tx, func(scan func(...any) error) (c change, err error) {
			var at time.Time
			var raw json.RawMessage
			err = scan(&c.Action, &c.Actor, &at, &raw)
			data := jsval.Parse(raw)
			c.At, c.Reason, c.Categories = jsval.ISO(at), ptr(jsval.Get(data, "reason")), texts(jsval.Get(data, "categories"))
			if _, many := jsval.Get(data, "categories").([]any); !many {
				if one := ptr(jsval.Get(data, "category")); one != nil {
					c.Categories = []string{*one}
				}
			}
			return c, err
		}, `SELECT action, actor, at, data FROM audit_log WHERE store_id = $1 AND entity = 'customer' AND entity_id = $2 AND action IN ('verification_cleared', 'verification_revoked') ORDER BY at DESC LIMIT 20`, st.StoreID, id)
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

var clearBody = reqin.Shape(reqin.Field{Name: "category", Type: reqin.Optional(reqin.String(reqin.Min(1), reqin.Max(64)))}, reqin.Field{Name: "reason", Type: reqin.String(reqin.Trim(), reqin.Min(3), reqin.Max(500))})

type cleared struct {
	Cleared         []string `json:"cleared"`
	RowsRevoked     int      `json:"rowsRevoked"`
	ImportedRemoved int      `json:"importedRemoved"`
	Active          []string `json:"active"`
}

// ClearVerification is POST /v1/admin/customers/{id}/verification/clear: every category or one. An attempt still under way is
// left alone. Nothing to clear writes no audit row.
func (s *Service) ClearVerification(w http.ResponseWriter, r *http.Request) error {
	id, err := adminCustomerID(r)
	if err != nil {
		return reqin.AdminError(err)
	}
	in, err := reqin.Body(r, clearBody)
	if err != nil {
		return reqin.AdminError(err)
	}
	admin, st, err := s.staff(r, verifying)
	if err != nil {
		return err
	}
	var out cleared
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		out, err = clearVerification(ctx, tx, id, in.Text("category"), in.Text("reason"), admin.Email)
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

func clearVerification(ctx context.Context, tx *tenancy.Tx, id, category, reason, actor string) (out cleared, err error) {
	list, ok, err := entries(ctx, tx, id)
	if err != nil {
		return out, err
	}
	if !ok {
		return out, errCustomer()
	}
	type ended struct{ category, verificationID *string }
	rows, err := collect(ctx, tx, func(scan func(...any) error) (e ended, err error) { return e, scan(&e.category, &e.verificationID) },
		`UPDATE sheerid_verification SET status = 'revoked', updated_at = $4 WHERE store_id = $1 AND customer_id = $2 AND status = 'success' AND ($3 = '' OR category = $3) RETURNING category, verification_id`,
		tx.StoreID(), id, category, now())
	if err != nil {
		return out, err
	}
	out = cleared{Cleared: []string{}, RowsRevoked: len(rows)}
	add := func(c string) {
		if c != "" && !slices.Contains(out.Cleared, c) {
			out.Cleared = append(out.Cleared, c)
		}
	}
	mirrored := map[string]bool{}
	for _, e := range rows {
		if e.category != nil {
			add(*e.category)
		}
		if e.verificationID != nil {
			mirrored[*e.verificationID] = true
		}
	}
	var keep []any
	for _, e := range list {
		if category != "" && field(e, "category") != category {
			keep = append(keep, e)
			continue
		}
		add(field(e, "category"))
		if !mirrored[field(e, "verificationId")] {
			out.ImportedRemoved++
		}
	}
	removed := len(list) > len(keep)
	if removed {
		if err := setEntries(ctx, tx, id, keep); err != nil {
			return out, err
		}
	}
	if out.Active, err = recompute(ctx, tx, id); err != nil {
		return out, err
	}
	slices.Sort(out.Cleared)
	if len(rows) == 0 && !removed {
		return out, nil
	}
	return out, auditCustomer(ctx, tx, actor, id, "verification_cleared", map[string]any{"scope": cmp.Or(category, "all"), "categories": out.Cleared, "rowsRevoked": out.RowsRevoked, "importedRemoved": out.ImportedRemoved, "reason": reason})
}
