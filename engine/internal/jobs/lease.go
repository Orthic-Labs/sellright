package jobs

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// namespace is the first half of the advisory lock numbers that runners from before leases used.
const namespace = 0x53525350 << 32

// legacyNumber is the second half, by job. A lease is refused while such a runner holds the job, so the numbers are fixed
// for good. A name that is not here is not a lease of the engine.
func legacyNumber(name string) (int64, bool) {
	n, ok := map[string]int64{
		"release-stale": 1, "auto-deliver": 2, "cart-maintenance": 3, "webhooks": 4, "webhook-reaper": 5, "emails": 6, "push": 7, "listmonk-sync": 8, "processed-event-reaper": 9,
		"gateway-events": 10, "sheerid-expiry": 11, "restock-notify": 12, "catalog-manifest": 13, "rate-limit-reaper": 14, "catalog-manifest-drain": 15, "gateway-recovery": 20,
		"birthday-bonus": 30, "pending-effects": 40, "reservation-release-sweep": 41, "passkey-prune": 42, "purge-cancelled": 43, "openai-capi": 44, "trash-abandoned": 45, "session-reaper": 46,
		"outbox-retention": 47, "cache-purge-drain": 48, "veracore-orders": 49, "veracore-tracking": 50, "veracore-stock": 51, "original-sweep": 52,
	}[name]
	return n, ok
}

// Key names the lease of a job, or of a part of it when scope is not empty. Both engines name them alike.
func Key(job, scope string) (tenancy.LeaseKey, error) {
	if strings.HasPrefix(job, "plugin:") { // a plugin's job, plugin:<plugin>:<name>, has its lock number hashed from its name
		number := strconv.FormatInt(namespace, 10) + ":" + job
		if scope != "" {
			job, number = job+":"+scope, number+":"+scope
		}
		return tenancy.LeaseKey{Name: job, Legacy: number, Hashed: true}, nil
	}
	n, ok := legacyNumber(job)
	if !ok {
		return tenancy.LeaseKey{}, fmt.Errorf("jobs: %q has no lease", job)
	}
	number := strconv.FormatInt(namespace|n, 10)
	if scope == "" {
		return tenancy.LeaseKey{Name: job, Legacy: number}, nil
	}
	return tenancy.LeaseKey{Name: job + ":" + scope, Legacy: number + ":" + scope, Hashed: true}, nil
}
