package licensing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/licensing/schema"
	"github.com/Orthic-Labs/sellright/engine/internal/licensing/trialmail"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

func tooMany(wait int) error {
	return &httpx.Error{Status: http.StatusTooManyRequests, Code: "RATE_LIMITED", Message: waitText(wait), RetryAfter: time.Duration(wait) * time.Second}
}

func waitText(wait int) string { return fmt.Sprintf("too many attempts — try again in %ds", wait) }

func plainTooMany(w http.ResponseWriter, wait int) error {
	w.Header().Set("Retry-After", strconv.Itoa(wait))
	return refuse(w, http.StatusTooManyRequests, "rate_limited", waitText(wait))
}

// vetoed answers a provider's Veto. The transaction it came from is rolled back by then.
func vetoed(w http.ResponseWriter, err error) error {
	var v *Veto
	if errors.As(err, &v) {
		return refuse(w, v.Status, v.Code, v.Message)
	}
	return err
}

// merge adds a provider's fields. One that names an existing field replaces its value where it stands.
func merge(own jsval.Fields, extra []Field) jsval.Fields {
	for _, f := range extra {
		if i := slices.IndexFunc(own, func(o Field) bool { return o.Key == f.Key }); i >= 0 {
			own[i].Value = f.Value
		} else {
			own = append(own, f)
		}
	}
	return own
}

func header(r *http.Request, names ...string) string {
	for _, n := range names {
		if v, _ := auth.Header(r, n); v != "" {
			return v
		}
	}
	return ""
}

// bearer returns the token of an Authorization header. It differs from the session's in one way: it trims the token.
func bearer(r *http.Request) string {
	h, _ := auth.Header(r, "Authorization")
	return jsnum.Trim(auth.Bearer(h))
}

// appStore finds the store of an app: the one whose slug is the app key, or the configured shared store. The app key
// always comes from the request itself, never from the Host header, which anybody can write.
func (s *Service) appStore(ctx context.Context, app string) (*Store, error) {
	st, err := s.Stores.BySlug(ctx, app)
	var unknown *stores.RoutingError
	if errors.As(err, &unknown) && s.cfg.FallbackStore != "" {
		return s.Stores.BySlug(ctx, s.cfg.FallbackStore)
	}
	return st, err
}

type licenseTimes struct{ updates, expires *string }

func timesOf(l License) licenseTimes {
	return licenseTimes{jsval.ISOOrNil(l.UpdatesUntil), jsval.ISOOrNil(l.ExpiresAt)}
}

// ActivateForApp is POST /v1/apps/{appKey}/licenses/activate.
func (s *Service) ActivateForApp(w http.ResponseWriter, r *http.Request) error {
	app := shopreq.Param(r, "appKey")
	if app == "" {
		return shopreq.NoRoute(w)
	}
	raw, err := schema.Declared(r)
	if err != nil {
		return err
	}
	in := Activation{}
	body := json.RawMessage("{}")
	if raw != nil {
		var c schema.Checker
		o := c.Object(raw)
		in.Key, in.DeviceID, in.Label = o.Text("licenseKey", 1, schema.None, nil), o.Text("deviceId", 1, schema.None, nil), o.Optional("deviceLabel", false, schema.None, schema.None, nil)
		if err := c.Err(); err != nil {
			return schema.Answer(w, err)
		}
		body = raw
	}
	if in.Ext, err = s.extensions(ExtActivate, body); err != nil {
		return err
	}
	if err := s.preRoute(r, body, in.Ext); err != nil {
		return err
	}
	ctx, ip := context.WithoutCancel(r.Context()), s.ClientIP(r)
	if wait, err := s.takeIP(ctx, "activate", ip); err != nil {
		return err
	} else if wait > 0 {
		return tooMany(wait)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	if wait, err := s.take(ctx, actionBucket, actionWindow, actionLimit, ip, in.Key); err != nil {
		return err
	} else if wait > 0 {
		return tooMany(wait)
	}
	if raw == nil {
		return schema.ErrNoBody
	}
	var out Activated
	if err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		out, err = s.Activate(ctx, tx, app, in)
		return err
	}); err != nil {
		return err
	}
	switch out.Refusal {
	case "":
	case PlatformRejected:
		return httpx.NewError(http.StatusBadRequest, "REJECTED_PLATFORM", out.Reason)
	case Full:
		return httpx.NewError(http.StatusConflict, "SEAT_LIMIT_REACHED", "license seat limit reached")
	default:
		return httpx.NewError(http.StatusNotFound, "LICENSE_NOT_FOUND", "license not found")
	}
	t := timesOf(out.License)
	return httpx.WriteJSON(w, http.StatusOK, struct {
		Activated       bool    `json:"activated"`
		OK              bool    `json:"ok"`
		App             string  `json:"appKey"`
		Status          string  `json:"status"`
		LicenseID       string  `json:"licenseId"`
		ActivationToken string  `json:"activationToken"`
		UpdatesUntil    *string `json:"updatesUntil"`
		ExpiresAt       *string `json:"expiresAt"`
		Seats           int64   `json:"seats"`
	}{true, true, app, out.License.Status, out.License.ID, out.ActivationToken, t.updates, t.expires, out.License.Seats})
}

// ActivateLicense is POST /api/licenses/activate and /v1/licenses/activate.
func (s *Service) ActivateLicense(w http.ResponseWriter, r *http.Request) error {
	body, err := schema.Parsed(r)
	if err != nil {
		return err
	}
	var c schema.Checker
	o := c.Object(body)
	app := o.Text("app", 1, schema.None, nil)
	in := Activation{DeviceID: o.Text("deviceId", 1, schema.None, nil), Key: o.Text("licenseKey", 1, schema.None, nil)}
	if v := o.Optional("version", false, schema.None, schema.None, nil); v != nil && *v != "" {
		label := "app " + *v
		in.Label = &label
	}
	if err := c.Err(); err != nil {
		return schema.Envelope(err)
	}
	if in.Ext, err = s.extensions(ExtActivate, body); err != nil {
		return err
	}
	if err := s.preRoute(r, body, in.Ext); err != nil {
		return err
	}
	ctx, ip := context.WithoutCancel(r.Context()), s.ClientIP(r)
	wait, err := s.takeIP(ctx, "activate", ip)
	if err == nil && wait == 0 {
		wait, err = s.take(ctx, actionBucket, actionWindow, actionLimit, ip, in.Key)
	}
	if err != nil {
		return err
	}
	if wait > 0 {
		return plainTooMany(w, wait)
	}
	st, err := s.appStore(ctx, app)
	if err != nil {
		return err
	}
	var out Activated
	var extra []Field
	err = s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		if out, err = s.Activate(ctx, tx, app, in); err != nil || out.Refusal != "" || s.Rules.Provider.Activate == nil {
			return err
		}
		extra, err = s.Rules.Provider.Activate(ctx, tx, Grant{App: app, License: out.License, ActivationID: out.ActivationID, ActivationToken: out.ActivationToken, DeviceID: &in.DeviceID,
			Now: s.now(), Ext: in.Ext, Offered: ParseOffered(header(r, "X-Entitlement-Versions"))})
		return err
	})
	if err != nil {
		return vetoed(w, err)
	}
	switch out.Refusal {
	case "":
	case PlatformRejected:
		return refuse(w, http.StatusBadRequest, "rejected_platform", out.Reason)
	case Full:
		return refuse(w, http.StatusConflict, "seat_limit_reached", "License device limit reached")
	default:
		return refuse(w, http.StatusNotFound, "not_found", "License not found or inactive")
	}
	return httpx.WriteJSON(w, http.StatusOK, merge(jsval.Fields{{Key: "ok", Value: true}, {Key: "status", Value: out.License.Status}, {Key: "licenseId", Value: out.License.ID},
		{Key: "activationToken", Value: out.ActivationToken}, {Key: "updatesUntil", Value: timesOf(out.License).updates}, {Key: "message", Value: "Activated"}}, extra))
}

// RefreshLicense is POST /api/licenses/refresh and /v1/licenses/refresh. An app calls it on start and now and then. A
// licence that is over is answered 200 with ok false: only that makes the app drop its rights, so an error of ours must
// never look like it.
func (s *Service) RefreshLicense(w http.ResponseWriter, r *http.Request) error {
	body, err := schema.Parsed(r)
	if err != nil {
		return err
	}
	var c schema.Checker
	o := c.Object(body)
	app, token := o.Text("app", 1, schema.None, nil), o.Text("activationToken", 1, schema.None, nil)
	device := text(o.Optional("deviceId", false, 1, schema.None, nil))
	if err := c.Err(); err != nil {
		return schema.Envelope(err)
	}
	ext, err := s.extensions(ExtRefresh, body)
	if err != nil {
		return err
	}
	ctx := context.WithoutCancel(r.Context())
	if wait, err := s.take(ctx, actionBucket, actionWindow, actionLimit, s.ClientIP(r), token); err != nil {
		return err
	} else if wait > 0 {
		return plainTooMany(w, wait)
	}
	st, err := s.appStore(ctx, app)
	if err != nil {
		return err
	}
	var g *Grant
	var extra []Field
	err = s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		if g, err = s.ByToken(ctx, tx, PathRefresh, app, token, device, ext); err != nil || g == nil || s.Rules.Provider.Refresh == nil {
			return err
		}
		g.Offered = ParseOffered(header(r, "X-Entitlement-Versions"))
		extra, err = s.Rules.Provider.Refresh(ctx, tx, *g)
		return err
	})
	if err != nil {
		return vetoed(w, err)
	}
	if g == nil {
		return refuse(w, http.StatusOK, "invalid", "License is no longer active")
	}
	t := timesOf(g.License)
	return httpx.WriteJSON(w, http.StatusOK, merge(jsval.Fields{{Key: "ok", Value: true}, {Key: "status", Value: g.License.Status}, {Key: "licenseId", Value: g.License.ID},
		{Key: "updatesUntil", Value: t.updates}, {Key: "expiresAt", Value: t.expires}}, extra))
}

// DeactivateLicense is POST /api/licenses/deactivate and /v1/licenses/deactivate.
func (s *Service) DeactivateLicense(w http.ResponseWriter, r *http.Request) error {
	body, err := schema.Parsed(r)
	if err != nil {
		return err
	}
	var c schema.Checker
	o := c.Object(body)
	app, token := o.Text("app", 1, schema.None, nil), o.Text("activationToken", 1, schema.None, nil)
	if err := c.Err(); err != nil {
		return schema.Envelope(err)
	}
	ctx := context.WithoutCancel(r.Context())
	if wait, err := s.take(ctx, actionBucket, actionWindow, actionLimit, s.ClientIP(r), token); err != nil {
		return err
	} else if wait > 0 {
		return plainTooMany(w, wait)
	}
	st, err := s.appStore(ctx, app)
	if err != nil {
		return err
	}
	var extra []Field
	err = s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		if hook := s.Rules.Provider.Deactivate; hook != nil {
			if extra, err = hook(ctx, tx, app, token); err != nil {
				return err
			}
		}
		return Deactivate(ctx, tx, app, token)
	})
	if err != nil {
		return vetoed(w, err)
	}
	return httpx.WriteJSON(w, http.StatusOK, merge(jsval.Fields{{Key: "ok", Value: true}}, extra))
}

const trialSeats = 2

type trialKey struct {
	key     string
	days    float64
	expired bool
	extra   []Field
}

// StartTrial is POST /api/licenses/trial and /v1/licenses/trial. It mails a trial key and never answers with it, so an
// address nobody reads gets no trial. The same address always gets the same key back.
func (s *Service) StartTrial(w http.ResponseWriter, r *http.Request) error {
	body, err := schema.Parsed(r)
	if err != nil {
		return err
	}
	var c schema.Checker
	o := c.Object(body)
	app, email := o.Text("app", 1, schema.None, nil), jsnum.Lower(jsnum.Trim(o.Text("email", schema.None, schema.None, schema.Email)))
	challenge := text(o.Optional("turnstileToken", false, schema.None, schema.None, nil))
	if err := c.Err(); err != nil {
		return schema.Envelope(err)
	}
	ext, err := s.extensions(ExtTrial, body)
	if err != nil {
		return err
	}
	ctx, ip := context.WithoutCancel(r.Context()), s.ClientIP(r)
	if wait, err := s.take(ctx, trialBucket, trialWindow, trialLimit, ip, email); err != nil {
		return err
	} else if wait > 0 {
		return plainTooMany(w, wait)
	}
	st, err := s.appStore(ctx, app)
	if err != nil {
		return err
	}
	if !s.Turnstile.Verify(ctx, st.Config, challenge, ip) {
		return refuse(w, http.StatusForbidden, "verification_failed", "security verification failed — please try again")
	}
	var t trialKey
	err = s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		t, err = s.trialFor(ctx, tx, TrialRequest{StoreID: st.ID, App: app, Email: email, Ext: ext, Now: s.now()})
		return err
	})
	if err != nil {
		return vetoed(w, err)
	}
	if t.expired {
		return refuse(w, http.StatusConflict, "trial_used", "This email has already used its free trial.")
	}
	if err := s.SendTrial(ctx, st.ID, trialmail.Render(s.Mail, st.Name, app, email, t.key, t.days)); err != nil {
		s.Log.Error("trial key mail failed", "err", err, "storeId", st.ID) // asking again sends the same key
	}
	return httpx.WriteJSON(w, http.StatusOK, merge(jsval.Fields{{Key: "ok", Value: true}, {Key: "status", Value: "sent"},
		{Key: "message", Value: "Check your email for your " + jsval.Number(t.days) + "-day Pro key."}}, t.extra))
}

func (s *Service) trialFor(ctx context.Context, tx *tenancy.Tx, q TrialRequest) (out trialKey, err error) {
	const find = "SELECT id::text FROM customer WHERE store_id = $1 AND email = $2 LIMIT 1"
	var customer string
	err = tx.QueryRow(ctx, find, tx.StoreID(), q.Email).Scan(&customer)
	if tenancy.NoRows(err) {
		err = tx.QueryRow(ctx, "INSERT INTO customer (store_id, email) VALUES ($1, $2) ON CONFLICT (store_id, email) DO NOTHING RETURNING id::text", tx.StoreID(), q.Email).Scan(&customer)
	}
	if tenancy.NoRows(err) { // another request created it meanwhile
		err = tx.QueryRow(ctx, find, tx.StoreID(), q.Email).Scan(&customer)
	}
	if err != nil {
		return out, err
	}
	// As in the other engine this looks at one licence made by hand, whichever the database returns first. A customer who
	// also has another such licence for the app can therefore get a second trial.
	var expires *time.Time
	var metadata json.RawMessage
	err = tx.QueryRow(ctx, "SELECT license_key, expires_at, metadata FROM license WHERE store_id = $1 AND customer_id = $2 AND app_key = $3 AND source = 'admin' LIMIT 1", tx.StoreID(), customer, q.App).
		Scan(&out.key, &expires, &metadata)
	if err != nil && !tenancy.NoRows(err) {
		return out, err
	}
	hook := s.Rules.Provider.Trial
	grant := TrialGrant{App: q.App, Email: q.Email, CustomerID: customer}
	if err == nil && metadataText(metadata, "kind") == "trial" {
		if expires != nil && !expires.Truncate(time.Millisecond).After(q.Now) {
			return trialKey{expired: true}, nil
		}
		q.Resend, q.Prior = true, metadata
		out.days = s.Rules.trial(q).Days
	} else {
		term := s.Rules.trial(q)
		m := map[string]any{"tier": "pro", "kind": "trial"}
		for k, v := range term.Metadata {
			m[k] = v
		}
		b, err := json.Marshal(m)
		if err != nil {
			return out, err
		}
		ends := q.Now.Add(time.Duration(term.Days * float64(daySeconds) * float64(time.Second))).Truncate(time.Millisecond)
		out.days = term.Days
		if _, out.key, err = s.Mint(ctx, tx, Mint{App: q.App, Seats: trialSeats, UpdatesUntil: &ends, ExpiresAt: &ends, CustomerID: &customer, Metadata: b,
			IssuedBy: "trial-self-serve", Reason: jsval.Number(term.Days) + "-day self-serve Pro trial"}); err != nil {
			return out, err
		}
	}
	if hook != nil {
		grant.LicenseKey, grant.Resend = out.key, q.Resend
		out.extra, err = hook(ctx, tx, grant)
		return out, err
	}
	return out, nil
}

type release struct{ version, manifest string }

// latest is the newest release of a channel. A platform also matches releases for every platform; "" matches all.
func latest(ctx context.Context, tx *tenancy.Tx, app, channel, platform string) (*release, error) {
	var out release
	err := tx.QueryRow(ctx, `SELECT version, manifest::text FROM app_release WHERE store_id = $1 AND app_key = $2 AND channel = $3 AND ($4 = '' OR platform = $4 OR platform IS NULL)
		ORDER BY published_at DESC LIMIT 1`, tx.StoreID(), app, channel, platform).Scan(&out.version, &out.manifest)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	return &out, err
}

// LatestRelease is GET /releases/latest.json, the update feed of an activated app.
func (s *Service) LatestRelease(w http.ResponseWriter, r *http.Request) error {
	type answer struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}
	token := bearer(r)
	if token == "" {
		token = header(r, s.cfg.LicenseHeader)
	}
	if token == "" {
		return httpx.WriteJSON(w, http.StatusUnauthorized, answer{false, "Missing activation token"})
	}
	app := header(r, s.cfg.AppKeyHeaders...)
	if app == "" {
		return httpx.WriteJSON(w, http.StatusBadRequest, answer{false, "Missing app identifier"})
	}
	st, err := s.appStore(r.Context(), app)
	if err != nil {
		return err
	}
	q := shopreq.ReadQuery(r)
	channel := "stable"
	if len(q["channel"]) > 0 {
		channel = q.First("channel")
	}
	var g *Grant
	var found *release
	eligible := false
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		if g, err = s.ByToken(ctx, tx, PathUpdateFeed, app, token, header(r, s.cfg.DeviceHeader), nil); err != nil || g == nil {
			return err
		}
		if eligible = g.License.updatable(s.now()); eligible {
			found, err = latest(ctx, tx, app, channel, q.First("platform"))
		}
		return err
	}); err != nil {
		return err
	}
	switch {
	case g == nil:
		return httpx.WriteJSON(w, http.StatusUnauthorized, answer{false, "Invalid activation token"})
	case !eligible:
		return httpx.WriteJSON(w, http.StatusForbidden, answer{false, "Updates expired"})
	case found == nil:
		return httpx.WriteJSON(w, http.StatusNotFound, answer{false, "No release available"})
	}
	manifest, err := jsval.Canonical(&found.manifest)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, manifest)
}

func byKey(ctx context.Context, tx *tenancy.Tx, app, key string) (*License, error) {
	var l License
	err := tx.QueryRow(ctx, "SELECT "+licenseColumns+" FROM license l WHERE l.store_id = $1 AND l.license_key = $2 AND l.app_key = $3 LIMIT 1", tx.StoreID(), key, app).Scan(l.targets()...)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	l.trim()
	return &l, err
}

var errNoKey = httpx.NewError(http.StatusUnauthorized, "LICENSE_KEY_MISSING", "Missing license key — provide Authorization: Bearer <licenseKey>")

// LatestUpdate is GET /v1/apps/{appKey}/updates/latest.
func (s *Service) LatestUpdate(w http.ResponseWriter, r *http.Request) error {
	app := shopreq.Param(r, "appKey")
	if app == "" {
		return shopreq.NoRoute(w)
	}
	q := shopreq.ReadQuery(r)
	var c shopreq.Checker
	channel := "stable"
	if v := c.OptionalText(q, "channel", shopreq.NoLimit, shopreq.NoLimit); v != nil {
		channel = *v
	}
	platform := text(c.OptionalText(q, "platform", shopreq.NoLimit, shopreq.NoLimit))
	if err := c.Err(); err != nil {
		return shopreq.Answer(w, err)
	}
	if wait, err := s.takeIP(r.Context(), "updates", s.ClientIP(r)); err != nil {
		return err
	} else if wait > 0 {
		return tooMany(wait)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	key := bearer(r)
	if key == "" {
		return errNoKey
	}
	var l *License
	var found *release
	eligible := false
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		if l, err = byKey(ctx, tx, app, key); err != nil || l == nil {
			return err
		}
		if eligible = l.updatable(s.now()); eligible {
			found, err = latest(ctx, tx, app, channel, platform)
		}
		return err
	}); err != nil {
		return err
	}
	type no struct {
		Eligible bool   `json:"eligible"`
		Reason   string `json:"reason"`
	}
	switch {
	case l == nil:
		return httpx.NewError(http.StatusNotFound, "LICENSE_NOT_FOUND", "license not found")
	case !eligible:
		return httpx.WriteJSON(w, http.StatusOK, no{false, "updates_expired"})
	case found == nil:
		return httpx.WriteJSON(w, http.StatusOK, no{false, "no_release"})
	}
	manifest, err := jsval.Canonical(&found.manifest)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		Eligible bool            `json:"eligible"`
		Version  string          `json:"version"`
		Manifest json.RawMessage `json:"manifest"`
	}{true, found.version, manifest})
}

type artifact struct {
	Key       string  `json:"artifactKey"`
	URL       string  `json:"url"`
	SHA256    *string `json:"sha256"`
	Size      *int64  `json:"sizeBytes"`
	releaseID string
}

// Download is GET /v1/apps/{appKey}/downloads/{artifactKey}. It checks the licence and answers with a link that works for
// a few minutes.
func (s *Service) Download(w http.ResponseWriter, r *http.Request) error {
	app, name := shopreq.Param(r, "appKey"), shopreq.Param(r, "artifactKey")
	if app == "" || name == "" {
		return shopreq.NoRoute(w)
	}
	if wait, err := s.takeIP(r.Context(), "downloads", s.ClientIP(r)); err != nil {
		return err
	} else if wait > 0 {
		return tooMany(wait)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	key := bearer(r)
	if key == "" {
		return errNoKey
	}
	missing := httpx.NewError(http.StatusNotFound, "DOWNLOAD_NOT_FOUND", "download not found")
	var out artifact
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		l, err := byKey(ctx, tx, app, key)
		if err != nil {
			return err
		}
		if l == nil {
			return missing
		}
		if !l.downloadable(s.now()) {
			return httpx.NewError(http.StatusForbidden, "LICENSE_NOT_ACTIVE", "license is not active")
		}
		rows, err := tx.Query(ctx, `SELECT d.artifact_key, d.sha256, d.size_bytes, r.id::text, r.published_at FROM download_artifact d JOIN app_release r ON r.id = d.app_release_id
			WHERE d.store_id = $1 AND d.artifact_key = $2 AND r.app_key = $3 ORDER BY r.published_at DESC LIMIT 50`, tx.StoreID(), name, app)
		if err != nil {
			return err
		}
		defer rows.Close()
		any := false
		for rows.Next() {
			var a artifact
			var published time.Time
			if err := rows.Scan(&a.Key, &a.SHA256, &a.Size, &a.releaseID, &published); err != nil {
				return err
			}
			any = true
			if l.covers(published) {
				out = a
				return nil
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if !any {
			return missing
		}
		return httpx.NewError(http.StatusForbidden, "LICENSE_NOT_ACTIVE", "license update window has ended for this release")
	})
	if err != nil {
		return err
	}
	if s.cfg.DownloadSecret == "" { // never hand out an address that is not signed
		return httpx.NewError(http.StatusServiceUnavailable, "DOWNLOADS_NOT_CONFIGURED", "downloads are not configured for this store")
	}
	out.URL = signedLink(s.cfg.DownloadSecret, st.ID, out.Key, out.releaseID, s.now())
	w.Header().Set("Cache-Control", "no-store")
	return httpx.WriteJSON(w, http.StatusOK, out)
}

var (
	anyUUID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	webLink = regexp.MustCompile(`(?i)^https?://`)
)

// File is GET /v1/dl/{artifactKey}: it serves a file to whoever holds a valid link.
func (s *Service) File(w http.ResponseWriter, r *http.Request) error {
	name, q := shopreq.Param(r, "artifactKey"), shopreq.ReadQuery(r)
	store, rel := q.First("store"), q.First("rel")
	expires, ok := jsnum.Number(q.First("exp"))
	if name == "" {
		return shopreq.NoRoute(w)
	}
	if len(q["exp"]) == 0 || !ok || !anyUUID.MatchString(store) || rel != "" && !anyUUID.MatchString(rel) ||
		!linkValid(s.cfg.DownloadSecret, store, name, rel, expires, q.First("sig"), s.now()) {
		return httpx.NewError(http.StatusForbidden, "DOWNLOAD_LINK_INVALID", "invalid or expired download link")
	}
	// The store and release are part of the signature, so they can be trusted. A link from before releases were part of it
	// is honoured only while a single release has this artifact: otherwise it could serve one nobody checked.
	var paths []string
	if err := s.DB.WithStore(r.Context(), store, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, "SELECT path FROM download_artifact WHERE store_id = $1 AND artifact_key = $2 AND ($3 = '' OR app_release_id = nullif($3, '')::uuid) LIMIT 2", store, name, rel)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				return err
			}
			paths = append(paths, p)
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	missing := httpx.NewError(http.StatusNotFound, "DOWNLOAD_NOT_FOUND", "not found")
	if len(paths) != 1 {
		return missing
	}
	w.Header().Set("Cache-Control", "no-store")
	if webLink.MatchString(paths[0]) {
		if !redirectAllowed(paths[0], s.cfg.RedirectHosts) {
			s.Log.Error("rejected a download redirect to a host that is not allowed", "storeId", store)
			return httpx.NewError(http.StatusBadGateway, "DOWNLOAD_UNAVAILABLE", "download is not available")
		}
		w.Header().Set("Location", paths[0])
		w.WriteHeader(http.StatusFound)
		return nil
	}
	return s.serve(w, name, paths[0], missing)
}

// serve streams a file from the private directory. A stored path that leads out of it is not found.
func (s *Service) serve(w http.ResponseWriter, name, stored string, missing error) error {
	base, err := filepath.Abs(s.cfg.DownloadDir)
	if err != nil {
		return err
	}
	path := filepath.Clean(stored)
	if !filepath.IsAbs(stored) {
		path = filepath.Join(base, stored)
	}
	if !strings.HasPrefix(path, base+string(filepath.Separator)) {
		return missing
	}
	f, err := os.Open(path)
	if err != nil {
		return missing
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return missing
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	h.Set("Content-Disposition", `attachment; filename="`+safeName(name)+`"`)
	w.WriteHeader(http.StatusOK)
	if _, err := io.CopyN(w, f, info.Size()); err != nil {
		panic(http.ErrAbortHandler) // the headers are out: cut the connection, or the client keeps half a file
	}
	return nil
}

func safeName(s string) string {
	var b strings.Builder
	for _, c := range s {
		switch {
		case c < utf8.RuneSelf && (c == '_' || c == '.' || c == '-' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'):
			b.WriteRune(c)
		case c > 0xFFFF: // two units in JavaScript
			b.WriteString("__")
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}
