package compose

import (
	"context"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/turnstile"
	"github.com/Orthic-Labs/sellright/engine/internal/admincatalog"
	"github.com/Orthic-Labs/sellright/engine/internal/adminsettings"
	"github.com/Orthic-Labs/sellright/engine/internal/affiliate"
	"github.com/Orthic-Labs/sellright/engine/internal/bucket"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/fulfilment"
	shipping "github.com/Orthic-Labs/sellright/engine/internal/fulfilment/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/imagecodec"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/marketing"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/server"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/warehouse"
)

// backOffice holds the parts behind the admin routes that others need too: the jobs run the shipments and the warehouse, and
// the server puts the upload's admission in front of its guard.
type backOffice struct {
	ships     *fulfilment.Service
	depot     *warehouse.Service
	depotLink *warehouse.Config // nil: no warehouse is connected
	uploads   func(http.Handler) http.Handler
	originals func(ctx context.Context, storeID string) (removed int, err error)
}

const (
	codecTimeout  = 30 * time.Second
	codecArrival  = time.Minute // of a large original from the store's bucket
	defaultAssets = "var/assets"
	reviewedAfter = 10 // days until a shipment counts as delivered, unless JOBS_AUTO_DELIVER_DAYS says otherwise
)

// number reads a setting that is a number.
func (b *build) number(name string, def float64) float64 {
	if v, ok := jsnum.Number(b.text(name)); ok && b.text(name) != "" {
		return v
	}
	return def
}

// images runs this binary again for every picture. Its main must begin with imagecodec.Child.
func images() (admincatalog.ImageCodec, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return admincatalog.ExecCodec{Command: []string{self, imagecodec.Command}, Timeout: codecTimeout, Arrival: codecArrival}, nil
}

// contained keeps a client inside the sandbox: under NODE_ENV=test its connections, the encrypted ones too, go in the clear to
// the harness's receivers.
func (b *build) contained(c *http.Client) *http.Client {
	if b.cfg.Env != "test" {
		return c
	}
	to := b.text(testReceivers)
	if ip, _, err := net.SplitHostPort(to); err != nil || !net.ParseIP(ip).IsLoopback() {
		to = "127.0.0.1:1"
	}
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, to)
	}
	inside := *c
	inside.Transport = &http.Transport{DialContext: dial, DialTLSContext: dial}
	return &inside
}

// staff mounts what staff work with. It comes last: it uses the payments, the carts and the publisher.
func (b *build) staff() (err error) {
	if b.ships, err = fulfilment.New(fulfilment.Deps{DB: b.db, Locker: b.locker, Policies: b.host, Reservations: b.holds, Settlement: b.settle, Loyalty: b.points, Stripe: b.pay, Cart: b.carts,
		Mail: shipping.New(b.mail), Auth: b.sessions, StoreFor: b.storeFor, Limiter: b.limiter, ClientIP: b.clientIP, Log: b.log, StockChanged: b.stocked,
		DeliveredAfterDays: b.number("JOBS_AUTO_DELIVER_DAYS", reviewedAfter)}); err != nil {
		return err
	}
	b.depotLink = warehouse.ConfigFromLookup(b.cfg.Lookup)
	if b.depot, err = warehouse.New(b.depotLink, warehouse.Deps{DB: b.db, StoreBySlug: b.freshStore, Auth: b.sessions, HTTP: b.contained(warehouse.NewHTTPClient()), Shipments: b.ships, Log: b.log,
		StockChanged: b.stocked, ProductChanged: func(p events.ProductChange) { admincatalog.Announce(b.trigger, p) }}); err != nil {
		return err
	}
	assets := b.text("ASSET_DIR")
	if assets == "" {
		assets = defaultAssets
	}
	// The settings packages tell the other processes themselves; here only this one forgets.
	forget := func(slug string) { b.stores.Invalidate(slug, "") }
	pictures, err := images()
	if err != nil {
		return err
	}
	var settings *adminsettings.Service
	bucketOf := func(ctx context.Context, storeID string) (*bucket.Bucket, error) {
		return settings.Bucket(ctx, storeID)
	}
	goods, err := admincatalog.New(admincatalog.Deps{DB: b.db, Auth: b.sessions, Publish: b.trigger, Cache: b.edge, Loyalty: b.points, Mail: b.mail, Images: pictures, AssetDir: assets, Bucket: bucketOf, Limiter: b.limiter,
		ClientIP: b.clientIP, StoreChanged: forget, CacheAdminToken: secrets.Secret(b.text("CACHE_ADMIN_TOKEN")), IndexNow: b.contained(b.http).Do, Warehouse: b.depot.IssueCount, Log: b.log})
	if err != nil {
		return err
	}
	b.uploads, b.originals = goods.AdmitUpload, goods.SweepOriginals
	partners, err := affiliate.New(affiliate.Deps{DB: b.db, Auth: b.sessions, Limiter: b.limiter, ClientIP: b.clientIP, StoreBySlug: b.stores.BySlug, DefaultSlug: b.cfg.DevDefaultStoreSlug, Mail: b.mail})
	if err != nil {
		return err
	}
	_, o := b.hooks()
	outside, err := outbound.New(o)
	if err != nil {
		return err
	}
	campaigns, err := marketing.New(marketing.Deps{DB: b.db, Key: b.key, Auth: b.sessions, Cache: b.edge, Locker: b.locker, Loyalty: b.points, Credit: b.credits, Affiliates: partners, Outbound: outside, Limiter: b.limiter,
		ClientIP: b.clientIP, StoreFor: b.storeFor, Turnstile: turnstile.ConfigFromLookup(b.cfg.Lookup), HTTP: b.http, StoreChanged: forget, PublishReview: goods.PublishReview, RatingChanged: b.trigger.StockChanged,
		AppIDs: b.text("AASA_APP_IDS"), Log: b.log})
	if err != nil {
		return err
	}
	endpoint := gateway.TestEndpoint{Env: b.cfg.Env}
	if b.cfg.Env == "test" {
		endpoint.BaseURL = b.text(testProvider)
	}
	settings, err = adminsettings.New(adminsettings.Deps{DB: b.db, Auth: b.sessions, Cache: b.edge, Key: b.key, Accounts: b.accounts, Stripe: stripe.CredsFromEnv(b.cfg.Lookup), Endpoint: endpoint, Outbound: outside,
		Mail: b.mailer, Letters: b.letters(), Gate: b.gate, Limiter: b.limiter, ClientIP: b.clientIP, StoreChanged: forget, StorefrontURL: b.cfg.StorefrontURL, AdminURL: b.cfg.AdminPublicURL, SMTPHost: b.text("SMTP_HOST"), StorefrontDomains: b.text("SELLRIGHT_STOREFRONT_DOMAINS"), Log: b.log})
	if err != nil {
		return err
	}
	for _, set := range []map[string]server.Handler{b.ships.Routes(), b.depot.Routes(), goods.Routes(), partners.Routes(), campaigns.Routes(), settings.Routes()} {
		if err := b.add(set); err != nil {
			return err
		}
	}
	return nil
}

// freshStore reads a store's row past the cache: the warehouse must not work with settings that changed a moment ago.
func (b *build) freshStore(ctx context.Context, slug string) (*stores.Store, error) {
	return b.db.StoreBySlug(ctx, slug)
}
