package adminsystem

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"sync"
	"testing"
)

// Two different claim links redeemed at the same moment make one installation administrator. The loser gets the answer
// of a used link, and its link stays unused.
func TestTwoClaimLinksAtOnceMakeOneAdministrator(t *testing.T) {
	f := fixtureFor(t, "04")
	for round := range 4 { // two attempts a round, inside one address's limit
		f.exec("DELETE FROM admin_user_store; DELETE FROM session; DELETE FROM admin_recovery_code; DELETE FROM admin_passkey_credential; DELETE FROM admin_user; DELETE FROM setup_claim_token; DELETE FROM rate_limit_attempt")
		for i := range 2 {
			f.exec(fmt.Sprintf(`INSERT INTO setup_claim_token (token_hash, expires_at) VALUES ('%s', '2099-01-01')`, digest(fmt.Sprintf("link-%d-%d", round, i))))
		}
		var wg sync.WaitGroup
		start := make(chan struct{})
		codes := make([]int, 2)
		for i := range codes {
			wg.Go(func() {
				<-start
				codes[i] = f.do("POST", "/v1/setup/claim", fmt.Sprintf(`{"token":"link-%d-%d","email":"two%d@example.com","name":"N","password":"correct horse battery"}`, round, i, i), "").Code
			})
		}
		close(start)
		wg.Wait()
		if won, lost := min(codes[0], codes[1]), max(codes[0], codes[1]); won != 200 || lost != 404 {
			t.Fatalf("round %d: %v", round, codes)
		}
		t.Logf("round %d: %v", round, codes)
		for sql, want := range map[string]string{
			"SELECT count(*)::text FROM admin_user": "1", "SELECT count(*)::text FROM admin_user WHERE is_installation_admin": "1",
			"SELECT count(*)::text FROM setup_claim_token WHERE used_at IS NOT NULL": "1",
		} {
			if got := f.texts(sql); got[0] != want {
				t.Fatalf("round %d: %s = %s", round, sql, got[0])
			}
		}
	}
}

// The canary's minute is taken before the work: of many emits of one channel at once, one goes through. An emit that fails
// gives its minute back.
func TestCanaryMinuteIsTakenOnce(t *testing.T) {
	f := fixtureFor(t, "05")
	const emit, body = "/v1/admin/system/canary", `{"slot":1,"channels":["email"],"kinds":["password_reset"]}`
	f.exec("DELETE FROM rate_limit_attempt")
	f.exec(`UPDATE store SET config = '{}' WHERE slug = 'safety-05'`)
	for range 2 { // nothing configured: refused, and the refusal spends nothing
		if rec := f.do("POST", emit, body, f.plainID); rec.Code != 422 {
			t.Fatalf("unconfigured: %d %s", rec.Code, rec.Body)
		}
	}
	f.exec(`UPDATE store SET config = '{"health":{"canary":{"email":"canary@example.com"}}}' WHERE slug = 'safety-05'`)
	var wg sync.WaitGroup
	start := make(chan struct{})
	codes := make([]int, 8)
	for i := range codes {
		wg.Go(func() {
			<-start
			codes[i] = f.do("POST", emit, body, f.plainID).Code
		})
	}
	close(start)
	wg.Wait()
	count := map[int]int{}
	for _, c := range codes {
		count[c]++
	}
	if count[200] != 1 || count[429] != len(codes)-1 {
		t.Fatalf("statuses %v", codes)
	}
	if n := f.texts(`SELECT count(*)::text FROM email_outbox WHERE store_id IN (SELECT id FROM store WHERE slug = 'safety-05')`)[0]; n != "1" {
		t.Fatalf("%s mails queued", n)
	}
}

// The checklist route tells every line with its weight, and needs no more than being signed in.
func TestTheChecklistSaysWhatEachLineMeans(t *testing.T) {
	f := fixtureFor(t, "09")
	var lines map[string]struct {
		OK            bool
		Requirement   string
		State         string
		BlocksPublish bool
	}
	r := httptest.NewRequest("GET", checklistPath, nil)
	r.Header.Set("Cookie", "sr_admin=tok-"+f.plainID)
	rec := httptest.NewRecorder()
	f.w.raw.ServeHTTP(rec, r)
	if err := json.Unmarshal(rec.Body.Bytes(), &lines); err != nil || rec.Code != 200 {
		t.Fatalf("%d %v %s", rec.Code, err, rec.Body)
	}
	for key, want := range map[string]string{"products": "recommended", "domain": "manual", "payments": "required", "email": "required", "shipping": "recommended", "tax": "manual",
		"recoveryKit": "required", "offSiteBackup": "manual"} {
		if l := lines[key]; l.Requirement != want || l.State != "missing" || l.OK || l.BlocksPublish != (want == "required") {
			t.Errorf("%s: %+v, want %s and missing", key, l, want)
		}
	}
}
