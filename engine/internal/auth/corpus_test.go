package auth

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
)

type corpusRow struct {
	Kind   string          `json:"kind"`
	In     json.RawMessage `json:"in"`
	Out    json.RawMessage `json:"out"`
	Status int             `json:"status"`
	Code   string          `json:"code"`
	Error  *string         `json:"error"`
}

// corpusFile is testdata/<name>, or the larger generated file of the same name in $ENGINE_AUTH_CORPUS.
func corpusFile(t *testing.T, name string) io.Reader {
	t.Helper()
	dir := os.Getenv("ENGINE_AUTH_CORPUS")
	if dir == "" {
		dir = "testdata"
	}
	path := filepath.Join(dir, name)
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		f, err = os.Open(path + ".gz")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if !strings.HasSuffix(f.Name(), ".gz") {
		return f
	}
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	return z
}

func eachRow(t *testing.T, name string, fn func(corpusRow) string) map[string]int {
	t.Helper()
	sc := bufio.NewScanner(corpusFile(t, name))
	sc.Buffer(nil, 1<<24)
	n, bad := map[string]int{}, 0
	for sc.Scan() {
		var r corpusRow
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		n[r.Kind]++
		if msg := fn(r); msg != "" {
			if bad++; bad <= 8 {
				t.Errorf("%s: %s\n in: %.600s", r.Kind, msg, r.In)
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %v, %d mismatches", name, n, bad)
	return n
}

// compare matches a result and an error with what the TypeScript function returned or threw.
func compare(r corpusRow, got any, err error) string {
	if r.Error != nil || err != nil {
		if r.Error == nil || err == nil || err.Error() != *r.Error {
			return "error " + errText(err) + ", want " + deref(r.Error)
		}
		var he *httpx.Error
		if r.Status != 0 {
			if !errors.As(err, &he) || he.Status != r.Status || (he.Code != "" && he.Code != r.Code) || (he.Code == "" && httpx.SlugifyCode(he.Message) != r.Code) {
				return "refusal differs from " + r.Code
			}
		}
		return ""
	}
	b, _ := json.Marshal(got)
	var a, w any
	_ = json.Unmarshal(b, &a)
	_ = json.Unmarshal(r.Out, &w)
	if !reflect.DeepEqual(a, w) {
		return "got " + string(b) + ", want " + string(r.Out)
	}
	return ""
}

func errText(err error) string {
	if err == nil {
		return "(none)"
	}
	return err.Error()
}

func deref(s *string) string {
	if s == nil {
		return "(none)"
	}
	return *s
}

func in[T any](t *testing.T, r corpusRow) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(r.In, &v); err != nil {
		t.Fatalf("%s: %v: %s", r.Kind, err, r.In)
	}
	return v
}

// request carries header pairs whose values are Latin-1 text, one byte per character on the wire.
func request(method, target string, headers [][2]string) *http.Request {
	r := httptest.NewRequest(method, "/", nil)
	if target != "" {
		r = httptest.NewRequest(method, target, nil)
	}
	for _, h := range headers {
		var b []byte
		for _, c := range h[1] {
			b = append(b, byte(c))
		}
		r.Header.Add(h[0], string(b))
	}
	return r
}

func envConfig(t *testing.T, env map[string]string) Config {
	t.Helper()
	c, err := ConfigFromLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type m = map[string]any

func TestMatchesTypeScriptCorpus(t *testing.T) {
	defaults := envConfig(t, nil)
	var routes *AgentRoutes
	n := eachRow(t, "pure.jsonl", func(r corpusRow) string {
		switch r.Kind {
		case "transport":
			q := request("POST", "", in[[][2]string](t, r))
			return compare(r, m{"bearer": bearerOf(q), "customer": CustomerToken(q), "csrf": CSRFValid(q), "customerCsrf": CustomerCSRFValid(q),
				"legacy": LegacyCustomerToken(q), "admin": AdminToken(q)}, nil)
		case "legacy":
			return compare(r, LegacyCustomerToken(request("POST", "", in[[][2]string](t, r))), nil)
		case "policy":
			v := in[struct {
				Config   json.RawMessage
				Now, Exp int64
			}](t, r)
			p := defaults.SessionPolicy(v.Config)
			var next any
			if at, ok := renewedExpiry(v.Exp, v.Now, p, false); ok {
				if d, err := dateAt(at); err == nil { // an invalid Date in the source; storing it fails in both engines
					next = d.UnixMilli()
				}
			}
			return compare(r, m{"ttl": p.TTLMS, "renewable": p.Renewable, "window": p.RenewWindowMS, "next": next}, nil)
		case "envpolicy":
			v := in[struct {
				Env    map[string]string
				Config json.RawMessage
			}](t, r)
			p := envConfig(t, v.Env).SessionPolicy(v.Config)
			return compare(r, m{"ttl": p.TTLMS, "renewable": p.Renewable, "window": p.RenewWindowMS}, nil)
		case "email":
			return compare(r, NormalizeEmail(in[string](t, r)), nil)
		case "owns":
			v := in[struct {
				Customer *Customer
				Order    struct {
					CustomerID *string
					Metadata   json.RawMessage
				}
			}](t, r)
			return compare(r, CustomerOwnsOrder(v.Customer, v.Order.CustomerID, v.Order.Metadata), nil)
		case "password":
			v := in[struct{ P, Stored string }](t, r)
			return compare(r, m{"ok": VerifyPassword(v.P, v.Stored), "rehash": PasswordNeedsRehash(v.Stored)}, nil)
		case "totp":
			v := in[struct{ Key, ID, Stored string }](t, r)
			s, err := OpenTOTPSecret(v.Key, v.ID, v.Stored)
			if err != nil {
				return compare(r, nil, nil)
			}
			return compare(r, s, nil)
		case "setcookie":
			v := in[struct {
				Env map[string]string
				H   [][2]string
				Age *float64
			}](t, r)
			c, q, w := envConfig(t, v.Env), request("POST", "", v.H), httptest.NewRecorder()
			customer, nonce := c.CustomerCookieMaxAge(), 9.0
			if v.Age != nil {
				customer, nonce = *v.Age, *v.Age
			}
			c.SetAuthCookies(w, q, "T", "C")
			ClearAuthCookies(w)
			c.SetCustomerCookies(w, q, "T", "C", customer)
			ClearCustomerCookies(w, q)
			c.SetFederatedNonce(w, q, "N", nonce)
			c.ClearFederatedNonce(w, q)
			c.SetPasskeyNonce(w, q, "N", nonce)
			c.ClearPasskeyNonce(w, q)
			c.ClearReadableLegacyToken(w, q)
			return compare(r, w.Header()["Set-Cookie"], nil)
		case "permission":
			v := in[struct {
				Role        Role
				Action      string
				Permissions json.RawMessage
			}](t, r)
			st := &StoreAccess{Role: v.Role, Permissions: v.Permissions}
			return compare(r, HasPermission(st, v.Action), RequirePermission(st, v.Action))
		case "role":
			v := in[struct {
				Role Role
				Need string
			}](t, r)
			f := map[string]func(*StoreAccess) error{"write": RequireWrite, "manage": RequireManage, "owner": RequireOwner}[v.Need]
			return compare(r, true, f(&StoreAccess{Role: v.Role}))
		case "admin":
			v := in[struct {
				Kind  Kind
				Inst  bool
				At    *int64
				Epoch *int
				Need  string
				Now   int64
			}](t, r)
			a := &AdminPrincipal{Kind: v.Kind, IsInstallationAdmin: v.Inst, StepUpEpoch: v.Epoch, SecurityEpoch: 3}
			if v.At != nil {
				at := time.UnixMilli(*v.At)
				a.StepUpAt = &at
			}
			s := &Service{now: func() time.Time { return time.UnixMilli(v.Now) }}
			f := map[string]func(*AdminPrincipal) error{"human": RequireHuman, "installation": RequireInstallationAdmin, "stepup": s.RequireStepUp, "epoch": s.RequireStepUpEpoch}[v.Need]
			return compare(r, true, f(a))
		case "store":
			v := in[struct {
				Slugs []string
				H     [][2]string
			}](t, r)
			a := &AdminPrincipal{}
			for _, slug := range v.Slugs {
				a.Stores = append(a.Stores, StoreAccess{Slug: slug})
			}
			st, err := RequireStore(a, request("GET", "", v.H))
			if err != nil {
				return compare(r, nil, err)
			}
			return compare(r, st.Slug, nil)
		case "totpreq":
			v := in[struct {
				Kind   Kind
				Inst   bool
				Mode   TOTPMode
				Stores []StoreAccess
			}](t, r)
			return compare(r, TOTPRequiredFor(&AdminPrincipal{Kind: v.Kind, IsInstallationAdmin: v.Inst, Stores: v.Stores}, v.Mode), nil)
		case "enroll":
			v := in[struct{ Q, T, P bool }](t, r)
			return compare(r, SecondFactorEnrollmentRequired(&AdminPrincipal{TOTPRequired: v.Q, TOTPEnabled: v.T, PasskeyEnabled: v.P}), nil)
		case "agentctx":
			v := in[struct {
				Builtin  []string
				Policies []PluginAgentPolicy
			}](t, r)
			var err error
			if routes, err = NewAgentRoutes(v.Builtin, v.Policies); err != nil {
				t.Fatal(err)
			}
			return ""
		case "agent":
			v := in[struct{ Method, T, Path string }](t, r)
			return compare(r, routes.AgentDenied(v.Method, v.T, v.Path), nil)
		case "agentbuild":
			v := in[struct {
				Deny  map[string]DenyGroup
				Allow []string
			}](t, r)
			_, err := NewAgentRoutes(nil, []PluginAgentPolicy{{Name: "q", Deny: v.Deny, Allow: v.Allow}})
			return compare(r, true, err)
		}
		return "unknown kind"
	})
	for _, k := range []string{"transport", "legacy", "policy", "envpolicy", "email", "owns", "password", "totp", "setcookie", "permission", "role", "admin", "store", "totpreq", "enroll", "agent", "agentbuild"} {
		if n[k] == 0 {
			t.Errorf("the corpus holds no %s row", k)
		}
	}
}
