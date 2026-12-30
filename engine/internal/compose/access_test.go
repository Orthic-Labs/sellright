package compose_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/compose"
	"github.com/Orthic-Labs/sellright/engine/internal/releases"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// Who may use which admin route (#276): every route, asked by nine kinds of caller with a request that is valid, on the composed
// engine. testdata/access.txt is the answer that was reviewed; a change of it needs a reason. A letter means: not refused with 401 or 403.
// Nobody has one where the request itself has to prove something (a password, a passkey), and the staff have given their password a moment
// ago. To write the file again:
//
//	ACCESS_UPDATE=1 scripts/ci/test.sh 1 1 -run WhoMayUse ./internal/compose

const nobodysID = "7f3c9a52-1d2e-4b60-8f11-0123456789ab" // no row has it: what gets through finds nothing

type caller struct {
	letter, name, credential string
	headers                  map[string]string
}

type wanted struct {
	Ref        string            `json:"$ref"`
	Type       string            `json:"type"`
	Format     string            `json:"format"`
	Pattern    string            `json:"pattern"`
	Enum       []any             `json:"enum"`
	Properties map[string]wanted `json:"properties"`
	Required   []string          `json:"required"`
	Items      *wanted           `json:"items"`
	AnyOf      []wanted          `json:"anyOf"`
	AllOf      []wanted          `json:"allOf"`
	MinLength  int               `json:"minLength"`
	Minimum    *float64          `json:"minimum"`
}

// value makes something the description allows: what is required, and of an object that requires nothing its first field.
func (s wanted) value(name string) any {
	switch {
	case len(s.Enum) > 0:
		return s.Enum[0]
	case len(s.AnyOf) > 0:
		return s.AnyOf[0].value(name)
	case len(s.AllOf) > 0:
		return s.AllOf[0].value(name)
	}
	switch s.Type {
	case "string":
		return s.text(name)
	case "integer", "number":
		if s.Minimum != nil {
			return *s.Minimum
		}
		return 1
	case "boolean":
		return true
	case "array":
		if s.Items == nil {
			return []any{}
		}
		return []any{s.Items.value(name)}
	case "object":
		out := map[string]any{}
		names := s.Required
		if len(names) == 0 && len(s.Properties) > 0 {
			all := make([]string, 0, len(s.Properties))
			for k := range s.Properties {
				all = append(all, k)
			}
			slices.Sort(all)
			names = all[:1]
		}
		for _, k := range names {
			out[k] = s.Properties[k].value(k)
		}
		return out
	}
	return nil
}

func (s wanted) text(name string) string {
	switch s.Format {
	case "uuid":
		return nobodysID
	case "email":
		return "nobody@example.com"
	case "uri":
		return "https://nobody.example.com/x"
	case "date-time":
		return "2030-01-01T00:00:00Z"
	}
	if s.Pattern != "" {
		re, err := regexp.Compile(strings.TrimSuffix(s.Pattern, "/i"))
		for _, try := range []string{nobodysID, "US", "USD", "2030-01-01", "2030", "1.00", "nobody-1", "nobody", strings.Repeat("a1", 32), "/nobody.woff2", "/nobody"} {
			if err == nil && re.MatchString(try) {
				return try
			}
		}
	}
	return strings.Repeat("x", max(s.MinLength, 3))
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// What the description cannot say. Everything else is made from it.
var bodies = map[string]string{
	// The first field, afterSignInUrl, is for owners alone; the route is for managers too.
	"PATCH /v1/admin/settings/store":           `{"currency":"xxx"}`,
	"POST /v1/admin/orders/:code/edit/preview": `{"ops":[{"op":"remove_line","lineId":"` + nobodysID + `"}]}`,
	"POST /v1/admin/orders/:code/edit/commit":  `{"ops":[{"op":"remove_line","lineId":"` + nobodysID + `"}],"expectedGrandTotal":1,"idempotencyKey":"nobody-1"}`,
	"PUT /v1/admin/orders/:code/address":       `{"kind":"shipping","address":{"line1":"1 Nowhere St","city":"Reno","province":"NV","postalCode":"89501","country":"US"}}`,
	"POST /v1/admin/tax-zones":                 `{"name":"Nowhere","countries":["US"],"rate":0}`,
	"PATCH /v1/admin/tax-zones/:id":            `{"countries":["US"]}`,
	"POST /v1/admin/apps/releases":             `{"appKey":"nobody","version":"1.0.0","manifest":{}}`,
}

// These are for whoever is signed in, whatever their store: for them another store's owner is no stranger.
var ownAccount = []string{
	"GET /v1/admin/branding", "GET /v1/admin/capabilities", "GET /v1/admin/me", "POST /v1/admin/logout",
	"POST /v1/admin/password/forgot", "POST /v1/admin/password/reset", "POST /v1/admin/password/reset/check",
	"POST /v1/admin/handoff/authorize", "POST /v1/admin/handoff/token", "POST /v1/admin/staff/accept",
	"GET /v1/admin/2fa", "POST /v1/admin/2fa/setup", "POST /v1/admin/2fa/enable", "POST /v1/admin/2fa/disable", "POST /v1/admin/2fa/recovery-codes",
	"GET /v1/admin/passkeys", "POST /v1/admin/passkeys/login/options", "POST /v1/admin/passkeys/register/options", "POST /v1/admin/passkeys/register/verify",
	"POST /v1/admin/passkeys/review", "PATCH /v1/admin/passkeys/:id", "DELETE /v1/admin/passkeys/:id",
}

func TestWhoMayUseAdminRoutes(t *testing.T) {
	resolver := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("this test asks nobody outside")
	}}
	defer func() { net.DefaultResolver = resolver }()

	testdb.Reset(t)
	db := testdb.Owner(t)
	store, other := testdb.Store(t, db, "access", `{"published":true}`), testdb.Store(t, db, "elsewhere", "{}")
	must := func(q string) {
		t.Helper()
		if _, err := db.Exec(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	bearer := func(token string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + token, "X-Store-Slug": "access"}
	}
	callers := []caller{
		{"I", "an administrator of the installation who owns the store", "installer", bearer("synthetic-installer")},
		{"O", "owner", "owner", bearer("synthetic-owner")}, {"M", "manager", "manager", bearer("synthetic-manager")}, {"S", "staff", "staff", bearer("synthetic-staff")},
		{"R", "read-only staff", "read_only", bearer("synthetic-read_only")}, {"A", "an agent with a manager's role", "agent", bearer("sra_synthetic-agent")},
		{"E", "the owner of another store", "elsewhere", bearer("synthetic-elsewhere")}, {"P", "a release token", "", bearer("synthetic-release")},
		{"C", "the cache token", "", map[string]string{"X-Cache-Admin-Token": "synthetic-cache-token-0123456789", "X-Store-Slug": "access"}},
	}
	h := newApp(t, map[string]string{"CACHE_ADMIN_TOKEN": "synthetic-cache-token-0123456789"}, compose.Extensions{Releases: []releases.Policy{{
		Credential: &releases.Credential{SHA256: sha("synthetic-release"), StoreSlug: "access"},
		Validate:   func(_ context.Context, b releases.Body, _ releases.Publisher) (releases.Body, error) { return b, nil }}}}).Server.Handler()

	// Every request meets the same people: what an earlier one signed out, disabled or removed is back.
	seat := func(name, at, role, kind string) string {
		s := fmt.Sprintf(`INSERT INTO admin_user (id, email, kind) VALUES (md5('%[1]s')::uuid, '%[1]s@example.com', '%[2]s') ON CONFLICT (id) DO UPDATE SET email = excluded.email;
			INSERT INTO admin_user_store (admin_user_id, store_id, role) VALUES (md5('%[1]s')::uuid, '%[3]s', '%[4]s') ON CONFLICT (admin_user_id, store_id) DO UPDATE SET role = excluded.role, permissions = NULL;`, name, kind, at, role)
		if kind == "agent" {
			return s + fmt.Sprintf(`DELETE FROM admin_api_token WHERE admin_user_id = md5('%[1]s')::uuid;
				INSERT INTO admin_api_token (admin_user_id, store_id, name, token_hash) VALUES (md5('%[1]s')::uuid, '%[2]s', 'agent', '%[3]s');`, name, at, sha("sra_synthetic-"+name))
		}
		return s + fmt.Sprintf(`DELETE FROM session WHERE admin_user_id = md5('%[1]s')::uuid;
			INSERT INTO session (admin_user_id, token_hash, expires_at, step_up_at, step_up_epoch) SELECT id, '%[2]s', '2099-01-01', now(), security_epoch FROM admin_user WHERE id = md5('%[1]s')::uuid;`, name, sha("synthetic-"+name))
	}
	people := seat("installer", store, "owner", "human") + `UPDATE admin_user SET is_installation_admin = true WHERE id = md5('installer')::uuid;` + seat("owner", store, "owner", "human") + seat("manager", store, "manager", "human") + seat("staff", store, "staff", "human") + seat("read_only", store, "read_only", "human") +
		seat("agent", store, "manager", "agent") + seat("elsewhere", other, "owner", "human") + `UPDATE store SET config = '{"published":true}' WHERE slug = 'access';`

	var routes []struct{ Method, Path string }
	raw, err := os.ReadFile(filepath.Join("..", "server", "routes.json"))
	if err == nil {
		err = json.Unmarshal(raw, &routes)
	}
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if raw, err = os.ReadFile(filepath.Join("..", "server", "openapi.json")); err == nil {
		err = json.Unmarshal(raw, &doc)
	}
	if err != nil {
		t.Fatal(err)
	}
	colon := regexp.MustCompile(`:(\w+)`)
	var table []string
	for _, route := range routes {
		if !strings.HasPrefix(route.Path, "/v1/admin/") {
			continue
		}
		name := route.Method + " " + route.Path
		var op struct {
			Parameters []struct {
				Name, In string
				Required bool
				Schema   wanted
			}
			RequestBody struct {
				Content map[string]struct{ Schema wanted }
			}
		}
		if d := doc.Paths[colon.ReplaceAllString(route.Path, "{$1}")][strings.ToLower(route.Method)]; d != nil {
			if err := json.Unmarshal(d, &op); err != nil {
				t.Fatal(name, err)
			}
		}
		path := route.Path
		query := []string{}
		for _, p := range op.Parameters {
			v := fmt.Sprint(p.Schema.value(p.Name))
			if p.In == "path" {
				if p.Schema.Type == "string" && p.Schema.Format == "" && p.Schema.Enum == nil && p.Schema.Pattern == "" {
					v = nobodysID
				}
				path = strings.Replace(path, ":"+p.Name, v, 1)
			} else if p.In == "query" && p.Required {
				query = append(query, p.Name+"="+v)
			}
		}
		path = colon.ReplaceAllString(strings.Replace(path, "/currency-rates/"+nobodysID, "/currency-rates/EUR", 1), nobodysID)
		if len(query) > 0 {
			path += "?" + strings.Join(query, "&")
		}
		body := bodies[name]
		if c, ok := op.RequestBody.Content["application/json"]; ok && body == "" {
			b, err := json.Marshal(c.Schema.value(""))
			if err != nil {
				t.Fatal(name, err)
			}
			body = string(b)
		}
		letters, answers := "", []string{}
		for _, c := range callers {
			must(people)
			r := httptest.NewRequest(route.Method, "http://shop.invalid"+path, strings.NewReader(body))
			r.RemoteAddr = fmt.Sprintf("198.51.%d.%d:1", rand.IntN(250), rand.IntN(250)) // no caller spends another's attempts
			if body != "" {
				r.Header.Set("Content-Type", "application/json")
			}
			for k, v := range c.headers {
				r.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			answers = append(answers, fmt.Sprintf("%s %d %.120s", c.letter, w.Code, strings.TrimSpace(w.Body.String())))
			if w.Code == 401 || w.Code == 403 {
				letters += "-"
			} else {
				letters += c.letter
			}
		}
		// Bodies are checked before the caller is: a stranger who gets as far as that says nothing about who may.
		if stranger := letters[6]; stranger != '-' && !slices.Contains(ownAccount, name) {
			t.Errorf("%s: the owner of another store is not refused\n  sent %s %s\n  %s", name, path, body, strings.Join(answers, "\n  "))
		}
		table = append(table, letters+"  "+name)
	}
	got := strings.Join(table, "\n") + "\n"
	file := filepath.Join("testdata", "access.txt")
	if os.Getenv("ACCESS_UPDATE") != "" {
		if err := os.WriteFile(file, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		old := strings.Split(string(want), "\n")
		for _, line := range table {
			if !slices.Contains(old, line) {
				t.Errorf("now %s", line)
			}
		}
		t.Errorf("%s says otherwise", file)
	}
}
