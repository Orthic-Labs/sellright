package auth

import (
	"context"
	"log/slog"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Database is what this package needs from tenancy.
type Database interface {
	// WithStore runs fn in a transaction confined to one store by row-level security.
	WithStore(ctx context.Context, storeID string, fn func(context.Context, *tenancy.Tx) error) error
	// WithoutStore runs fn in one READ COMMITTED transaction with no store set (an empty app.current_store), on the pool
	// WithStore would use. Row-level security then hides every tenant row, so only the global tables answer: session,
	// admin_user, admin_user_store, admin_api_token, admin_passkey_credential, admin_recovery_code, store and
	// rate_limit_attempt. fn returning nil commits.
	WithoutStore(ctx context.Context, fn func(context.Context, *tenancy.Tx) error) error
}

// Service resolves and changes sessions. It holds no per-request state and no cache: a revoked session is refused on the
// next request.
type Service struct {
	cfg Config
	db  Database
	log *slog.Logger
	now func() time.Time

	// Replaced only by the middleware tests.
	resolve func(ctx context.Context, token string) (*AdminPrincipal, error)
	agents  agentLog
}

func New(cfg Config, db Database, log *slog.Logger) *Service {
	s := &Service{cfg: cfg, db: db, log: log, now: time.Now, agents: dbAgentLog{db}}
	s.resolve = s.ResolveAdminToken
	return s
}

// Config returns the settings the service was built with; the cookie writers hang off it.
func (s *Service) Config() Config { return s.cfg }

// nowMS is new Date(): the process clock at millisecond precision, as the TypeScript engine compares and stores it.
func (s *Service) nowMS() time.Time { return s.now().UTC().Truncate(time.Millisecond) }
