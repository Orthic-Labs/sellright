// Command sellright-engine is the Go commerce engine.
//
//	sellright-engine serve    answer HTTP requests
//	sellright-engine worker   answer HTTP requests and run the scheduled jobs (JOBS_ENABLED=1)
//	sellright-engine verify   check configuration, role and schema, then exit
//	sellright-engine routes   print every API route as JSON, and whether this build serves it
//	sellright-engine demo     the isolated hosted demo (package demo); nothing else
//	sellright-engine host     look after a server of its own: install, update, backup, restore (package host); `sellright` runs it
//	sellright-engine container  the same for Docker Compose: an example to start from, and the database (package container)
//	sellright-engine image-codec  one uploaded picture, stdin to stdout (package imagecodec); the engine starts it itself
//
// and the operator commands of package operator, which alone may change the schema:
//
//	sellright-engine migrate | bootstrap | setup-link | seed-admin | agent-token | maintenance | gen-signing-key |
//	                 totp-secrets | functional-check | data-check
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/compose"
	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/container"
	"github.com/Orthic-Labs/sellright/engine/internal/demo"
	"github.com/Orthic-Labs/sellright/engine/internal/edge"
	"github.com/Orthic-Labs/sellright/engine/internal/edge/adminui"
	"github.com/Orthic-Labs/sellright/engine/internal/host"
	"github.com/Orthic-Labs/sellright/engine/internal/imagecodec"
	"github.com/Orthic-Labs/sellright/engine/internal/migrations"
	"github.com/Orthic-Labs/sellright/engine/internal/operator"
	"github.com/Orthic-Labs/sellright/engine/internal/server"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

func main() {
	imagecodec.Child()
	if len(os.Args) > 1 && os.Args[1] == "host" {
		os.Exit(host.Main(context.Background(), os.Args[2:]))
	}
	if err := config.LoadEnvFile(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if len(os.Args) > 1 && os.Args[1] == "container" {
		os.Exit(container.Main(context.Background(), os.Args[2:], os.Stdout, os.Stderr, func(ctx context.Context, command string, extra map[string]string) int {
			h := process()
			h.Env = func(name string) (string, bool) {
				if v, set := extra[name]; set {
					return v, true
				}
				return os.LookupEnv(name)
			}
			return operator.Run(ctx, command, nil, h)
		}))
	}
	if len(os.Args) > 1 && operator.Has(os.Args[1]) {
		os.Exit(operator.Run(context.Background(), os.Args[1], os.Args[2:], process()))
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("service", "sellright-engine")
	if len(os.Args) == 2 && os.Args[1] == "demo" {
		if err := demo.Run(context.Background(), os.Environ(), log); err != nil {
			log.Error("demo stopped", "err", err)
			os.Exit(1)
		}
		return
	}
	if err := run(context.Background(), os.Args[1:], log); err != nil {
		log.Error("engine stopped", "err", err)
		os.Exit(1)
	}
}

// process gives an operator command this process: its environment, its streams, and the engine for functional-check.
func process() operator.Host {
	return operator.Host{Env: os.LookupEnv, Stdout: os.Stdout, Stderr: os.Stderr,
		Build: func(ctx context.Context, cfg config.Config, db *tenancy.DB, log *slog.Logger) (operator.App, error) {
			app, err := compose.New(ctx, cfg, db, log, compose.Extensions{})
			if err != nil {
				return operator.App{}, err
			}
			return operator.App{Handler: app.Server.Handler(), Close: func() {
				end, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout/10)
				defer cancel()
				app.Close(end)
			}}, nil
		}}
}

func run(ctx context.Context, args []string, log *slog.Logger) error {
	if len(args) != 1 {
		return errors.New("usage: sellright-engine serve|worker|verify|routes")
	}
	mode := args[0]
	switch mode {
	case "serve", "worker", "verify", "routes":
	default:
		return fmt.Errorf("unknown mode %q", mode)
	}
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("configuration: %w", err)
	}
	signals, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	db, err := tenancy.Open(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer db.Close()
	if cfg.AllowPrivilegedRole {
		log.Warn("privileged runtime role allowed by explicit test override")
	} else if err := db.AssertUnprivileged(ctx); err != nil {
		return err
	}
	st, err := migrations.Verify(ctx, db, cfg.MigrationsDir)
	if err != nil {
		return err
	}
	log.Info("schema verified", "entries", st.Entries, "lastApplied", *st.LastApplied)
	// A private build has its own main and passes its rules here.
	var ext compose.Extensions
	var app *compose.App
	var worker *compose.Worker
	if mode == "worker" || mode == "verify" && cfg.JobsEnabled { // verify judges the process these settings are for
		if worker, err = compose.NewWorker(ctx, cfg, db, log, ext); err == nil {
			app = worker.App
		}
	} else {
		app, err = compose.New(ctx, cfg, db, log, ext)
	}
	if err != nil {
		return fmt.Errorf("configuration: %w", err)
	}
	defer func() {
		end, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout/10)
		defer cancel()
		app.Close(end)
	}()
	switch mode {
	case "verify":
		if _, _, err := edge.ConfigFrom(cfg.Lookup); err != nil {
			return fmt.Errorf("configuration: %w", err)
		}
		return nil
	case "routes":
		return json.NewEncoder(os.Stdout).Encode(app.Server.Routes())
	}
	if err := app.Start(ctx); err != nil {
		return fmt.Errorf("configuration: %w", err)
	}
	return serve(signals, cfg, app.Server, worker, log)
}

func serve(ctx context.Context, cfg config.Config, s *server.Server, worker *compose.Worker, log *slog.Logger) error {
	api := s.Handler()
	front, on, err := edge.ConfigFrom(cfg.Lookup)
	if err != nil {
		return fmt.Errorf("configuration: %w", err)
	}
	h := &http.Server{Handler: api, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 65 * time.Second}
	public := &edge.Listeners{}
	if on {
		e, err := edge.New(front, api, adminui.Files(), log)
		if err != nil {
			return err
		}
		if front.TLS {
			// The API's own address stays: the storefront asks it there.
			if public, err = edge.Listen(front, e.Handler(), log); err != nil {
				return err
			}
		} else {
			h.Handler = e.Handler()
		}
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)))
	if err != nil {
		return err
	}
	log.Info("routes", "served", len(s.Routes())-len(s.Unserved()), "notPorted", len(s.Unserved()))
	log.Info("api listening", "addr", ln.Addr().String(), "env", cfg.Env)
	failed := make(chan error, 3)
	go func() { failed <- h.Serve(ln) }()
	public.Serve(failed)
	if worker != nil {
		worker.Scheduler.Start()
		log.Info("scheduler on", "jobs", worker.Scheduler.Names())
	}
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	// Shutdown order: stop admitting, drain in-flight requests, then (deferred in run) end publications and close the pools.
	log.Info("draining", "timeout", cfg.ShutdownTimeout.String())
	s.StopAdmitting()
	// The whole shutdown is bounded: whatever still holds a connection at the deadline is cut off, as in the other engine.
	time.AfterFunc(cfg.ShutdownTimeout, func() {
		log.Error("shutdown exceeded its deadline; exiting", "timeout", cfg.ShutdownTimeout.String())
		os.Exit(1)
	})
	// Jobs and requests end side by side. A job finishes the item in hand; half the time is theirs.
	jobsEnded := make(chan struct{})
	go func() {
		defer close(jobsEnded)
		if worker == nil {
			return
		}
		wait, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout/2)
		defer cancel()
		if !worker.Stop(wait) {
			log.Error("a job was still running at the end of its time; its lease and its claims expire by themselves")
		}
	}()
	defer func() { <-jobsEnded }()
	drain, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout*8/10)
	defer cancel()
	if err := errors.Join(public.Shutdown(drain), h.Shutdown(drain)); err != nil {
		_ = h.Close()
		return fmt.Errorf("shutdown forced after the drain timeout: %w", err)
	}
	log.Info("shutdown complete")
	return nil
}
