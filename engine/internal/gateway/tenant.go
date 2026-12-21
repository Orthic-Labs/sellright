package gateway

import (
	"context"
	"regexp"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The lookup is one indexed call. The server limit is just below the client's so Postgres cancels first and the
// connection survives.
const (
	tenantStatementTimeout = "3000"
	tenantQueryTimeout     = 3500 * time.Millisecond
	maxRefLen              = 200
)

// EventRefs is what an inbound provider event says about itself. Set Mode whenever it is known (Stripe: the secret
// that verified the signature): a row of the other mode, or of no recorded mode, then cannot match.
type EventRefs struct {
	PaymentRef, SubscriptionRef, AccountRef string
	Mode                                    Mode
}

var storeUUID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// StoreForEvent finds the store that owns a provider event, or "" when no single store does. It never guesses: refs
// that match two stores resolve to none. "" must not be acknowledged; answer 5xx so the provider delivers again.
//
// The read crosses tenants through a SECURITY DEFINER function that returns only a store id. The transaction itself is
// opened with no store, so under row-level security it can read nothing else.
func StoreForEvent(ctx context.Context, db StoreDB, provider Method, r EventRefs) (string, error) {
	if provider != Stripe && provider != NMI && provider != Sezzle {
		return "", nil
	}
	payment, subscription, account := ref(r.PaymentRef), ref(r.SubscriptionRef), ref(r.AccountRef)
	if payment == nil && subscription == nil && account == nil {
		return "", nil
	}
	var mode *string
	if r.Mode.Valid() {
		mode = Ptr(string(r.Mode))
	}
	ctx, cancel := context.WithTimeout(ctx, tenantQueryTimeout)
	defer cancel()
	var id *string
	err := db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('statement_timeout', $1, true)", tenantStatementTimeout); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "SELECT public.resolve_store_for_gateway_event($1, $2, $3, $4, $5)::text",
			string(provider), payment, subscription, account, mode).Scan(&id)
	})
	if err != nil || id == nil || !storeUUID.MatchString(*id) {
		return "", err
	}
	return *id, nil
}

func ref(s string) *string {
	s = jsnum.Trim(s)
	if s == "" || jsnum.Len(s) > maxRefLen {
		return nil
	}
	return &s
}
