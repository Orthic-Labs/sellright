package compose

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/delivery"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/jobs"
	"github.com/Orthic-Labs/sellright/engine/internal/licensing"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/migrations"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/server"
	"github.com/Orthic-Labs/sellright/engine/internal/shopper"
	"github.com/Orthic-Labs/sellright/engine/internal/storekit"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Parts is what a private build's own routes and jobs are made of. There is one of each in the process: a plugin uses
// these and builds no second one.
type Parts struct {
	Config   config.Config // Config.Lookup reads the plugin's own settings
	Log      *slog.Logger
	DB       *tenancy.DB
	Stores   *stores.Resolver
	StoreFor func(*http.Request) (*stores.Store, error)
	Auth     *auth.Service
	Limiter  *ratelimit.Limiter
	ClientIP func(*http.Request) string
	Licences *licensing.Service
	Desk     adminreq.Desk
	Mail     effects.Config
	Mailer   *delivery.Mailer
	Shopper  *shopper.Service
	Locker   *locks.Locker
	HTTP     *http.Client
	Verifier *storekit.Verifier // what checks App Store signatures
	// Self answers a request the way the server answers it from outside. It must not be called before the server is built.
	Self http.Handler
}

// Mounted is what a private build adds once the parts exist.
type Mounted struct {
	// Routes are its own, "METHOD /path/{param}" or "* /path". One the API already has stops the start.
	Routes map[string]server.Handler
	// Surface is its middleware, CORS answers, body limits and cacheable routes.
	Surface server.Surface
	// Jobs run in the worker, after the engine's. Each names its lease "plugin:<plugin>:<name>".
	Jobs []jobs.Job
	// Close ends what the routes left running, within its context.
	Close func(context.Context)
}

// self is the finished server, seen from inside.
type self struct{ app *App }

func (s self) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.app.handler().ServeHTTP(w, r) }

func (a *App) handler() http.Handler {
	a.inner.Do(func() { a.handled = a.Server.Handler() })
	return a.handled
}

// verifyTracks refuses to start on a database that lacks a plugin's migrations.
func (b *build) verifyTracks(ctx context.Context) error {
	for _, t := range b.ext.Tracks {
		if _, err := migrations.VerifyTrack(ctx, b.db, t); err != nil {
			return fmt.Errorf("migration track %s: %w", t.Name, err)
		}
	}
	return nil
}

func (b *build) mount(ctx context.Context, app *App) error {
	if b.ext.Mount == nil {
		return nil
	}
	mounted, err := b.ext.Mount(ctx, Parts{Config: b.cfg, Log: b.log, DB: b.db, Stores: b.stores, StoreFor: b.storeFor, Auth: b.sessions, Limiter: b.limiter, ClientIP: b.clientIP,
		Licences: b.licences, Desk: adminreq.Desk{DB: b.db, Auth: b.sessions}, Mail: b.mail, Mailer: b.mailer, Shopper: b.contact, Locker: b.locker,
		HTTP: &http.Client{Timeout: 10 * time.Second}, Verifier: b.verifier, Self: self{app}})
	if err != nil {
		return err
	}
	b.plugged = mounted
	if mounted.Close != nil {
		b.closers = append(b.closers, mounted.Close)
	}
	return nil
}
