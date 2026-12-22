package replay

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/licensing"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/storekit"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type dependent struct {
	id    string
	order *string
}

func dependents(ctx context.Context, tx *tenancy.Tx, licenses []string) ([]dependent, error) {
	rows, err := tx.Query(ctx, "SELECT id::text, order_id::text FROM license WHERE store_id = $1 AND metadata->>'upgrade_of' = ANY($2::text[]) ORDER BY id", tx.StoreID(), licenses)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []dependent
	for rows.Next() {
		var d dependent
		if err := rows.Scan(&d.id, &d.order); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// disclosed is what the policy adds to its answer.
type disclosed struct {
	key   string
	locks int
}

// paired is the Go half of the StoreKit policy in scripts/oracle/licensing-rules.vec.ts. It uses every hook.
func paired(licences *licensing.Service) storekit.Policy {
	refuse := func(status int, message string) (storekit.Proofs, any, *storekit.Answer, error) {
		return storekit.Proofs{}, nil, &storekit.Answer{Status: status, Message: message}, nil
	}
	p := storekit.Default(licences)
	p.ID, p.AppKeys = "paired", []string{"acme"}
	p.Validate = func(_ context.Context, _ storekit.App, l storekit.Link, primary storekit.Transaction, _ string, verify func(string) (storekit.Transaction, storekit.Failure, error)) (storekit.Proofs, any, *storekit.Answer, error) {
		f := object(l.Body)
		var second, hint *string
		for name, to := range map[string]**string{"pairedTransaction": &second, "hint": &hint} {
			if raw, sent := f[name]; sent && (json.Unmarshal(raw, to) != nil || *to == nil) {
				return refuse(400, "invalid link request")
			}
		}
		if hint != nil && *hint != "a" && *hint != "b" {
			return refuse(400, "invalid link request")
		}
		if hint != nil && *hint == "b" {
			return refuse(422, "hint b is refused")
		}
		if primary.ProductID != "pro.upgrade" {
			return storekit.Proofs{Primary: primary}, hint, nil, nil
		}
		if second == nil {
			second = new(string)
		}
		other, failure, err := verify(*second)
		if err != nil {
			return storekit.Proofs{}, nil, nil, err
		}
		if same := func(a, b *string) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }; failure != "" || !same(other.AppAccountToken, primary.AppAccountToken) {
			return refuse(409, "a matching purchase is required")
		}
		return storekit.Proofs{Primary: primary, Paired: &other}, hint, nil, nil
	}
	p.Materialize = func(a storekit.App, action storekit.Action, product string) (*storekit.Product, bool) {
		if action == storekit.Expire || product == "pro.upgrade" {
			return nil, false
		}
		sold := a.Products[product]
		sold.Tier = ptr("materialized")
		return &sold, true
	}
	p.Locks = func(ctx context.Context, tx *tenancy.Tx, subject locks.Subject) (plan locks.Plan, err error) {
		n, ok := subject.(locks.NotificationSubject)
		if !ok {
			return plan, nil
		}
		var own *string
		err = tx.QueryRow(ctx, "SELECT license_id::text FROM storekit_purchase WHERE store_id = $1 AND environment = $2 AND original_transaction_id = $3", tx.StoreID(), n.Purchase.Environment, n.Purchase.OriginalTransactionID).Scan(&own)
		if tenancy.NoRows(err) || err == nil && own == nil {
			return plan, nil
		}
		if err != nil {
			return plan, err
		}
		all, err := dependents(ctx, tx, []string{*own})
		for _, d := range all {
			plan.LicenseIDs = append(plan.LicenseIDs, d.id)
			if d.order != nil {
				plan.OrderIDs = append(plan.OrderIDs, *d.order)
			}
		}
		return plan, err
	}
	merge := func(ctx context.Context, tx *tenancy.Tx, id string, facts map[string]any) error {
		b, err := jsonx.Marshal(facts)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE license SET metadata = metadata || $3::text::jsonb WHERE id = $1 AND store_id = $2", id, tx.StoreID(), string(b))
		return err
	}
	p.Issue = func(ctx context.Context, tx *tenancy.Tx, held *locks.Held, i storekit.Issue) (out storekit.Outcome, err error) {
		product := func(t storekit.Transaction) *storekit.Product {
			if p, ok := i.App.Products[t.ProductID]; ok {
				return &p
			}
			return nil
		}
		key, of := storekit.LicenseKey(i.App.AppKey, i.Proofs.Primary.Environment, i.Proofs.Primary.OriginalID), ""
		if old := i.Proofs.Paired; old != nil {
			id, _, conflict, err := storekit.EnsureLicense(ctx, tx, i.App, *old, product(*old), i.CustomerID, time.Now())
			if err != nil || conflict {
				return storekit.Outcome{Conflict: conflict}, err
			}
			var status string
			var to *string
			if err := tx.QueryRow(ctx, "SELECT status::text, metadata->>'upgraded_to' FROM license WHERE id = $1 AND store_id = $2", id, tx.StoreID()).Scan(&status, &to); err != nil {
				return out, err
			}
			if status != "active" {
				return storekit.Outcome{Code: "mobile_source_required"}, nil
			}
			if to != nil && *to != key {
				return storekit.Outcome{Code: "credit_used"}, nil
			}
			if err := merge(ctx, tx, id, map[string]any{"upgraded_to": key}); err != nil {
				return out, err
			}
			of = id
		}
		id, _, conflict, err := storekit.EnsureLicense(ctx, tx, i.App, i.Proofs.Primary, i.Product, i.CustomerID, time.Now())
		if err != nil || conflict {
			return storekit.Outcome{Conflict: conflict}, err
		}
		if of != "" {
			if err := merge(ctx, tx, id, map[string]any{"upgrade_of": of, "hint": i.Facts}); err != nil {
				return out, err
			}
		}
		subject := func(t storekit.Transaction) locks.PurchaseID {
			return locks.PurchaseID{StoreID: tx.StoreID(), Environment: t.Environment, OriginalTransactionID: t.OriginalID}
		}
		purchases := 1
		if other := i.Proofs.Paired; other != nil && subject(*other) != subject(i.Proofs.Primary) {
			purchases = 2
			if !slices.Contains(held.Plan().Purchases, subject(*other)) {
				return out, errors.New("the paired purchase is not locked")
			}
		}
		issued := &storekit.Issued{LicenseID: id, LicenseKey: key, Product: i.Product, Disclosed: disclosed{key, purchases}}
		if i.Device == nil {
			return storekit.Outcome{Issued: issued}, nil
		}
		credential, refused, _, err := storekit.ActivateDevice(ctx, tx, licences, i.App.AppKey, key, *i.Device)
		if err != nil || refused != "" {
			return storekit.Outcome{Refused: refused}, err
		}
		issued.Credential = credential
		return storekit.Outcome{Issued: issued}, nil
	}
	p.Cascade = func(ctx context.Context, tx *tenancy.Tx, held *locks.Held, c storekit.Change) (bool, error) {
		if c.Action == storekit.Revoke && c.LicenseID != "" {
			all, err := dependents(ctx, tx, []string{c.LicenseID})
			if err != nil {
				return false, err
			}
			for _, d := range all {
				if !slices.Contains(held.Plan().LicenseIDs, d.id) {
					return false, errors.New("a dependent is not locked")
				}
				if _, err := tx.Exec(ctx, "UPDATE license SET status = 'revoked', updated_at = now() WHERE id = $1 AND store_id = $2", d.id, tx.StoreID()); err != nil {
					return false, err
				}
				if _, err := tx.Exec(ctx, "UPDATE license_activation SET state = 'revoked', revoked_at = now(), generation = generation + 1 WHERE license_id = $1 AND store_id = $2 AND state = 'active'", d.id, tx.StoreID()); err != nil {
					return false, err
				}
			}
		}
		return c.Action != storekit.Restore, nil
	}
	p.Respond = func(o storekit.Outcome) storekit.Answer {
		if o.Code != "" {
			return storekit.Answer{Status: 409, Message: "the other purchase cannot be used: " + o.Code}
		}
		a := storekit.Respond(o)
		if o.Issued == nil || a.Status != 200 {
			return a
		}
		facts := o.Issued.Disclosed.(disclosed)
		b, err := jsonx.Marshal(a.Body)
		if err != nil {
			return storekit.Answer{Status: 503, Message: err.Error()}
		}
		more, _ := jsval.Fields{{Key: "licenseKey", Value: facts.key}, {Key: "locks", Value: facts.locks}}.MarshalJSON()
		a.Body = json.RawMessage(string(b[:len(b)-1]) + "," + string(more[1:]))
		return a
	}
	return p
}
