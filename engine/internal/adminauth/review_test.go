package adminauth

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/delivery"
)

// A recovery code sent at the same moment to sign-in and to "disable the authenticator" is spent once. The accounts hold a
// passkey too, so that a second factor is still asked for after the authenticator is gone.
func TestRecoveryCodeSpentOnceAcrossSignInAndDisable(t *testing.T) {
	l, _ := newLab(t)
	tag, totp := l.ids["tag"], l.ids["totp"]
	sealed, err := l.owner.Texts("select totp_secret from admin_user where id = '" + totp + "'")
	if err != nil {
		t.Fatal(err)
	}
	l.exec("insert into admin_passkey_credential (admin_user_id, rp_id, credential_id, public_key, device_type, backed_up, label, epoch) select id, 'example.com', 'x-" + tag + "', 'k', 'singleDevice', false, 'K', security_epoch from admin_user where id = '" + totp + "'")
	for round := range 6 {
		code := "crossrouteabcde" + string(rune('b'+round))
		l.exec("update admin_user set totp_secret = '" + sealed[0] + "' where id = '" + totp + "'")
		l.exec("delete from session where admin_user_id = '" + totp + "'; delete from rate_limit_attempt")
		session := "tok-cross-" + tag + strconv.Itoa(round)
		l.exec("insert into session (admin_user_id, token_hash, expires_at) values ('" + totp + "', '" + sha256Hex(session) + "', now() + interval '1 day')")
		l.exec("insert into admin_recovery_code (admin_user_id, code_hash) values ('" + totp + "', '" + recoveryHash(code) + "')")
		got := l.race(2, func(i int) (int, string) {
			if i == 0 {
				return l.send("POST", "/v1/admin/login", map[string]any{"email": "totp-" + tag + "@safety.example", "password": safetyPassword, "totp": code}, nil)
			}
			return l.send("POST", "/v1/admin/2fa/disable", map[string]any{"code": code, "password": safetyPassword}, map[string]string{"Authorization": "Bearer " + session, "Cookie": "sr_csrf=c5", "X-CSRF-Token": "c5"})
		})
		if count(got, 200) != 1 {
			t.Fatalf("round %d: statuses %v, want exactly one 200", round, got)
		}
	}
}

// A password reset between the two steps of a sign-in ends the first step's challenge.
func TestPasswordResetKillsTheSignInChallenge(t *testing.T) {
	l, _ := newLab(t)
	tag, totp := l.ids["tag"], l.ids["totp"]
	status, body := l.send("POST", "/v1/admin/login", map[string]any{"email": "totp-" + tag + "@safety.example", "password": safetyPassword}, nil)
	_, rest, found := strings.Cut(body, `"challengeToken":"`)
	if status != 200 || !found {
		t.Fatalf("step 1: %d %s", status, body)
	}
	challenge, _, _ := strings.Cut(rest, `"`)
	hash, err := l.owner.Texts("select password_hash from admin_user where id = '" + totp + "'")
	if err != nil {
		t.Fatal(err)
	}
	reset := "reset-between-" + tag + "-xxxxxxxx"
	l.exec("insert into admin_auth_challenge (token_hash, kind, admin_user_id, credential_digest, epoch, expires_at) select '" + sha256Hex(reset) + "', 'password_reset', id, '" +
		credentialDigest(totp, &hash[0]) + "', security_epoch, now() + interval '30 minutes' from admin_user where id = '" + totp + "'")
	if status, body := l.send("POST", "/v1/admin/password/reset", map[string]any{"token": reset, "password": "a password set by the link"}, nil); status != 200 {
		t.Fatalf("reset: %d %s", status, body)
	}
	status, body = l.send("POST", "/v1/admin/login/2fa", map[string]any{"challengeToken": challenge, "code": codeAt("safety-secret-1", time.Now())}, nil)
	if status != 401 || !strings.Contains(body, "LOGIN_CHALLENGE_EXPIRED") {
		t.Fatalf("step 2 after the reset: %d %s", status, body)
	}
}

// With the password gate saturated, a known address and an unknown one are both told the server is busy.
func TestBusyGateAnswersKnownAndUnknownAlike(t *testing.T) {
	l, _ := newLab(t)
	stored, err := l.owner.Texts("select password_hash from admin_user where id = '" + l.ids["plain"] + "'")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for range 400 {
		wg.Go(func() {
			for ctx.Err() == nil {
				if _, err := l.f.service.passwords.Verify(ctx, "x", stored[0]); err != nil {
					time.Sleep(time.Millisecond)
				}
			}
		})
	}
	defer func() { stop(); wg.Wait() }()
	time.Sleep(500 * time.Millisecond)
	busy := map[string]int{}
	for i := range 4 {
		for _, who := range []string{"plain-" + l.ids["tag"], "nobody" + strconv.Itoa(i)} {
			status, body := l.send("POST", "/v1/admin/login", map[string]any{"email": who + "@safety.example", "password": "wrong password"}, nil)
			if status == http.StatusServiceUnavailable && strings.Contains(body, `"BUSY"`) {
				busy[who[:5]]++
			}
		}
	}
	if busy["plain"] < 3 || busy["nobod"] < 3 {
		t.Fatalf("busy answers of 4 each: %v", busy)
	}
}

type stuckPost struct{ entered, cancelled chan struct{} }

func (p stuckPost) Send(ctx context.Context, _ string, _ delivery.Mail) error {
	close(p.entered)
	<-ctx.Done()
	close(p.cancelled)
	return ctx.Err()
}

type panicPost struct{}

func (panicPost) Send(context.Context, string, delivery.Mail) error { panic("synthetic") }

// The reset mail is sent after the answer. Shutdown waits for it while its time lasts and then ends it; a panic in it is
// logged and ends nothing.
func TestDetachedMailAtShutdownAndOnPanic(t *testing.T) {
	l, logs := newLab(t)
	ask := func() {
		if status, body := l.send("POST", "/v1/admin/password/forgot", map[string]any{"email": "plain-" + l.ids["tag"] + "@safety.example"}, nil); status != 200 {
			t.Fatalf("%d %s", status, body)
		}
	}
	l.f.service.Mail = panicPost{}
	ask()
	l.f.service.Wait()
	if !strings.Contains(logs.String(), "admin_password_reset_panicked") {
		t.Fatal("the panic was not logged")
	}
	stuck := stuckPost{make(chan struct{}), make(chan struct{})}
	l.f.service.Mail = stuck
	ask()
	<-stuck.entered
	began := time.Now() // before the limit starts, or an exact wait measures as a little less than the limit
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	l.f.service.Close(ctx)
	select {
	case <-stuck.cancelled:
	default:
		t.Fatal("Close returned before the mail did")
	}
	if took := time.Since(began); took < 200*time.Millisecond || took > 5*time.Second {
		t.Fatalf("Close took %v", took)
	}
}

// The admin leaves out the shop's pages by this field; a shop does not carry it.
func TestAPortfolioIsNamedInTheStoreList(t *testing.T) {
	l, _ := newLab(t)
	session := "tok-portfolio-" + l.ids["tag"]
	l.exec("insert into session (admin_user_id, token_hash, expires_at) values ('" + l.ids["totp"] + "', '" + sha256Hex(session) + "', now() + interval '1 day')")
	for config, want := range map[string][2]bool{`{}`: {}, `{"selling":true}`: {}, `{"selling":false}`: {true, true}, `{"portfolio":true}`: {false, true}, `{"selling":true,"portfolio":true}`: {false, true}} {
		l.exec("update store set config = '" + config + "' where id = '" + l.store + "'")
		status, body := l.send("GET", "/v1/admin/me", nil, map[string]string{"Authorization": "Bearer " + session})
		if status != 200 || strings.Contains(body, `"selling":false`) != want[0] || strings.Contains(body, `"selling"`) != want[0] || strings.Contains(body, `"portfolio":true`) != want[1] {
			t.Errorf("%s: %d %s", config, status, body)
		}
	}
}
