// Command sellright-engine is the Go commerce engine.
//
//	sellright-engine serve    answer HTTP requests
//	sellright-engine worker   run scheduled jobs and effects (no HTTP listener)
//	sellright-engine verify   check role and schema, then exit
package main

import (
	"context"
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

	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/migrations"
	"github.com/Orthic-Labs/sellright/engine/internal/server"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("service", "sellright-engine")
	if err := run(context.Background(), os.Args[1:], log); err != nil {
		log.Error("engine stopped", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, log *slog.Logger) error {
	if len(args) != 1 {
		return errors.New("usage: sellright-engine serve|worker|verify")
	}
	mode := args[0]
	switch mode {
	case "serve", "verify":
	case "worker":
		return errors.New("worker mode is not implemented yet: no job has been ported") // never pretend to run jobs
	default:
		return fmt.Errorf("unknown mode %q", mode)
	}
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("configuration: %w", err)
	}
	if cfg.MigrationsDir == "" {
		return errors.New("configuration: SELLRIGHT_MIGRATIONS_DIR is required (the folder holding meta/_journal.json)")
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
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
	if mode == "verify" {
		return nil
	}
	return serve(ctx, cfg, db, log)
}

func serve(ctx context.Context, cfg config.Config, db *tenancy.DB, log *slog.Logger) error {
	s := server.New(cfg, log, db)
	h := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 65 * time.Second}
	ln, err := net.Listen("tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)))
	if err != nil {
		return err
	}
	log.Info("api listening", "addr", ln.Addr().String(), "env", cfg.Env)
	failed := make(chan error, 1)
	go func() { failed <- h.Serve(ln) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	// Shutdown order: stop admitting, drain in-flight requests, then (deferred in run) close the pools.
	log.Info("draining", "timeout", cfg.ShutdownTimeout.String())
	s.StopAdmitting()
	drain, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout*8/10)
	defer cancel()
	if err := h.Shutdown(drain); err != nil {
		_ = h.Close()
		return fmt.Errorf("shutdown forced after the drain timeout: %w", err)
	}
	log.Info("shutdown complete")
	return nil
}
