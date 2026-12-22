package adminsystem

import (
	"fmt"
	"sync"
	"testing"
)

// Two different claim links redeemed at the same moment make one installation administrator. The loser either finds the
// installation claimed (404) or runs into the unique index on the administrator flag, and its link stays unused.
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
		if won, lost := min(codes[0], codes[1]), max(codes[0], codes[1]); won != 200 || (lost != 404 && lost != 500) {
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
