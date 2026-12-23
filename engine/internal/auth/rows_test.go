package auth

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

const dumpSQL = `SELECT jsonb_build_object(
  'session', (SELECT jsonb_agg(to_jsonb(s) ORDER BY s.token_hash) FROM session s WHERE s.admin_user_id = ANY($1::uuid[]) OR s.customer_id = ANY($1::uuid[])),
  'admin', (SELECT jsonb_agg(to_jsonb(a) ORDER BY a.id) FROM admin_user a WHERE a.id = ANY($1::uuid[])),
  'token', (SELECT jsonb_agg(to_jsonb(t) ORDER BY t.id) FROM admin_api_token t WHERE t.admin_user_id = ANY($1::uuid[])))`

type seedRow [2]json.RawMessage

// ownerExec hides the driver type, which only tenancy and testdb may name.
func ownerExec(t *testing.T) func(sql string, args ...any) error {
	c := testdb.Owner(t)
	return func(sql string, args ...any) error { _, err := c.Exec(t.Context(), sql, args...); return err }
}

func insertRow(t *testing.T, exec func(string, ...any) error, table string, row map[string]any) {
	t.Helper()
	var cols []string
	for k := range row {
		cols = append(cols, `"`+k+`"`)
	}
	b, _ := json.Marshal(row)
	list := strings.Join(cols, ",")
	if err := exec(`INSERT INTO "`+table+`" (`+list+`) SELECT `+list+` FROM jsonb_populate_record(NULL::"`+table+`", $1::jsonb)`, string(b)); err != nil {
		t.Fatalf("%s: %v", table, err)
	}
}

func isoTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z")
}

func principalJSON(p *AdminPrincipal) any {
	if p == nil {
		return nil
	}
	auth := "session"
	if p.APIToken {
		auth = "api_token"
	}
	out := m{"id": p.ID, "email": p.Email, "kind": p.Kind, "auth": auth, "apiTokenId": p.APITokenID, "isInstallationAdmin": p.IsInstallationAdmin,
		"stepUpAt": isoTime(p.StepUpAt), "stepUpEpoch": p.StepUpEpoch, "securityEpoch": p.SecurityEpoch}
	stores := []m{}
	for _, s := range p.Stores {
		st := m{"storeId": s.StoreID, "slug": s.Slug, "name": s.Name, "currency": s.Currency, "taxRate": s.TaxRate, "shippingTaxable": s.ShippingTaxable, "role": s.Role, "permissions": s.Permissions}
		if !p.APIToken {
			st["requireTotp"] = s.RequireTOTP
		}
		stores = append(stores, st)
	}
	slices.SortFunc(stores, func(a, b m) int { return strings.Compare(a["slug"].(string), b["slug"].(string)) })
	out["stores"] = stores
	if !p.APIToken {
		out["sessionId"], out["handoffClientId"] = p.SessionID, p.HandoffClientID
		if p.SessionCreatedAt != nil {
			out["sessionCreatedAt"] = isoTime(p.SessionCreatedAt)
		}
	}
	if p.Kind == KindHuman {
		out["totpEnabled"], out["passkeyEnabled"], out["passkeyReviewRequired"], out["totpRequired"] = p.TOTPEnabled, p.PasskeyEnabled, p.PasskeyReviewRequired, p.TOTPRequired
	}
	return out
}

func customerJSON(c *Customer) any {
	if c == nil {
		return nil
	}
	return m{"id": c.ID, "email": c.Email, "title": c.Title, "firstName": c.FirstName, "lastName": c.LastName, "phone": c.Phone, "emailVerified": c.EmailVerified,
		"activeVerifications": c.ActiveVerifications, "passwordHash": c.PasswordHash, "isMigrated": c.IsMigrated}
}

type rowArgs struct {
	Scope, Use, Mode, Cust, ID, Hash string
	Second                           bool
	Rehash                           *string
	Epoch                            *int
	Captured                         *struct {
		Epoch       int
		TOTPVersion *string
		Receipt     *struct {
			ID     string
			UsedAt int64
		}
		StepUpAt    *int64
		StepUpEpoch *int
	}
}

func (a rowArgs) snapshot() *CredentialSnapshot {
	if a.Captured == nil {
		return nil
	}
	s := &CredentialSnapshot{Epoch: a.Captured.Epoch, TOTPVersion: a.Captured.TOTPVersion}
	if r := a.Captured.Receipt; r != nil {
		s.Receipt = &RecoveryReceipt{ID: r.ID, UsedAt: time.UnixMilli(r.UsedAt)}
	}
	return s
}

func runRow(ctx context.Context, s *Service, op string, a rowArgs) (out any, err error) {
	store := func(id string, fn func(context.Context, *tenancy.Tx) error) error { return s.db.WithStore(ctx, id, fn) }
	switch op {
	case "resolveCustomer":
		var c *Customer
		mode := map[string]Renewal{"window": RenewInWindow, "force": RenewForce, "never": RenewNever}[a.Mode]
		err = store(a.Scope, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			c, err = s.ResolveCustomer(ctx, tx, a.Use, mode)
			return err
		})
		return customerJSON(c), err
	case "resolveLegacy":
		var c *Customer
		var at time.Time
		err = store(a.Scope, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			c, at, err = s.ResolveLegacySession(ctx, tx, a.Use)
			return err
		})
		if c == nil {
			return nil, err
		}
		return m{"customer": customerJSON(c), "expiresAt": isoTime(&at)}, err
	case "createSession":
		var tok string
		err = store(a.Scope, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			tok, err = s.CreateSession(ctx, tx, a.Cust, nil)
			return err
		})
		return len(tok), err
	case "deleteSession":
		return nil, store(a.Scope, func(ctx context.Context, tx *tenancy.Tx) error { return s.DeleteSession(ctx, tx, a.Use) })
	case "resolveAdmin", "resolveAgent":
		p, err := s.ResolveAdminToken(ctx, a.Use)
		return principalJSON(p), err
	case "signIn":
		in := SignIn{AdminID: a.ID, VerifiedHash: a.Hash, SecondFactorVerified: a.Second, Captured: a.snapshot()}
		if a.Rehash != nil && in.Captured != nil {
			in.RehashTo = *a.Rehash
		}
		tok, err := s.CreateAdminSessionIfCredential(ctx, in)
		return tok != "", err
	case "changePassword":
		var c *AdmittedStepUp
		if a.Captured != nil {
			c = &AdmittedStepUp{CredentialSnapshot: *a.snapshot(), StepUpEpoch: a.Captured.StepUpEpoch}
			if a.Captured.StepUpAt != nil {
				at := time.UnixMilli(*a.Captured.StepUpAt)
				c.StepUpAt = &at
			}
		}
		n, ok, err := s.ChangeAdminPassword(ctx, a.ID, a.Hash, "$new", a.Use, c)
		if !ok {
			return nil, err
		}
		return n, err
	case "stepUp":
		return s.MarkStepUpVerifiedIfCurrent(ctx, a.ID, a.Use, &a.Hash, *a.snapshot())
	case "revokeOthers":
		return s.RevokeOtherAdminSessions(ctx, a.ID, a.Use)
	case "rehash":
		return s.RehashAdminPasswordIfUnchanged(ctx, a.ID, a.Hash, "$new")
	case "markStepUp":
		return nil, s.MarkStepUpVerified(ctx, a.Use, a.Epoch)
	case "createAdmin":
		tok, err := s.CreateAdminSession(ctx, a.ID)
		return len(tok), err
	case "deleteAdmin":
		return nil, s.DeleteAdminSession(ctx, a.Use)
	case "revokeAgent":
		var n int
		var at *time.Time
		err = store(a.Scope, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			n, at, err = s.RevokeAgentTokens(ctx, tx, a.ID)
			return err
		})
		return m{"revoked": n, "expiresAt": isoTime(at)}, err
	}
	panic("unknown op " + op)
}

// The same rows go in, the same result and the same rows must come out as in the TypeScript engine: expiry, renewal,
// legacy expiry, idle timeout, revocation, epochs, agent bindings.
func TestSessionRowsMatchTypeScript(t *testing.T) {
	db, owner, exec := testdb.Open(t, "2"), testdb.Owner(t), ownerExec(t)
	sc := bufio.NewScanner(corpusFile(t, "rows.jsonl"))
	sc.Buffer(nil, 1<<24)
	n, bad := map[string]int{}, 0
	for sc.Scan() {
		var r struct {
			Op    string
			Env   map[string]string
			Args  rowArgs
			Raw   []seedRow `json:"rows"`
			IDs   []string
			Out   json.RawMessage
			After json.RawMessage
		}
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		if _, err := owner.Exec(t.Context(), "UPDATE admin_user SET is_installation_admin = false WHERE is_installation_admin"); err != nil {
			t.Fatal(err)
		}
		known := map[any]bool{}
		for _, raw := range r.Raw {
			var table string
			var row map[string]any
			if json.Unmarshal(raw[0], &table) != nil || json.Unmarshal(raw[1], &row) != nil {
				t.Fatal("bad seed row")
			}
			known[row["id"]] = true
			insertRow(t, exec, table, row)
		}
		s := New(envConfig(t, r.Env), db, slog.New(slog.NewTextHandler(io.Discard, nil)))
		s.now = func() time.Time { return time.UnixMilli(1766318400123).Add(400 * time.Microsecond) } // Go clocks carry more digits
		got, err := runRow(t.Context(), s, r.Op, r.Args)
		if err != nil {
			t.Fatalf("%s: %v", r.Op, err)
		}
		n[r.Op]++
		var after json.RawMessage
		if err := owner.QueryRow(t.Context(), dumpSQL, r.IDs).Scan(&after); err != nil {
			t.Fatal(err)
		}
		var gotAfter, wantAfter map[string][]map[string]any
		_ = json.Unmarshal(after, &gotAfter)
		_ = json.Unmarshal(r.After, &wantAfter)
		for _, rows := range gotAfter {
			for _, row := range rows {
				if !known[row["id"]] {
					row["id"], row["token_hash"], row["created_at"] = "new", "new", "new"
				}
			}
		}
		for _, side := range []map[string][]map[string]any{gotAfter, wantAfter} { // a new row's place in the order is random
			for _, rows := range side {
				slices.SortFunc(rows, func(a, b map[string]any) int { return strings.Compare(a["id"].(string), b["id"].(string)) })
			}
		}
		b, _ := json.Marshal(got)
		var gotOut, wantOut any
		_ = json.Unmarshal(b, &gotOut)
		_ = json.Unmarshal(r.Out, &wantOut)
		if !reflect.DeepEqual(gotOut, wantOut) || !reflect.DeepEqual(gotAfter, wantAfter) {
			if bad++; bad <= 5 {
				ga, _ := json.Marshal(gotAfter)
				wa, _ := json.Marshal(wantAfter)
				t.Errorf("%s env %v\n got  %s\n want %s\n rows got  %s\n rows want %s", r.Op, r.Env, b, r.Out, ga, wa)
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"resolveCustomer", "resolveLegacy", "createSession", "deleteSession", "resolveAdmin", "resolveAgent", "signIn", "changePassword", "stepUp", "revokeOthers", "rehash", "markStepUp", "createAdmin", "deleteAdmin", "revokeAgent"} {
		if n[op] == 0 {
			t.Errorf("the corpus holds no %s row", op)
		}
	}
	t.Logf("%v, %d mismatches", n, bad)
}

func service(t *testing.T, db Database) *Service {
	t.Helper()
	return New(envConfig(t, nil), db, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// An unreachable database must refuse, never pass a request on.
func TestLookupErrorsDeny(t *testing.T) {
	db := testdb.Open(t, "1")
	s := service(t, db)
	db.Close()
	table, _ := NewRouteTable([]Route{{"GET", "/v1/admin/me"}})
	routes, _ := NewAgentRoutes([]string{"GET /v1/admin/me"}, nil)
	reached := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the handler ran") })
	production := *s
	production.cfg.Production = true
	for name, h := range map[string]http.Handler{"guard": s.AgentGuard(table, routes)(reached), "contract": production.AdminOnlyInProduction(reached), "metrics": s.MetricsAccess("admin")(reached)} {
		for _, token := range []string{"abc", "sra_abc"} {
			w := httptest.NewRecorder()
			r := httptest.NewRequest("GET", "/v1/admin/me", nil)
			r.Header.Set("Authorization", "Bearer "+token)
			h.ServeHTTP(w, r)
			if w.Code < 500 {
				t.Errorf("%s with %s answered %d", name, token, w.Code)
			}
			if admin, _, err := s.RequireAdmin(r); err == nil || admin != nil {
				t.Error("RequireAdmin accepted a failed lookup")
			}
		}
	}
}

// The audit row exists before the handler runs and gets its status afterwards, also when the handler panics.
func TestAgentRequestsAreAudited(t *testing.T) {
	db, owner, exec := testdb.Open(t, "2"), testdb.Owner(t), ownerExec(t)
	s := service(t, db)
	store := testdb.Store(t, owner, "audit-store", "{}")
	const agentID = "0b0e6d2e-52f5-4a53-9a5c-3a3e1f0c0001"
	insertRow(t, exec, "admin_user", map[string]any{"id": agentID, "email": "audited@agents.invalid", "kind": "agent", "created_at": "2026-01-01T00:00:00Z", "is_installation_admin": false, "security_epoch": 0, "passkey_review_required": false})
	insertRow(t, exec, "admin_user_store", map[string]any{"admin_user_id": agentID, "store_id": store, "role": "manager"})
	var token string
	if err := db.WithStore(t.Context(), store, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		_, token, err = s.MintAgentToken(ctx, tx, agentID, "seat", nil, s.DefaultAgentTokenExpiry())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	defs := []Route{{"POST", "/v1/admin/tags"}, {"POST", "/v1/admin/returns/:id/approve"}}
	table, _ := NewRouteTable(defs)
	routes, _ := NewAgentRoutes([]string{"POST /v1/admin/tags", "POST /v1/admin/returns/:id/approve"}, nil)
	panics := false
	h := s.AgentGuard(table, routes)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if panics {
			panic("handler")
		}
		if PrincipalFrom(r.Context()) == nil {
			t.Error("no principal in the context")
		}
		w.WriteHeader(422)
	}))
	send := func(path string) (code int) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		defer func() { _ = recover(); code = w.Code }()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if c := send("/v1/admin/tags"); c != 422 {
		t.Errorf("allowed mutation answered %d", c)
	}
	if c := send("/v1/admin/returns/A1/approve"); c != 403 {
		t.Errorf("denied mutation answered %d", c)
	}
	panics = true
	send("/v1/admin/tags")
	rows, err := owner.Query(t.Context(), "SELECT action || ' ' || (data - 'path')::text FROM audit_log WHERE store_id = $1 AND entity = 'agent' AND entity_id = $2 ORDER BY at", store, agentID)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		got = append(got, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{`request {"route": "/v1/admin/tags", "method": "POST", "status": 422}`,
		`denied {"group": "money_out", "route": "/v1/admin/returns/:id/approve", "method": "POST"}`,
		`request {"route": "/v1/admin/tags", "method": "POST", "status": 500}`}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("audit rows %q", got)
	}
}
