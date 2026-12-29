package licensing

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/licensing/schema"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The admin routes check the request before they check who asks, as the other engine does. The server's middleware has
// refused callers without any credential by then.

func (s *Service) admin(r *http.Request) (*auth.AdminPrincipal, *auth.StoreAccess, error) {
	a, _, err := s.Auth.RequireAdmin(r)
	if err != nil {
		return nil, nil, err
	}
	st, err := auth.RequireStore(a, r)
	return a, st, err
}

func (s *Service) mayWrite(r *http.Request, permission string) (*auth.AdminPrincipal, *auth.StoreAccess, error) {
	a, st, err := s.admin(r)
	if err == nil {
		err = auth.RequireWrite(st)
	}
	if err == nil {
		err = auth.RequirePermission(st, permission)
	}
	return a, st, err
}

// queryText reads optional query parameters. One sent twice is not a text.
func queryText(r *http.Request, lo int64, names ...string) (map[string]string, error) {
	q, out := shopreq.ReadQuery(r), map[string]string{}
	var c schema.Checker
	for _, n := range names {
		switch v := q[n]; {
		case len(v) > 1:
			return nil, &httpx.Error{Status: http.StatusBadRequest, Code: "VALIDATION_ERROR", Message: "invalid request", Param: n}
		case len(v) == 1:
			c.Length(n, v[0], lo, schema.None)
			out[n] = v[0]
		}
	}
	return out, schema.Envelope(c.Err())
}

func list[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return v
}

type items[T any] struct {
	Items []T `json:"items"`
}

type releaseRow struct {
	ID          string  `json:"id"`
	App         string  `json:"appKey"`
	Version     string  `json:"version"`
	Channel     string  `json:"channel"`
	Platform    *string `json:"platform"`
	PublishedAt string  `json:"publishedAt"`
}

// ListReleases is GET /v1/admin/apps/releases.
func (s *Service) ListReleases(w http.ResponseWriter, r *http.Request) error {
	q, err := queryText(r, schema.None, "appKey", "channel")
	if err != nil {
		return err
	}
	_, st, err := s.admin(r)
	if err != nil {
		return err
	}
	var out []releaseRow
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id::text, app_key, version, channel, platform, published_at FROM app_release
			WHERE store_id = $1 AND ($2 = '' OR app_key = $2) AND ($3 = '' OR channel = $3) ORDER BY published_at DESC, id DESC LIMIT 100`, tx.StoreID(), q["appKey"], q["channel"])
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x releaseRow
			var at time.Time
			if err := rows.Scan(&x.ID, &x.App, &x.Version, &x.Channel, &x.Platform, &at); err != nil {
				return err
			}
			x.PublishedAt = jsval.ISO(at)
			out = append(out, x)
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, items[releaseRow]{list(out)})
}

// TokenInventory is GET /v1/admin/licenses/entitlement-inventory.
func (s *Service) TokenInventory(w http.ResponseWriter, r *http.Request) error {
	q, err := queryText(r, 1, "appKey")
	if err != nil {
		return err
	}
	_, st, err := s.admin(r)
	if err != nil {
		return err
	}
	out := struct {
		App *string `json:"appKey"`
		Inventory
	}{}
	if v, ok := q["appKey"]; ok {
		out.App = &v
	}
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		out.Inventory, err = TokenInventory(ctx, tx, q["appKey"])
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

// MintLicense is POST /v1/admin/licenses.
func (s *Service) MintLicense(w http.ResponseWriter, r *http.Request) error {
	raw, err := schema.Declared(r)
	if err != nil {
		return err
	}
	m := Mint{Seats: 1}
	var days, updates *int64
	var email *string
	var c schema.Checker
	o := c.Object(raw)
	m.App = o.Text("appKey", 1, schema.None, nil)
	if n := o.Positive("seats", false); n != nil {
		m.Seats = *n
	}
	days, updates, email = o.Positive("licenseDurationDays", true), o.Positive("updatesDurationDays", true), o.Optional("email", false, schema.None, schema.None, schema.Email)
	m.Key, m.Reason = text(o.Optional("licenseKey", false, 3, schema.None, nil)), o.TrimmedText("reason", 3, schema.None)
	m.Metadata = o.Record("metadata")
	if err := c.Err(); err != nil {
		return schema.Envelope(err)
	}
	a, st, err := s.mayWrite(r, "licenses")
	if err != nil {
		return err
	}
	if m.Metadata != nil {
		stored := string(m.Metadata)
		if m.Metadata, err = jsval.Canonical(&stored); err != nil { // numbers are stored as JavaScript writes them
			return err
		}
	}
	now := s.now()
	m.UpdatesUntil, m.ExpiresAt, m.IssuedBy = afterDays(now, updates), afterDays(now, days), a.Email
	var id, key string
	if err := s.DB.WithStore(context.WithoutCancel(r.Context()), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		if email != nil {
			var customer string
			err := tx.QueryRow(ctx, "SELECT id::text FROM customer WHERE store_id = $1 AND email = $2 LIMIT 1", tx.StoreID(), auth.NormalizeEmail(*email)).Scan(&customer)
			if err != nil && !tenancy.NoRows(err) {
				return err
			}
			if err == nil {
				m.CustomerID = &customer
			}
		}
		var err error
		if id, key, err = s.Mint(ctx, tx, m); err != nil {
			return err
		}
		return effects.Audit(ctx, tx, a.Email, "license", id, "mint", map[string]any{"appKey": m.App, "seats": m.Seats, "reason": m.Reason, "email": email})
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		ID           string  `json:"licenseId"`
		Key          string  `json:"licenseKey"`
		App          string  `json:"appKey"`
		Seats        int64   `json:"seats"` // as asked; an app with pooled devices stores 0
		UpdatesUntil *string `json:"updatesUntil"`
		ExpiresAt    *string `json:"expiresAt"`
	}{id, key, m.App, m.Seats, jsval.ISOOrNil(m.UpdatesUntil), jsval.ISOOrNil(m.ExpiresAt)})
}

func afterDays(now time.Time, days *int64) *time.Time {
	if days == nil {
		return nil
	}
	t := now.Add(time.Duration(*days) * 24 * time.Hour)
	return &t
}

type licenseRow struct {
	ID           string  `json:"id"`
	App          string  `json:"appKey"`
	KeyEnd       string  `json:"licenseKeyEnd"`
	Source       string  `json:"source"`
	Status       string  `json:"status"`
	Seats        int64   `json:"seats"`
	IssuedBy     *string `json:"issuedBy"`
	Reason       *string `json:"issueReason"`
	UpdatesUntil *string `json:"updatesUntil"`
	ExpiresAt    *string `json:"expiresAt"`
}

// ListLicenses is GET /v1/admin/licenses. Every member of the store may read it, so of a key, which activates the app for
// whoever holds it, it shows the last four characters: enough to find a licence, and of a short key nothing.
func (s *Service) ListLicenses(w http.ResponseWriter, r *http.Request) error {
	q, err := queryText(r, schema.None, "appKey")
	if err != nil {
		return err
	}
	_, st, err := s.admin(r)
	if err != nil {
		return err
	}
	var out []licenseRow
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id::text, app_key, CASE WHEN length(license_key) >= 12 THEN right(license_key, 4) ELSE '' END, source, status::text, seats, issued_by, issue_reason, updates_until, expires_at FROM license
			WHERE store_id = $1 AND ($2 = '' OR app_key = $2) ORDER BY created_at DESC, id LIMIT 200`, tx.StoreID(), q["appKey"])
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x licenseRow
			var updates, expires *time.Time
			if err := rows.Scan(&x.ID, &x.App, &x.KeyEnd, &x.Source, &x.Status, &x.Seats, &x.IssuedBy, &x.Reason, &updates, &expires); err != nil {
				return err
			}
			x.UpdatesUntil, x.ExpiresAt = jsval.ISOOrNil(updates), jsval.ISOOrNil(expires)
			out = append(out, x)
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, items[licenseRow]{list(out)})
}

// RevealLicenseKey is POST /v1/admin/licenses/{id}/key: the whole key, for somebody who may also issue one. Each time is on
// record, and an agent may not (auth's agent policy).
func (s *Service) RevealLicenseKey(w http.ResponseWriter, r *http.Request) error {
	id, err := licenseID(r)
	if err != nil {
		return err
	}
	a, st, err := s.mayWrite(r, "licenses")
	if err != nil {
		return err
	}
	var app, key string
	if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT app_key, license_key FROM license WHERE id = $1 AND store_id = $2", id, tx.StoreID()).Scan(&app, &key); err != nil {
			return err
		}
		return effects.Audit(ctx, tx, a.Email, "license", id, "reveal_key", map[string]any{"appKey": app})
	}); tenancy.NoRows(err) {
		return httpx.NewError(http.StatusNotFound, "NOT_FOUND", "license not found")
	} else if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		ID  string `json:"licenseId"`
		Key string `json:"licenseKey"`
	}{id, key})
}

const revocationPermission = "license_revocation"

func licenseID(r *http.Request) (string, error) {
	id := r.PathValue("id")
	if u, err := url.PathUnescape(id); err == nil && r.URL.RawPath != "" {
		id = u
	}
	var c schema.Checker
	c.Format("id", id, schema.UUID)
	return id, schema.Envelope(c.Err())
}

// RevokeLicense is POST /v1/admin/licenses/{id}/revoke. The other engine does not serve it or RestoreLicense by itself:
// a deployment that wants the switch mounts them.
func (s *Service) RevokeLicense(w http.ResponseWriter, r *http.Request) error {
	id, err := licenseID(r)
	if err != nil {
		return err
	}
	raw, err := schema.Declared(r)
	if err != nil {
		return err
	}
	var c schema.Checker
	reason := c.Object(raw).Optional("reason", true, 1, 500, nil)
	if err := c.Err(); err != nil {
		return schema.Envelope(err)
	}
	a, st, err := s.mayWrite(r, revocationPermission)
	if err != nil {
		return err
	}
	var out Change
	if err := s.DB.WithStore(context.WithoutCancel(r.Context()), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		out, err = s.Revoke(ctx, tx, id, a.Email, reason)
		return err
	}); err != nil {
		return err
	}
	if !out.Found {
		return httpx.NewError(http.StatusNotFound, "NOT_FOUND", "license not found")
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		ID      string `json:"id"`
		Status  string `json:"status"`
		Changed bool   `json:"changed"`
		Devices int    `json:"revokedActivations"`
	}{id, "revoked", out.Changed, out.Devices})
}

// RestoreLicense is POST /v1/admin/licenses/{id}/restore.
func (s *Service) RestoreLicense(w http.ResponseWriter, r *http.Request) error {
	id, err := licenseID(r)
	if err != nil {
		return err
	}
	a, st, err := s.mayWrite(r, revocationPermission)
	if err != nil {
		return err
	}
	var out Change
	if err := s.DB.WithStore(context.WithoutCancel(r.Context()), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		out, err = s.Restore(ctx, tx, id, a.Email, nil)
		return err
	}); err != nil {
		return err
	}
	switch {
	case !out.Found:
		return httpx.NewError(http.StatusNotFound, "NOT_FOUND", "license not found")
	case out.Expired:
		return httpx.NewError(http.StatusConflict, "LICENSE_EXPIRED", "license has expired and cannot be restored")
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		ID      string `json:"id"`
		Status  string `json:"status"`
		Changed bool   `json:"changed"`
	}{id, "active", out.Changed})
}

// RevocationFeed is GET /v1/pro/revocations for the one store a deployment names: the ids of its revoked licences, for
// edge workers. It is public, so storeID must never come from the request.
func (s *Service) RevocationFeed(storeID func(context.Context) (string, error)) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := storeID(r.Context())
		if err != nil {
			return err
		}
		ids := []string{}
		if err := s.DB.WithStore(r.Context(), id, func(ctx context.Context, tx *tenancy.Tx) error {
			var raw json.RawMessage
			if err := tx.QueryRow(ctx, "SELECT coalesce(json_agg(id::text ORDER BY id), '[]') FROM license WHERE store_id = $1 AND status = 'revoked'", tx.StoreID()).Scan(&raw); err != nil {
				return err
			}
			return json.Unmarshal(raw, &ids)
		}); err != nil {
			return err
		}
		w.Header().Set("Cache-Control", "public, max-age=60")
		return httpx.WriteJSON(w, http.StatusOK, struct {
			IDs       []string `json:"ids"`
			UpdatedAt string   `json:"updatedAt"`
		}{ids, jsval.ISO(s.now())})
	}
}
