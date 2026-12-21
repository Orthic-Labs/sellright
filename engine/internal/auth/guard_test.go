package auth

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
)

func fixturePrincipal(token string) *AdminPrincipal {
	person := func(role Role) *AdminPrincipal {
		return &AdminPrincipal{ID: "h-" + string(role), Email: string(role) + "@example.test", Kind: KindHuman, Stores: []StoreAccess{{StoreID: "s1", Slug: "alpha", Role: role}}}
	}
	agent := func(role Role) *AdminPrincipal {
		p := person(role)
		id := "t1"
		p.ID, p.Email, p.Kind, p.APITokenID = "a-"+string(role), string(role)+"@agents.invalid", KindAgent, &id
		return p
	}
	switch token {
	case "owner", "manager", "staff", "read_only":
		return person(Role(token))
	case "nostore":
		p := person(RoleOwner)
		p.Stores = nil
		return p
	case "enrol", "enrolled":
		p := person(RoleManager)
		p.TOTPRequired, p.PasskeyEnabled = true, token == "enrolled"
		return p
	case "review", "both":
		p := person(RoleOwner)
		p.PasskeyReviewRequired, p.TOTPRequired = true, token == "both"
		return p
	case "agent_staff":
		p := agent(RoleStaff)
		p.Stores[0].Permissions = json.RawMessage(`{"refunds":true,"cancel_orders":true,"account_credit":true}`)
		return p
	case "agent_manager", "sra_agent":
		return agent(RoleManager)
	case "agent_read":
		return agent(RoleReadOnly)
	}
	return nil
}

type fakeLog struct{ rows [][]any }

func (l *fakeLog) record(_ context.Context, _ string, a *AdminPrincipal, action string, d agentAudit) (string, error) {
	l.rows = append(l.rows, []any{action, a.Email, a.ID, d})
	return "row", nil
}

func (l *fakeLog) finish(_ context.Context, _, _ string, d agentAudit) error {
	l.rows = append(l.rows, []any{"status", d})
	return nil
}

var transports = map[string]func(string) map[string]string{
	"bearer": func(t string) map[string]string { return map[string]string{"Authorization": "Bearer " + t} },
	"cookie": func(t string) map[string]string {
		return map[string]string{"Cookie": "sr_admin=" + t + "; sr_csrf=c1", "X-Csrf-Token": "c1"}
	},
	"nocsrf": func(t string) map[string]string { return map[string]string{"Cookie": "sr_admin=" + t + "; sr_csrf=c1"} },
	"badcsrf": func(t string) map[string]string {
		return map[string]string{"Cookie": "sr_admin=" + t + "; sr_csrf=c1", "X-Csrf-Token": "c2"}
	},
	"mixed": func(t string) map[string]string {
		return map[string]string{"Authorization": "x", "Cookie": "sr_admin=" + t}
	},
	"none":  func(string) map[string]string { return nil },
	"basic": func(string) map[string]string { return map[string]string{"Authorization": "Basic abc"} },
	"purge": func(string) map[string]string { return map[string]string{"X-Cache-Admin-Token": "k"} },
	"shop":  func(string) map[string]string { return map[string]string{"Cookie": "sr_cust=s; sr_cust_csrf=c"} },
	"shopok": func(string) map[string]string {
		return map[string]string{"Cookie": "sr_cust=s; sr_cust_csrf=c", "X-Csrf-Token": "c"}
	},
	"guest": func(string) map[string]string { return map[string]string{"Cookie": "sr_cust_csrf=c"} },
}

// Every admin route, as every kind of principal, over every credential transport, through the real middleware of the
// TypeScript application: status, code, message and audit rows must match.
func TestMiddlewareMatchesTypeScript(t *testing.T) {
	sc := bufio.NewScanner(corpusFile(t, "guard.jsonl"))
	sc.Buffer(nil, 1<<24)
	if !sc.Scan() {
		t.Fatal("empty corpus")
	}
	var head struct {
		In  [][2]string
		Out [][]any
	}
	if err := json.Unmarshal(sc.Bytes(), &head); err != nil {
		t.Fatal(err)
	}
	var routes []Route
	var builtin []string
	for _, r := range head.In {
		if strings.HasPrefix(r[1], "/v1/admin") { // the rest is outside the guard's scope and may use other syntax
			routes = append(routes, Route{r[0], r[1]})
		}
		builtin = append(builtin, r[0]+" "+r[1])
	}
	table, err := NewRouteTable(routes)
	if err != nil {
		t.Fatal(err)
	}
	all, err := NewRouteTable(func() (out []Route) {
		for _, r := range head.In {
			if !strings.Contains(r[1], "*") {
				out = append(out, Route{r[0], r[1]})
			}
		}
		return
	}())
	if err != nil {
		t.Fatal(err)
	}
	agents, err := NewAgentRoutes(builtin, nil)
	if err != nil {
		t.Fatal(err)
	}
	log := &fakeLog{}
	s := New(Config{}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.agents = log
	s.resolve = func(_ context.Context, token string) (*AdminPrincipal, error) {
		if strings.Contains(token, "boom") {
			return nil, errors.New("lookup failed")
		}
		return fixturePrincipal(token), nil
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if matched, _ := all.matches(r.Method, RequestPath(r)); len(matched) == 0 {
			httpx.WriteError(w, r, httpx.NewError(404, "NOT_FOUND", "not found"))
			return
		}
		if !strings.HasPrefix(RequestPath(r), "/v1/admin") {
			_ = httpx.WriteJSON(w, 200, map[string]any{"ok": 1})
			return
		}
		admin, _, err := s.RequireAdmin(r)
		var st *StoreAccess
		if err == nil {
			st, err = RequireStore(admin, r)
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		status := 200
		if r.Method == "POST" {
			status = 201
		}
		_ = httpx.WriteJSON(w, status, map[string]any{"ok": st.Role})
	})
	chain := RequireAdminCredential(AdminCSRF(s.AgentGuard(table, agents)(ShopCSRF(handler))))
	n, bad := 0, 0
	for sc.Scan() {
		var row [5]any
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		method, path := row[0].(string), row[1].(string)
		r := httptest.NewRequest(method, "/", nil)
		target := path
		if u, err := r.URL.Parse(target); err == nil && !strings.Contains(path, "..") && !strings.Contains(path, "/./") {
			r.URL = u
		} else { // what the server would hand over: the path as sent
			raw := path
			r.URL.Path, r.URL.RawPath = raw, raw
			if p, ok := decodeURIComponent(raw); ok {
				r.URL.Path = p
			}
		}
		for k, v := range transports[row[3].(string)](row[2].(string)) {
			r.Header.Set(k, v)
		}
		log.rows = nil
		w := httptest.NewRecorder()
		chain.ServeHTTP(w, r)
		var body struct {
			Error struct{ Code, Message string }
			OK    any
		}
		if method != "HEAD" {
			_ = json.Unmarshal(w.Body.Bytes(), &body)
		}
		for _, a := range log.rows {
			d := a[len(a)-1].(agentAudit)
			if d.Path == path {
				d.Path = "="
			}
			a[len(a)-1] = d
		}
		b, _ := json.Marshal([]any{w.Code, body.Error.Code, body.Error.Message, body.OK, append([][]any{}, log.rows...)})
		var got []any
		_ = json.Unmarshal(b, &got)
		n++
		if want := head.Out[int(row[4].(float64))]; !reflect.DeepEqual(got, want) {
			if bad++; bad <= 10 {
				wb, _ := json.Marshal(want)
				t.Errorf("%s %s as %q via %s\n got  %s\n want %s", method, path, row[2], row[3], b, wb)
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if n < 1000 {
		t.Errorf("only %d rows", n)
	}
	t.Logf("%d routes, %d decisions, %d mismatches", len(routes), n, bad)
}
