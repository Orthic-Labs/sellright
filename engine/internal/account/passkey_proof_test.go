package account

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

type handler = func(http.ResponseWriter, *http.Request) error

// answer is what a route gave: its body, the passkey nonce cookie and its refusal.
type answer struct {
	Token   string `json:"token"`
	Proof   string `json:"passkeyProof"`
	Grant   string `json:"grant"`
	raw     string
	nonce   string
	refused string // the error's code
}

func post(t *testing.T, h handler, body map[string]string, bearer, nonce string) (out answer) {
	t.Helper()
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest("POST", "/", strings.NewReader(string(raw)))
	r.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	if nonce != "" {
		r.Header.Set("Cookie", auth.PasskeyNonceCookie+"="+nonce)
	}
	w := httptest.NewRecorder()
	if err := h(w, r); err != nil {
		var e *httpx.Error
		if !errors.As(err, &e) {
			t.Fatal(err)
		}
		return answer{refused: e.Code}
	}
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	out.raw = w.Body.String()
	for _, c := range w.Result().Cookies() {
		if c.Name == auth.PasskeyNonceCookie && c.MaxAge > 0 {
			out.nonce = c.Value
		}
	}
	return out
}

func TestSignInProvesItselfForTheFirstPasskey(t *testing.T) {
	db, owner := testdb.Open(t, "4"), testdb.Owner(t)
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	none := func(string) (string, bool) { return "", false }
	cfg, err := auth.ConfigFromLookup(none)
	if err != nil {
		t.Fatal(err)
	}
	limits, err := ratelimit.ConfigFromLookup(none)
	if err != nil {
		t.Fatal(err)
	}
	const config = `{"googleClientId":"client","auth":{"appleClientId":"app","magicLink":true}}`
	st := &stores.Store{ID: testdb.Store(t, owner, "account-passkey-proof", config), Slug: "account-passkey-proof", Config: json.RawMessage(config)}
	t.Cleanup(func() {
		_, _ = owner.Exec(context.Background(), "DELETE FROM store WHERE id = $1", st.ID)
	})
	locker := locks.New(db)
	build := func(passkeys bool) *Service {
		s, err := New(Config{Passkeys: passkeys, LinkSecret: strings.Repeat("k", 32), Mail: effects.Config{StorefrontURL: "https://shop.example/"}}, Deps{DB: db,
			StoreFor: func(*http.Request) (*stores.Store, error) { return st, nil }, Auth: auth.New(cfg, db, quiet), Gate: auth.NewPasswordGate(),
			Limiter: ratelimit.New(limits, db), ClientIP: limits.ClientIP, Locker: locker, Loyalty: loyalty.New(locker, func(context.Context, *tenancy.Tx, loyalty.PointsMail) error { return nil }),
			HTTP: &http.Client{Transport: &issuer{}}, Log: quiet})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := build(true)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := owner.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const password = "correct horse battery"
	people := 0
	// person makes a customer with a verified address. Google and Apple find it by that address.
	person := func(domain, hash string) (id, email string) {
		t.Helper()
		people++
		email = "p" + string(rune('a'+people/26)) + string(rune('a'+people%26)) + "@" + domain
		if err := owner.QueryRow(t.Context(), "INSERT INTO customer (store_id, email, email_verified, password_hash) VALUES ($1, $2, true, NULLIF($3, '')) RETURNING id::text", st.ID, email, hash).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id, email
	}
	passkey := func(id string) {
		exec(`INSERT INTO customer_passkey_credential (store_id, customer_id, rp_id, credential_id, public_key, counter, transports, device_type, backed_up, label, epoch)
			VALUES ($1, $2, 'shop.example', $3, '\x00', 0, '{}', 'singleDevice', false, 'k', 0)`, st.ID, id, "cred-"+id)
	}
	hashOf := hash
	magic := func(id string) (raw, code string) {
		t.Helper()
		if err := db.WithStore(t.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			raw, code, err = mintMagicLink(ctx, tx, id, 15)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return raw, code
	}
	methods := []struct {
		name, domain string
		signIn       func(s *Service, id, email string) answer
	}{
		{"google", "gmail.com", func(s *Service, id, email string) answer {
			return post(t, s.Google, map[string]string{"credential": sign(map[string]any{"sub": "g-" + id, "email": email}, nil)}, "", "")
		}},
		{"apple", "icloud.com", func(s *Service, id, email string) answer {
			return post(t, s.Apple, map[string]string{"identityToken": sign(map[string]any{"iss": appleIssuer, "aud": "app", "sub": "a-" + id, "email": email}, nil)}, "", "")
		}},
		{"confirmation link", "example.com", func(s *Service, id, email string) answer {
			link, err := s.newLink(st, &identity{provider: google, subject: "f-" + id, email: email}, "the nonce of the sign-in")
			if err != nil {
				t.Fatal(err)
			}
			return post(t, s.ConfirmFederated, map[string]string{"token": link, "nonce": "the nonce of the sign-in"}, "", "")
		}},
		{"magic link", "example.com", func(s *Service, id, _ string) answer {
			raw, _ := magic(id)
			return post(t, s.ConsumeMagicLink, map[string]string{"token": raw}, "", "")
		}},
		{"magic code", "example.com", func(s *Service, id, email string) answer {
			_, code := magic(id)
			return post(t, s.ConsumeMagicCode, map[string]string{"email": email, "code": code}, "", "")
		}},
	}
	confirm := func(token, bearer, nonce string) answer {
		return post(t, s.PasskeyConfirmLink, map[string]string{"token": token}, bearer, nonce)
	}
	works := func(name string, a answer) {
		t.Helper()
		if a.refused != "" || a.Grant == "" || a.nonce == "" {
			t.Errorf("%s: no grant: %+v", name, a)
		}
	}
	refused := func(name string, a answer) {
		t.Helper()
		if a.refused != "CEREMONY_INVALID" || a.Grant != "" {
			t.Errorf("%s: %+v", name, a)
		}
	}
	without := func(name string, a answer) {
		t.Helper()
		if a.Token == "" || a.nonce != "" || strings.Contains(a.raw, "passkeyProof") {
			t.Errorf("%s: %+v", name, a)
		}
	}
	hashed := auth.HashPassword(password)
	for _, m := range methods {
		t.Run(m.name, func(t *testing.T) {
			// signedIn makes a customer and signs them in with this method.
			signedIn := func(s *Service, hash string) (string, answer) {
				t.Helper()
				id, email := person(m.domain, hash)
				a := m.signIn(s, id, email)
				if a.Token == "" {
					t.Fatalf("not signed in: %+v", a)
				}
				return id, a
			}
			proven := func(hash string) (string, answer) {
				t.Helper()
				id, a := signedIn(s, hash)
				if len(a.Proof) != 43 || a.nonce == "" {
					t.Fatalf("no proof: %+v", a)
				}
				return id, a
			}
			// A password on the account does not stand in the way of a sign-in's own proof. It counts once.
			for _, hash := range []string{"", hashed} {
				_, a := proven(hash)
				if got := confirm(a.Proof, "", a.nonce); got.refused != "NOT_AUTHENTICATED" {
					t.Errorf("without a session: %+v", got)
				}
				refused("no nonce", confirm(a.Proof, a.Token, ""))
				refused("wrong nonce", confirm(a.Proof, a.Token, "another browser"))
				refused("a session is not a proof", confirm(a.Token, a.Token, a.nonce))
				_, other := proven(hash)
				refused("another session", confirm(a.Proof, other.Token, a.nonce))
				works("the proof", confirm(a.Proof, a.Token, a.nonce))
				refused("a second time", confirm(a.Proof, a.Token, a.nonce))
			}
			id, a := proven("")
			exec("UPDATE customer_token SET expires_at = now() - interval '1 second' WHERE customer_id = $1 AND kind = 'passkey_manage'", id)
			refused("expired", confirm(a.Proof, a.Token, a.nonce))
			id, a = proven("")
			var life float64
			if err := owner.QueryRow(t.Context(), "SELECT extract(epoch FROM expires_at - now())::float8 FROM customer_token WHERE customer_id = $1 AND kind = 'passkey_manage'", id).Scan(&life); err != nil || life < 240 || life > 301 {
				t.Errorf("lives %v s: %v", life, err)
			}
			exec("UPDATE customer SET password_hash = $2 WHERE id = $1", id, hashed)
			refused("the security epoch moved", confirm(a.Proof, a.Token, a.nonce))
			id, a = proven("")
			passkey(id)
			refused("a passkey was added meanwhile", confirm(a.Proof, a.Token, a.nonce))
			id, email := person(m.domain, "")
			passkey(id)
			without("an account with a passkey", m.signIn(s, id, email))
			id, email = person(m.domain, "")
			without("passkeys off", m.signIn(build(false), id, email))

			// The sign-in stands when the proof cannot be made.
			exec(`CREATE FUNCTION no_proof() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.kind = 'passkey_manage' THEN RAISE 'no'; END IF; RETURN NEW; END $$`)
			exec("CREATE TRIGGER no_proof BEFORE INSERT ON customer_token FOR EACH ROW EXECUTE FUNCTION no_proof()")
			defer func() {
				exec("DROP TRIGGER no_proof ON customer_token")
				exec("DROP FUNCTION no_proof")
			}()
			_, a = signedIn(s, "")
			without("the proof failed", a)
		})
	}

	// A typed password is its own proof.
	_, email := person("example.com", hashed)
	without("password sign-in", post(t, s.Login, map[string]string{"email": email, "password": password}, "", ""))

	// A mailed token stays what it was: not for an account with a password.
	for _, hash := range []string{"", hashed} {
		id, email := person("example.com", hash)
		in := post(t, s.Login, map[string]string{"email": email, "password": password}, "", "")
		if hash == "" {
			raw, _ := magic(id)
			in = post(t, build(false).ConsumeMagicLink, map[string]string{"token": raw}, "", "")
		}
		mailed := "a mailed token of " + id
		exec(`INSERT INTO customer_token (store_id, customer_id, kind, token_hash, expires_at, payload) SELECT $1, $2, 'passkey_manage', $3, now() + interval '15 minutes',
			jsonb_build_object('sessionHash', $4::text, 'nonceHash', $5::text, 'epoch', security_epoch) FROM customer WHERE id = $2`, st.ID, id, hashOf(mailed), hashOf(in.Token), hashOf("mail nonce"))
		if got := confirm(mailed, in.Token, "mail nonce"); hash == "" {
			works("mailed, no password", got)
		} else {
			refused("mailed, with a password", got)
		}
	}
}
