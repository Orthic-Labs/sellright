package adminsettings

import "testing"

// A manager who has to go must not come back through an invitation they sent to themselves under another address.
func TestInvitationsLeaveWithTheirSender(t *testing.T) {
	x := newShop(t, "settings-leaving", "{}")
	invite := func(sender string) {
		x.texts(`with i as (insert into staff_invite (store_id, email, role, token_hash, expires_at) values ($store, 'other@example.com', 'manager', gen_random_uuid()::text, '2099-01-01') returning id)
			insert into audit_log (store_id, actor, entity, entity_id, action) select $store, (select email from admin_user where id = '` + sender + `'), 'staff_invite', id::text, 'create' from i returning id::text`)
	}
	open := func(want, when string) {
		t.Helper()
		if n := x.texts("select count(*)::text from staff_invite where store_id = $store")[0]; n != want {
			t.Errorf("%s: %s invitations, want %s", when, n, want)
		}
	}
	stays, demoted, removed := x.member("manager"), x.member("manager"), x.member("manager")
	invite(stays)
	invite(demoted)
	invite(removed)
	x.want(200, "", "PATCH", "/v1/admin/staff/"+demoted, `{"role":"manager"}`)
	open("3", "still a manager")
	x.want(200, "", "PATCH", "/v1/admin/staff/"+demoted, `{"role":"staff"}`)
	open("2", "demoted")
	x.want(200, "", "DELETE", "/v1/admin/staff/"+removed, "")
	open("1", "removed")
}
