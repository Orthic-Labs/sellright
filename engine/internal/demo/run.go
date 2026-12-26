package demo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/compose"
	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/migrations"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const cleanupEvery = time.Minute

var errNoOutbound = errors.New("Outbound HTTP is disabled in the isolated demo")

// disableOutbound replaces the transport every client without one of its own uses, and every clone of it.
func disableOutbound() {
	http.DefaultTransport = &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return nil, errNoOutbound }}
}

// Run is `sellright-engine demo`: the isolated hosted demo, until a signal ends it.
func Run(ctx context.Context, environ []string, log *slog.Logger) error {
	e, err := loadEnvironment(environ, osReadFile)
	if err != nil {
		return err
	}
	if err := refuse(e); err != nil {
		return err
	}
	disableOutbound()
	signals, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	d, closeAll, err := open(ctx, e, log)
	if err != nil {
		return err
	}
	defer closeAll()
	port := e["DEMO_PORT"]
	if port == "" {
		port = "4310"
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(d.bindHost, port))
	if err != nil {
		return err
	}
	server := &http.Server{Handler: d, ReadTimeout: 15 * time.Second, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 65 * time.Second}
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(ln) }()
	log.Info("Interactive isolated demo ready", "addr", ln.Addr().String())
	tick := time.NewTicker(cleanupEvery)
	defer tick.Stop()
	for {
		select {
		case err := <-failed:
			return err
		case <-tick.C:
			// Readiness fails closed while cleanup does.
			err := d.clean(signals)
			if d.cleanupFailed.Store(err != nil); err != nil {
				log.Error("Demo cleanup failed", "err", err)
			}
		case <-signals.Done():
			end, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return server.Shutdown(end)
		}
	}
}

// open checks the database and builds the engine and the demo around it.
func open(ctx context.Context, e environment, log *slog.Logger) (_ *Demo, _ func(), err error) {
	root, err := filepath.Abs(e["DEMO_ROOT"])
	if err != nil {
		return nil, nil, err
	}
	demoDir := filepath.Join(root, "deploy", "demo")
	if _, err := os.Stat(filepath.Join(demoDir, "demo-admin.js")); err != nil {
		return nil, nil, errors.New("DEMO_ROOT: must name the repository (deploy/demo/demo-admin.js is not under it)")
	}
	cfg, err := config.FromLookup(e.lookup)
	if err != nil {
		return nil, nil, fmt.Errorf("configuration: %w", err)
	}
	// The wrapper is the only way in: no test override of the role check is honoured.
	db, err := tenancy.Open(ctx, cfg, log)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if err != nil {
			db.Close()
		}
	}()
	if _, err := migrations.Verify(ctx, db, cfg.MigrationsDir); err != nil {
		var pending *migrations.PendingError
		if errors.As(err, &pending) {
			log.Error("Demo not started. Apply migrations first: sellright-engine migrate, with the owner's DATABASE_URL")
		}
		return nil, nil, err
	}
	assetDir := e["ASSET_DIR"]
	if assetDir == "" {
		assetDir = "var/assets"
	}
	if assetDir, err = filepath.Abs(assetDir); err != nil {
		return nil, nil, err
	}
	go seedAssets(ctx, e, demoDir, assetDir, log) // takes half a minute at the very first start; the demo answers meanwhile
	if err := db.AssertUnprivileged(ctx); err != nil {
		return nil, nil, err
	}
	if err := assertDatabaseName(ctx, db); err != nil {
		return nil, nil, err
	}
	bind := e["DEMO_BIND_HOST"]
	if _, set := e["DEMO_BIND_HOST"]; !set {
		bind = "127.0.0.1"
	}
	port := e["SELLRIGHT_STOREFRONT_PORT"]
	if port == "" {
		port = "4311"
	}
	if n, ok := jsnum.Number(port); !ok || n < 1 || n > 65535 {
		return nil, nil, errors.New("SELLRIGHT_STOREFRONT_PORT: invalid value")
	}
	d := &Demo{db: db, log: log, assetDir: assetDir, demoDir: demoDir, adminRoot: filepath.Join(root, "packages", "admin", "dist-demo"),
		storefront: net.JoinHostPort("127.0.0.1", port), now: time.Now, functions: manifestFunctions(filepath.Join(root, "packages", "storefront", "dist-demo", "q-manifest.json"), log),
		// Its own transport: the storefront is the one place the demo may call, and encodings pass through untouched.
		proxy: &http.Transport{DisableCompression: true, MaxIdleConnsPerHost: 16, DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext}}
	if err := d.ensureBaseline(ctx); err != nil {
		return nil, nil, err
	}
	if _, err := d.assertDatabase(ctx); err != nil {
		return nil, nil, err
	}
	app, err := compose.New(ctx, cfg, db, log, compose.Extensions{})
	if err != nil {
		return nil, nil, fmt.Errorf("configuration: %w", err)
	}
	closeAll := func() {
		end, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		app.Close(end)
		db.Close()
	}
	d.api, d.settlement, d.changed = app.Server.Handler(), app.Settlement(), app.StoreChanged
	if err := d.clean(ctx); err != nil {
		closeAll()
		return nil, nil, err
	}
	if d.bindHost, err = demoBindHost(bind); err != nil {
		closeAll()
		return nil, nil, err
	}
	return d, closeAll, nil
}

// assertDatabaseName asks the server which database this is: the URL alone is not proof.
func assertDatabaseName(ctx context.Context, db *tenancy.DB) error {
	var name string
	err := db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "SELECT current_database()").Scan(&name)
	})
	if err == nil && name != demoDatabase {
		err = errors.New("Isolated demo configuration required")
	}
	return err
}

func manifestFunctions(path string, log *slog.Logger) map[string]bool {
	var manifest any
	raw, err := os.ReadFile(path)
	if err == nil {
		manifest, err = parseJSON(raw)
	}
	if err != nil {
		log.Error("Storefront q-manifest unreadable; no storefront server functions allowed", "err", err)
	}
	return storefrontFunctionHashes(manifest)
}

// seedAssets has generate-demo-assets.mjs draw the pictures that are missing. A
// failure leaves the placeholder icons and never stops the start.
func seedAssets(ctx context.Context, e environment, demoDir, assetDir string, log *slog.Logger) {
	var want []string
	for _, p := range seedProducts {
		want = append(want, "demo-seed/"+p.slug+".webp")
	}
	for _, g := range seedGalleries {
		for n := 1; n <= g.pictures; n++ {
			want = append(want, g.picture(n))
		}
	}
	missing := slices.ContainsFunc(want, func(path string) bool {
		_, err := os.Stat(filepath.Join(assetDir, path))
		return err != nil
	})
	if !missing {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", filepath.Join(demoDir, "generate-demo-assets.mjs"), assetDir)
	cmd.Env = []string{"PATH=" + e["PATH"], "HOME=" + e["HOME"]}
	if err := cmd.Run(); err != nil {
		log.Error("generate-demo-assets failed (non-fatal)", "err", err)
	}
}
