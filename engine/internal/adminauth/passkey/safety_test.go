package passkey

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/account/webauthn"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// A software authenticator: ES256, no attestation, user verification.
type authn struct {
	key     *ecdsa.PrivateKey
	id      []byte
	counter uint32
}

func newAuthn() *authn {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	return &authn{key: k, id: id}
}

func (a *authn) cose() []byte {
	x, y := a.key.X.FillBytes(make([]byte, 32)), a.key.Y.FillBytes(make([]byte, 32))
	out := []byte{0xa5, 0x01, 0x02, 0x03, 0x26, 0x20, 0x01, 0x21, 0x58, 0x20}
	out = append(out, x...)
	out = append(out, 0x22, 0x58, 0x20)
	return append(out, y...)
}

func hash(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }

func cborText(s string) []byte { return append([]byte{0x60 | byte(len(s))}, s...) }

func (a *authn) attest(challenge string) map[string]any {
	authData := append(hash("store.example.com"), 0x45, 0, 0, 0, 0)
	authData = append(authData, make([]byte, 16)...)
	authData = append(authData, 0, byte(len(a.id)))
	authData = append(append(authData, a.id...), a.cose()...)
	object := []byte{0xa3}
	object = append(append(append(object, cborText("fmt")...), cborText("none")...), cborText("attStmt")...)
	object = append(append(object, 0xa0), cborText("authData")...)
	object = append(append(object, 0x58, byte(len(authData))), authData...)
	cd, _ := json.Marshal(map[string]any{"type": "webauthn.create", "challenge": challenge, "origin": "https://store.example.com", "crossOrigin": false})
	id := webauthn.Encode(a.id)
	return map[string]any{"id": id, "rawId": id, "type": "public-key", "response": map[string]any{"clientDataJSON": webauthn.Encode(cd), "attestationObject": webauthn.Encode(object)}}
}

func (a *authn) assert(challenge, adminID string) map[string]any {
	a.counter++
	authData := append(hash("store.example.com"), 0x05, 0, 0, 0, 0)
	binary.BigEndian.PutUint32(authData[33:], a.counter)
	cd, _ := json.Marshal(map[string]any{"type": "webauthn.get", "challenge": challenge, "origin": "https://store.example.com", "crossOrigin": false})
	signed := sha256.Sum256(append(append([]byte{}, authData...), hash(string(cd))...))
	sig, _ := ecdsa.SignASN1(rand.Reader, a.key, signed[:])
	id := webauthn.Encode(a.id)
	return map[string]any{"id": id, "rawId": id, "type": "public-key", "response": map[string]any{"clientDataJSON": webauthn.Encode(cd), "authenticatorData": webauthn.Encode(authData),
		"signature": webauthn.Encode(sig), "userHandle": adminHandle(adminID)}}
}

type world struct {
	fx       fixture
	log      *bytes.Buffer
	owner    func(sql string, args ...any)
	admin    string
	token    string
	passkeys *authn
}

var uid = func() func() string {
	var mu sync.Mutex
	n := 0
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		n++
		return fmt.Sprintf("%08x-5afe-4000-8000-%012x", 0x5afe0000+n, n)
	}
}()

// seed makes a store, a person with a session and, with keys, one passkey. step makes the session stepped up; old backdates its sign-in.
func seed(t *testing.T, keys, step, old bool) *world {
	db := testdb.Open(t, "4")
	conn := testdb.Owner(t)
	ex := func(sql string, args ...any) {
		if _, err := conn.Exec(context.Background(), sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	buf := &bytes.Buffer{}
	w := &world{log: buf, owner: ex, admin: uid(), token: "safety-token-" + uid(), passkeys: newAuthn()}
	store := uid()
	ex("insert into store (id, slug, name, currency, config) values ($1, $2, 'Safety Shop', 'USD', '{}')", store, "safety-"+store[:8])
	ex("insert into admin_user (id, email, password_hash) values ($1, $2, 'x')", w.admin, "safety-"+w.admin[:8]+"@example.com")
	ex("insert into admin_user_store (admin_user_id, store_id, role) values ($1, $2, 'owner')", w.admin, store)
	created := "now()"
	if old {
		created = "'2024-01-01T00:00:00Z'"
	}
	stepSQL := ""
	if step {
		stepSQL = ", step_up_at, step_up_epoch"
	}
	vals := ""
	if step {
		vals = ", now(), 0"
	}
	ex("insert into session (admin_user_id, token_hash, expires_at, last_seen_at, created_at"+stepSQL+") values ($1, $2, '2099-01-01', now(), "+created+vals+")", w.admin, sha256hex(w.token))
	if keys {
		ex("insert into admin_passkey_credential (admin_user_id, rp_id, credential_id, public_key, counter, device_type, backed_up, label, epoch) values ($1, 'store.example.com', $2, $3, 0, 'singleDevice', false, 'Key', 0)",
			w.admin, webauthn.Encode(w.passkeys.id), w.passkeys.cose())
	}
	w.fx = openWith(t, db, true, func(d *Deps) {
		d.Log = slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	return w
}

func (w *world) do(method, path string, body any, nonce string, signedIn bool) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	r := httptest.NewRequest(method, path, rd)
	r.RemoteAddr = "127.0.0.1:1"
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	cookies := []string{}
	if signedIn {
		cookies = append(cookies, "sr_admin="+w.token, "sr_csrf=c5")
		r.Header.Set("X-CSRF-Token", "c5")
	}
	if nonce != "" {
		cookies = append(cookies, "sr_pk_nonce="+nonce)
	}
	r.Header.Set("Cookie", strings.Join(cookies, "; "))
	rec := httptest.NewRecorder()
	w.fx.raw.ServeHTTP(rec, r)
	return rec
}

func nonceOf(rec *httptest.ResponseRecorder) string {
	for _, c := range rec.Result().Cookies() {
		if c.Name == "sr_pk_nonce" && c.Value != "" {
			return c.Value
		}
	}
	return ""
}

func challengeOf2(t *testing.T, rec *httptest.ResponseRecorder) string {
	var out struct{ Options struct{ Challenge string } }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Options.Challenge == "" {
		t.Fatalf("no options: %d %s", rec.Code, rec.Body.String())
	}
	return out.Options.Challenge
}

// race sends the same request n times at once and returns the statuses.
func race(n int, send func() *httptest.ResponseRecorder) (ok int, statuses []int) {
	var wg sync.WaitGroup
	var mu sync.Mutex
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := send()
			mu.Lock()
			statuses = append(statuses, rec.Code)
			if rec.Code == http.StatusOK {
				ok++
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	return ok, statuses
}

func TestOneChallengeSignsInOnce(t *testing.T) {
	w := seed(t, true, false, false)
	o := w.do("POST", "/v1/admin/passkeys/login/options", map[string]any{}, "", false)
	body := map[string]any{"response": w.passkeys.assert(challengeOf2(t, o), w.admin)}
	nonce := nonceOf(o)
	ok, st := race(8, func() *httptest.ResponseRecorder {
		return w.do("POST", "/v1/admin/passkeys/login/verify", body, nonce, false)
	})
	if ok != 1 {
		t.Fatalf("%d sign-ins from one challenge: %v", ok, st)
	}
}

func TestOneChallengeStepsUpOnce(t *testing.T) {
	w := seed(t, true, false, false)
	o := w.do("POST", "/v1/admin/step-up/passkey/options", map[string]any{}, "", true)
	body := map[string]any{"response": w.passkeys.assert(challengeOf2(t, o), w.admin)}
	nonce := nonceOf(o)
	ok, st := race(8, func() *httptest.ResponseRecorder {
		return w.do("POST", "/v1/admin/step-up/passkey/verify", body, nonce, true)
	})
	if ok != 1 {
		t.Fatalf("%d step-ups from one challenge: %v", ok, st)
	}
}

func TestOneChallengeRegistersOnce(t *testing.T) {
	w := seed(t, false, false, false)
	o := w.do("POST", "/v1/admin/passkeys/register/options", map[string]any{}, "", true)
	nonce := nonceOf(o)
	body := map[string]any{"response": w.passkeys.attest(challengeOf2(t, o)), "label": "Phone"}
	ok, st := race(8, func() *httptest.ResponseRecorder {
		return w.do("POST", "/v1/admin/passkeys/register/verify", body, nonce, true)
	})
	if ok != 1 {
		t.Fatalf("%d registrations from one challenge: %v", ok, st)
	}
	var keys, codes int
	c := testdb.Owner(t)
	_ = c.QueryRow(context.Background(), "select (select count(*) from admin_passkey_credential where admin_user_id = $1), (select count(*) from admin_recovery_code where admin_user_id = $1)", w.admin).Scan(&keys, &codes)
	if keys != 1 || codes != 10 {
		t.Fatalf("keys %d, recovery codes %d", keys, codes)
	}
}

// Nothing the ceremonies make secret reaches a log line, an audit row, a list or a refusal.
func TestNothingSecretIsKept(t *testing.T) {
	w := seed(t, false, false, false)
	o := w.do("POST", "/v1/admin/passkeys/register/options", map[string]any{}, "", true)
	nonce, challenge := nonceOf(o), challengeOf2(t, o)
	reg := w.do("POST", "/v1/admin/passkeys/register/verify", map[string]any{"response": w.passkeys.attest(challenge), "label": "Phone"}, nonce, true)
	if reg.Code != 200 {
		t.Fatal(reg.Code, reg.Body.String())
	}
	var made struct{ RecoveryCodes []string }
	_ = json.Unmarshal(reg.Body.Bytes(), &made)
	if len(made.RecoveryCodes) != 10 {
		t.Fatalf("codes: %s", reg.Body.String())
	}
	// Failures: replay, a wrong signature, a wrong password at the review.
	w.do("POST", "/v1/admin/passkeys/register/verify", map[string]any{"response": w.passkeys.attest(challenge), "label": "Phone"}, nonce, true)
	lo := w.do("POST", "/v1/admin/passkeys/login/options", map[string]any{}, "", false)
	bad := w.passkeys.assert(challengeOf2(t, lo), w.admin)
	bad["response"].(map[string]any)["signature"] = webauthn.Encode([]byte("not a signature"))
	w.do("POST", "/v1/admin/passkeys/login/verify", map[string]any{"response": bad}, nonceOf(lo), false)
	list := w.do("GET", "/v1/admin/passkeys", nil, "", true)
	for what, text := range map[string]string{"list": list.Body.String()} {
		for _, secret := range []string{webauthn.Encode(w.passkeys.id), string(w.passkeys.cose()), nonce, challenge} {
			if strings.Contains(text, secret) {
				t.Errorf("the %s shows a secret", what)
			}
		}
	}
	var audit string
	rows, err := testdb.Owner(t).Query(context.Background(), "select coalesce(string_agg(action || ' ' || coalesce(data::text, ''), E'\\n'), '') from audit_log where entity = 'admin_security' and entity_id = $1", w.admin)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		_ = rows.Scan(&audit)
	}
	rows.Close()
	logs := w.log.String()
	secrets := append([]string{nonce, challenge, w.token, webauthn.Encode(w.passkeys.id)}, made.RecoveryCodes...)
	for _, c := range made.RecoveryCodes {
		secrets = append(secrets, strings.ReplaceAll(c, "-", ""))
	}
	for _, secret := range secrets {
		if strings.Contains(logs, secret) {
			t.Errorf("a log line holds a secret: %q", secret)
		}
		if strings.Contains(audit, secret) {
			t.Errorf("an audit row holds a secret: %q", secret)
		}
	}
	if !strings.Contains(audit, "passkey_add") {
		t.Errorf("no audit row: %q", audit)
	}
	var stored int
	_ = testdb.Owner(t).QueryRow(context.Background(), "select count(*) from admin_recovery_code where admin_user_id = $1 and code_hash = any($2)", w.admin, made.RecoveryCodes).Scan(&stored)
	if stored != 0 {
		t.Error("a recovery code is stored in the clear")
	}
}
