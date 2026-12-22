package fulfilment

import "encoding/json"

// Who an order belongs to: the linked customer, else the contact given at checkout, so that a guest's order can be found
// by its own e-mail, name or telephone. The query names the tables "order" and cust.
const (
	contactEmailSQL = `coalesce(nullif(cust.email, ''), nullif("order".metadata->'contact'->>'email', ''))`
	contactNameSQL  = `coalesce(nullif(trim(concat_ws(' ', cust.first_name, cust.last_name)), ''), nullif(trim("order".shipping_address->>'fullName'), ''),
		nullif(trim("order".billing_address->>'fullName'), ''))`
	contactPhoneSQL = `coalesce(nullif(cust.phone, ''), nullif("order".shipping_address->>'phone', ''), nullif("order".billing_address->>'phone', ''))`
)

// searchSQL is true for an order whose code or contact is like the bound pattern.
func searchSQL(pattern string) string {
	return `("order".code ILIKE ` + pattern + ` OR ` + contactEmailSQL + ` ILIKE ` + pattern + ` OR ` + contactNameSQL + ` ILIKE ` + pattern + ` OR ` + contactPhoneSQL + ` ILIKE ` + pattern + `)`
}

// tally counts by name and keeps the order in which the names came.
type tally struct {
	names  []string
	counts map[string]int
}

func (t *tally) add(name string) {
	if t.counts == nil {
		t.counts = map[string]int{}
	}
	if t.counts[name] == 0 {
		t.names = append(t.names, name)
	}
	t.counts[name]++
}

func (t tally) MarshalJSON() ([]byte, error) {
	out := []byte("{")
	for i, n := range t.names {
		if i > 0 {
			out = append(out, ',')
		}
		k, err := json.Marshal(n)
		if err != nil {
			return nil, err
		}
		v, err := json.Marshal(t.counts[n])
		if err != nil {
			return nil, err
		}
		out = append(append(append(out, k...), ':'), v...)
	}
	return append(out, '}'), nil
}
