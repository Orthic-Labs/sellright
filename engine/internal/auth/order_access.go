package auth

import (
	"encoding/json"
	"fmt"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// CustomerOwnsOrder reports whether the signed-in customer may see an order. An order linked only because its e-mail
// matched proves ownership of that mailbox alone, so it needs the customer's verified address to be the order's.
func CustomerOwnsOrder(c *Customer, orderCustomerID *string, metadata json.RawMessage) bool {
	if c == nil || orderCustomerID == nil || c.ID != *orderCustomerID {
		return false
	}
	var meta, contact map[string]json.RawMessage
	var linked, email *string
	_ = json.Unmarshal(metadata, &meta)
	if json.Unmarshal(meta["linked_via"], &linked) != nil || linked == nil || *linked != "email_match" {
		return true
	}
	_ = json.Unmarshal(meta["contact"], &contact)
	if json.Unmarshal(contact["email"], &email) != nil || email == nil {
		return false
	}
	return c.EmailVerified && jsnum.Trim(*email) != "" && NormalizeEmail(*email) == NormalizeEmail(c.Email)
}

// OrderProvenanceSQL is the same proof as a predicate over the order table's alias, for lists and joins. param is the
// number of the placeholder that receives the returned argument; without an argument none is used.
func OrderProvenanceSQL(alias string, param int, c *Customer) (sql string, args []any) {
	proven := "false"
	if c.EmailVerified {
		proven = fmt.Sprintf("lower(btrim(%s.metadata -> 'contact' ->> 'email')) = $%d", alias, param)
		args = []any{NormalizeEmail(c.Email)}
	}
	return fmt.Sprintf("((%s.metadata ->> 'linked_via') IS DISTINCT FROM 'email_match' OR (%s))", alias, proven), args
}
