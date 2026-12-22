package adminauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
)

// cancelOnClear is the attempt store of a browser that goes away: the budgets are cleared after a factor change committed and
// before its audit row is written, and that is when the request's context ends.
type cancelOnClear struct {
	ratelimit.Backend
	gone func()
}

func (c cancelOnClear) Clear(ctx context.Context, bucket, key string) error {
	c.gone()
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.Backend.Clear(ctx, bucket, key)
}

// A browser that disconnects once the second factor is off does not lose the audit row.
func TestAuditRowSurvivesTheBrowserGoingAway(t *testing.T) {
	l, _ := newLab(t)
	tag, totp := l.ids["tag"], l.ids["totp"]
	session := "tok-gone-" + tag
	l.exec("insert into session (admin_user_id, token_hash, expires_at) values ('" + totp + "', '" + sha256Hex(session) + "', now() + interval '1 day')")
	limits, err := ratelimit.ConfigFromLookup(lookup(map[string]string{}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cleared := false
	l.f.service.Limiter = ratelimit.NewWithBackend(limits, cancelOnClear{ratelimit.NewMemory(), func() { cleared = true; cancel() }})

	body := `{"code":"` + codeAt("safety-secret-1", time.Now()) + `","password":"` + safetyPassword + `"}`
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/admin/2fa/disable", strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:1"
	for k, v := range map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + session, "Cookie": "sr_csrf=c5", "X-CSRF-Token": "c5"} {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	l.f.raw.ServeHTTP(rec, r)

	if !cleared {
		t.Fatalf("the request never reached the point of the disconnect: %d %s", rec.Code, rec.Body)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rows, err := l.owner.Texts("select count(*)::text from audit_log where entity = 'admin_security' and entity_id = '" + totp + "' and action = '2fa_disable'")
	if err != nil || rows[0] != "1" {
		t.Fatalf("audit rows: %v %v", rows, err)
	}
}
