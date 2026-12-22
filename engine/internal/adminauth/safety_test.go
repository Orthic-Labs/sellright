package adminauth

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/admincatalog/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// These tests need no corpus: they make their own rows, with a store and accounts of their own, and remove them at the end.

const safetyPassword = "correct horse battery"

type lab struct {
	t     *testing.T
	f     *fixture
	owner replay.Owner
	store string
	slug  string
	log   *bytes.Buffer
	mu    sync.Mutex
	ids   map[string]string // account name -> id
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func b32(secret string) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	var out []byte
	var bits, held uint
	for _, c := range []byte(secret) {
		bits, held = bits<<8|uint(c), held+8
		for held >= 5 {
			held -= 5
			out = append(out, alphabet[bits>>held&31])
		}
	}
	return string(out)
}

// codeAt is what an authenticator whose secret is the base32 text of key shows at the time.
func codeAt(key string, at time.Time) string {
	h := hmac.New(sha1.New, []byte(key))
	_ = binary.Write(h, binary.BigEndian, at.Unix()/30)
	sum := h.Sum(nil)
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[sum[19]&15:])&0x7fffffff%1_000_000)
}

func newLab(t *testing.T) (*lab, *syncBuffer) {
	t.Helper()
	db := testdb.Open(t, "8")
	logs := &syncBuffer{}
	w := replay.NewWorld(t)
	f := openLogging(t, db, w, nil, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	l := &lab{t: t, f: f, owner: owner(t), ids: map[string]string{}}
	tag := strings.ToLower(strings.ReplaceAll(fmt.Sprint(time.Now().UnixNano()), "-", ""))[8:]
	l.slug = "safety-" + tag
	exec := func(sql string) {
		t.Helper()
		if err := l.owner.Exec(sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	text := func(sql string) string {
		t.Helper()
		v, err := l.owner.Texts(sql)
		if err != nil || len(v) == 0 {
			t.Fatalf("%v\n%s", err, sql)
		}
		return v[0]
	}
	l.store = text("insert into store (slug, name, currency, config) values ('" + l.slug + "', 'Safety Shop', 'USD', '{}') returning id::text")
	hash := auth.HashPassword(safetyPassword)
	sealed, err := auth.SealTOTPSecret(masterKey, "00000000-0000-4000-8000-000000000000", "X")
	_ = sealed
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []struct{ name, role string }{{"owner", "owner"}, {"manager", "manager"}, {"staff", "staff"}, {"totp", "staff"}, {"plain", "manager"}} {
		id := text("insert into admin_user (email, password_hash) values ('" + p.name + "-" + tag + "@safety.example', '" + hash + "') returning id::text")
		l.ids[p.name] = id
		exec("insert into admin_user_store (admin_user_id, store_id, role) values ('" + id + "', '" + l.store + "', '" + p.role + "')")
		exec("insert into session (admin_user_id, token_hash, expires_at, step_up_at, step_up_epoch) values ('" + id + "', '" + sha256Hex("tok-"+p.name+"-"+tag) + "', now() + interval '1 day', now(), 0)")
	}
	l.ids["tag"] = tag
	sealedTOTP, err := auth.SealTOTPSecret(masterKey, l.ids["totp"], b32("safety-secret-1"))
	if err != nil {
		t.Fatal(err)
	}
	exec("update admin_user set totp_secret = '" + sealedTOTP + "' where id = '" + l.ids["totp"] + "'")
	t.Cleanup(func() {
		for _, sql := range []string{
			"delete from admin_handoff_code where admin_user_id in (select id from admin_user where email like '%@safety.example')",
			"delete from session where admin_user_id in (select id from admin_user where email like '%-" + tag + "@safety.example' or email like '%" + l.slug + "%')",
			"delete from admin_user_store where store_id = '" + l.store + "'",
			"delete from admin_api_token where store_id = '" + l.store + "'",
			"delete from audit_log where store_id = '" + l.store + "'",
			"delete from admin_user where email like '%-" + tag + "@safety.example' or email like '%" + l.slug + "-agent-%'",
			"delete from store where id = '" + l.store + "'",
		} {
			if err := l.owner.Exec(sql); err != nil {
				t.Errorf("cleanup: %v\n%s", err, sql)
			}
		}
	})
	return l, logs
}

func (l *lab) cookie(name string) map[string]string {
	return map[string]string{"Cookie": "sr_admin=tok-" + name + "-" + l.ids["tag"] + "; sr_csrf=c5", "X-CSRF-Token": "c5", "X-Store-Slug": l.slug}
}

func (l *lab) send(method, path string, body any, headers map[string]string) (int, string) {
	var in io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		in = bytes.NewReader(raw)
	}
	r := httptest.NewRequest(method, path, in)
	r.RemoteAddr = "127.0.0.1:1"
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	l.f.raw.ServeHTTP(rec, r)
	return rec.Code, rec.Body.String()
}

func (l *lab) exec(sql string) {
	l.t.Helper()
	if err := l.owner.Exec(sql); err != nil {
		l.t.Fatalf("%v\n%s", err, sql)
	}
}

func (l *lab) race(n int, do func(i int) (int, string)) (statuses []int) {
	var bodies []string
	var wg sync.WaitGroup
	var mu sync.Mutex
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			s, body := do(i)
			mu.Lock()
			statuses = append(statuses, s)
			bodies = append(bodies, body)
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	l.t.Logf("answers: %.300v", bodies)
	return statuses
}

func count(statuses []int, want int) (n int) {
	for _, s := range statuses {
		if s == want {
			n++
		}
	}
	return n
}

func (l *lab) challenge(token, user string) {
	l.exec("insert into admin_auth_challenge (token_hash, kind, admin_user_id, credential_digest, epoch, expires_at) select '" + sha256Hex(token) + "', 'login_2fa', id, '" +
		"' || '', security_epoch, now() + interval '5 minutes' from admin_user where id = '" + user + "'")
	hash, err := l.owner.Texts("select password_hash from admin_user where id = '" + user + "'")
	if err != nil {
		l.t.Fatal(err)
	}
	l.exec("update admin_auth_challenge set credential_digest = '" + credentialDigest(user, &hash[0]) + "' where token_hash = '" + sha256Hex(token) + "'")
}

// One-time items used several times at once give one success.
func TestOneTimeItemsAreSpentOnce(t *testing.T) {
	l, _ := newLab(t)
	tag := l.ids["tag"]
	totp := l.ids["totp"]
	now := time.Now()

	t.Run("sign-in challenge with a recovery code", func(t *testing.T) {
		l.exec("insert into admin_recovery_code (admin_user_id, code_hash) values ('" + totp + "', '" + recoveryHash("racecodeabcdefgh") + "')")
		l.challenge("chal-race-"+tag+"-x", totp)
		got := l.race(5, func(int) (int, string) {
			return l.send("POST", "/v1/admin/login/2fa", map[string]any{"challengeToken": "chal-race-" + tag + "-x", "code": "racecodeabcdefgh"}, nil)
		})
		if count(got, 200) != 1 {
			t.Fatalf("statuses %v, want exactly one 200", got)
		}
	})
	t.Run("a recovery code at password sign-in", func(t *testing.T) {
		l.exec("insert into admin_recovery_code (admin_user_id, code_hash) values ('" + totp + "', '" + recoveryHash("secondcodeabcdef") + "')")
		got := l.race(6, func(int) (int, string) {
			return l.send("POST", "/v1/admin/login", map[string]any{"email": "totp-" + tag + "@safety.example", "password": safetyPassword, "totp": "secondcodeabcdef"}, nil)
		})
		if count(got, 200) != 1 {
			t.Fatalf("statuses %v, want exactly one 200", got)
		}
	})
	t.Run("a time step", func(t *testing.T) {
		code := codeAt("safety-secret-1", now)
		got := l.race(6, func(int) (int, string) {
			return l.send("POST", "/v1/admin/login", map[string]any{"email": "totp-" + tag + "@safety.example", "password": safetyPassword, "totp": code}, map[string]string{"X-Forwarded-For": "10.0.0.9"})
		})
		if count(got, 200) != 1 {
			t.Fatalf("statuses %v, want exactly one 200", got)
		}
	})
	t.Run("a reset link", func(t *testing.T) {
		plain := l.ids["plain"]
		hash, _ := l.owner.Texts("select password_hash from admin_user where id = '" + plain + "'")
		l.exec("insert into admin_auth_challenge (token_hash, kind, admin_user_id, credential_digest, epoch, expires_at) values ('" + sha256Hex("reset-race-"+tag+"-xxxxxxxx") + "', 'password_reset', '" + plain + "', '" +
			credentialDigest(plain, &hash[0]) + "', 0, now() + interval '30 minutes')")
		got := l.race(6, func(int) (int, string) {
			return l.send("POST", "/v1/admin/password/reset", map[string]any{"token": "reset-race-" + tag + "-xxxxxxxx", "password": "a new password for racing"}, nil)
		})
		if count(got, 200) != 1 {
			t.Fatalf("statuses %v, want exactly one 200", got)
		}
	})
	t.Run("a setup id", func(t *testing.T) {
		owner := l.ids["owner"]
		sealed, err := auth.SealTOTPSecret(masterKey, owner, b32("safety-secret-2"))
		if err != nil {
			t.Fatal(err)
		}
		l.exec("insert into admin_auth_challenge (token_hash, kind, admin_user_id, session_hash, secret, epoch, expires_at) values ('" + sha256Hex("setup-race-"+tag+"-xxxxxxxx") + "', 'totp_enroll', '" + owner + "', '" +
			sha256Hex("tok-owner-"+tag) + "', '" + sealed + "', 0, now() + interval '15 minutes')")
		code := codeAt("safety-secret-2", now)
		got := l.race(5, func(int) (int, string) {
			return l.send("POST", "/v1/admin/2fa/enable", map[string]any{"code": code, "setupId": "setup-race-" + tag + "-xxxxxxxx", "password": safetyPassword}, l.cookie("owner"))
		})
		if count(got, 200) != 1 {
			t.Fatalf("statuses %v, want exactly one 200", got)
		}
	})
	t.Run("a handoff code", func(t *testing.T) {
		verifier := "v-" + strings.Repeat("a", 50)
		l.exec("insert into admin_handoff_code (code_hash, client_id, redirect_uri, code_challenge, admin_user_id, session_id, epoch, expires_at) select '" + sha256Hex("hcode-race-"+tag) + "', 'hub', 'https://hub.example.com/cb', '" +
			s256(verifier) + "', admin_user_id, id, 0, now() + interval '1 minute' from session where token_hash = '" + sha256Hex("tok-manager-"+tag) + "'")
		got := l.race(6, func(int) (int, string) {
			return l.send("POST", "/v1/admin/handoff/token", map[string]any{"grantType": "authorization_code", "clientId": "hub", "clientSecret": "hub-secret", "redirectUri": "https://hub.example.com/cb",
				"code": "hcode-race-" + tag, "codeVerifier": verifier}, nil)
		})
		if count(got, 200) != 1 {
			t.Fatalf("statuses %v, want exactly one 200", got)
		}
	})
}

var secretShapes = regexp.MustCompile(`[0-9a-f]{64}|sra_[A-Za-z0-9_-]{43}|\b[A-Za-z0-9_-]{43}\b|\b[a-z2-7]{4}(?:-[a-z2-7]{4}){3}\b|\b[A-Z2-7]{32}\b`)

// Nothing secret reaches a log line or an audit row: a password, a token, a code, a secret.
func TestNothingSecretIsLoggedOrAudited(t *testing.T) {
	l, logs := newLab(t)
	tag := l.ids["tag"]
	var shown []string // what answers legitimately show once
	remember := func(body string) { shown = append(shown, secretShapes.FindAllString(body, -1)...) }
	passwords := []string{safetyPassword, "a brand new password", "wrong password", "hub-secret"}
	do := func(method, path string, body any, h map[string]string) int {
		s, out := l.send(method, path, body, h)
		remember(out)
		for _, p := range passwords {
			if strings.Contains(out, p) {
				t.Errorf("%s %s answered with a password", method, path)
			}
		}
		return s
	}
	do("POST", "/v1/admin/login", map[string]any{"email": "plain-" + tag + "@safety.example", "password": "wrong password"}, nil)
	do("POST", "/v1/admin/login", map[string]any{"email": "plain-" + tag + "@safety.example", "password": safetyPassword, "returnToken": true}, nil)
	do("POST", "/v1/admin/login", map[string]any{"email": "totp-" + tag + "@safety.example", "password": safetyPassword}, nil)
	do("POST", "/v1/admin/2fa/setup", nil, l.cookie("owner"))
	do("POST", "/v1/admin/agents", map[string]any{"name": "Bot"}, l.cookie("owner"))
	do("POST", "/v1/admin/password", map[string]any{"currentPassword": safetyPassword, "newPassword": "a brand new password"}, l.cookie("manager"))
	do("POST", "/v1/admin/password/forgot", map[string]any{"email": "staff-" + tag + "@safety.example"}, nil)
	l.f.service.Wait()
	do("POST", "/v1/admin/handoff/authorize", map[string]any{"clientId": "hub", "redirectUri": "https://hub.example.com/cb", "state": strings.Repeat("s", 20), "codeChallenge": s256("v-" + strings.Repeat("a", 50)), "codeChallengeMethod": "S256"}, l.cookie("staff"))
	do("POST", "/v1/admin/handoff/token", map[string]any{"grantType": "authorization_code", "clientId": "hub", "clientSecret": "hub-secret", "redirectUri": "https://hub.example.com/cb", "code": "nope", "codeVerifier": strings.Repeat("v", 43)}, nil)
	audit, err := l.owner.Texts("select coalesce(string_agg(coalesce(data::text, '') || ' ' || coalesce(actor, '') || ' ' || coalesce(entity_id, ''), E'\\n'), '') from audit_log where store_id = '" + l.store + "'")
	if err != nil {
		t.Fatal(err)
	}
	seen := logs.String() + "\n" + strings.Join(audit, "\n")
	for _, secret := range append(shown, passwords...) {
		if strings.Contains(seen, secret) {
			t.Errorf("a log line or audit row holds %q", secret)
		}
	}
	for _, h := range []string{"tok-owner-" + tag, "tok-manager-" + tag} {
		if strings.Contains(seen, h) {
			t.Errorf("a session token is in the logs or audit rows")
		}
	}
	if len(shown) == 0 {
		t.Fatal("the routes showed no secret at all: the test saw nothing")
	}
}

// A challenge or reset row that Go writes carries the digest the TypeScript engine computes: sha256 of "sellright-admin-credential:<id>:<hash>".
func TestIssuedDigestsMatchTypeScriptFormula(t *testing.T) {
	l, _ := newLab(t)
	tag := l.ids["tag"]
	if s, body := l.send("POST", "/v1/admin/login", map[string]any{"email": "totp-" + tag + "@safety.example", "password": safetyPassword}, nil); s != 200 || !strings.Contains(body, "twoFactorRequired") {
		t.Fatalf("%d %s", s, body)
	}
	hash, _ := l.owner.Texts("select password_hash from admin_user where id = '" + l.ids["totp"] + "'")
	got, err := l.owner.Texts("select credential_digest from admin_auth_challenge where admin_user_id = '" + l.ids["totp"] + "' and kind = 'login_2fa'")
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %v", got, err)
	}
	if want := sha256Hex("sellright-admin-credential:" + l.ids["totp"] + ":" + hash[0]); got[0] != want {
		t.Fatalf("digest %s, want %s", got[0], want)
	}
}
