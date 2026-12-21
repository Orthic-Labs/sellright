package shipping

import (
	"context"
	"encoding/json"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type Method struct {
	ID         string          `json:"id"`
	Code       string          `json:"code"`
	Name       string          `json:"name"`
	Calculator json.RawMessage `json:"calculator"`
}

// EnabledMethods lists the store's active methods. As in the TypeScript engine, row-level security is what confines the
// query to the store of tx.
func EnabledMethods(ctx context.Context, tx *tenancy.Tx) ([]Method, error) {
	rows, err := tx.Query(ctx, "SELECT id::text, code, name, calculator::text FROM shipping_method WHERE enabled = true")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Method{}
	for rows.Next() {
		var m Method
		var calculator string
		if err := rows.Scan(&m.ID, &m.Code, &m.Name, &calculator); err != nil {
			return nil, err
		}
		m.Calculator = json.RawMessage(calculator)
		out = append(out, m)
	}
	return out, rows.Err()
}

// Choose resolves the method a checkout of physical goods named and its rate. Eligibility is checked later, once the
// discounted total is known. A store without methods is misconfigured; that never lets the shopper set the price.
func Choose(methods []Method, code string) (*Method, int64, error) {
	if code == "" {
		if len(methods) > 0 {
			return nil, 0, &UnavailableError{"method_required"}
		}
		return nil, 0, &UnavailableError{"not_configured"}
	}
	for i := range methods {
		if methods[i].Code == code {
			rate, err := Rate(methods[i].Calculator)
			if err != nil {
				return nil, 0, err
			}
			return &methods[i], rate, nil
		}
	}
	return nil, 0, &UnavailableError{"method_not_found"}
}
