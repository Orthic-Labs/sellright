package adminsystem

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

func item(ok bool, yes, no string) obj {
	detail := no
	if ok {
		detail = yes
	}
	return obj{kv("ok", ok), kv("detail", detail)}
}

// paymentsLiveVerified: a live method that passed its connection test, or one that the server's configuration holds.
func (s *Service) paymentsLiveVerified(storeID string, raw json.RawMessage, cfg obj) bool {
	for _, p := range [][2]string{{"stripe", "live"}, {"nmi", "live"}, {"sezzle", "production"}} {
		if jsval.Truthy(adminreq.At(cfg, "payments", p[0], p[1], "verifiedAt")) {
			return true
		}
		if p[0] == "stripe" {
			if s.Stripe.Live.SecretKey != "" {
				return true
			}
			continue
		}
		if _, err := s.Accounts.Selected(storeID, gateway.Method(p[0]), raw); err == nil {
			return true
		}
	}
	return false
}

// Checklist is GET /v1/admin/system/checklist. Any role of the store may read it.
func (s *Service) Checklist() adminreq.Handler {
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		var raw json.RawMessage
		var product, shipping bool
		var tax int64
		var kit *time.Time
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			if err = tx.QueryRow(ctx, "select coalesce(config, '{}'), coalesce(tax_rate, 0) from store where id = $1", tx.StoreID()).Scan(&raw, &tax); err != nil {
				return err
			}
			if product, err = adminreq.Exists(ctx, tx, "select 1 from product where store_id = $1 and status = 'active' limit 1", tx.StoreID()); err != nil {
				return err
			}
			shipping, err = adminreq.Exists(ctx, tx, "select 1 from shipping_method where store_id = $1 limit 1", tx.StoreID())
			return err
		}); err != nil {
			return err
		}
		if c.Admin.IsInstallationAdmin {
			if err := s.DB.WithoutStore(c.Context(), func(ctx context.Context, tx *tenancy.Tx) error {
				return tx.QueryRow(ctx, "select recovery_kit_downloaded_at from admin_user where id = $1", c.Admin.ID).Scan(&kit)
			}); err != nil && !tenancy.NoRows(err) {
				return err
			}
		}
		v, err := reqin.Decode(raw)
		if err != nil {
			return err
		}
		cfg := adminreq.Object(v)
		emailOK := s.SMTPHost != "" || jsval.Truthy(adminreq.At(cfg, "email", "verifiedAt"))
		hostnames, _ := adminreq.Value(cfg, "hostnames").([]any)
		domain := obj{kv("ok", true), kv("detail", "Manual — no domain automation yet; configure DNS/TLS yourself")}
		if len(hostnames) > 0 {
			domain = obj{kv("ok", true), kv("detail", "Hostname configured")}
		}
		return c.OK(obj{
			kv("products", item(product, "At least one active product", "No active products yet")),
			kv("domain", domain),
			kv("payments", item(s.paymentsLiveVerified(c.Store.StoreID, raw, cfg), "A live payment method is verified", "No live payment method has passed Test connection yet")),
			kv("email", item(emailOK, "Email delivery verified", "Send a test email to verify")),
			kv("shippingAndTax", item(shipping || tax > 0, "Shipping or tax is configured", "No shipping method or tax rate configured yet")),
			kv("recoveryKit", item(kit != nil, "Downloaded", "Not downloaded yet")),
			kv("offSiteBackup", item(jsval.Truthy(adminreq.At(cfg, "checklist", "offsiteBackupConfirmed")), "Confirmed by owner", "Not yet confirmed — see: sellright backup --offsite")),
		})
	})
}

// ConfirmOffsiteBackup is PATCH /v1/admin/system/checklist/offsite-backup-confirmed. Backups are the host's; the API cannot see
// them, so this is the owner's word, recorded.
func (s *Service) ConfirmOffsiteBackup() adminreq.Handler {
	in := adminreq.Input{Body: reqin.Shape(field("confirmed", reqin.Bool())), May: []adminreq.May{adminreq.Write}}
	return s.desk.Route(in, func(c *call) error {
		confirmed := c.Body.Flag("confirmed")
		_, err := s.configs.Edit(c.Context(), c.Store.StoreID, adminreq.Edit{
			Change: func(cfg obj) obj {
				return adminreq.Set(cfg, "checklist", adminreq.Set(adminreq.Object(adminreq.Value(cfg, "checklist")), "offsiteBackupConfirmed", confirmed))
			},
			Record: func(ctx context.Context, tx *tenancy.Tx, _, _ obj) error {
				return c.Audit(ctx, tx, "store", tx.StoreID(), "checklist-offsite-backup-confirmed", nil)
			},
		})
		if err != nil {
			return err
		}
		return c.OK(obj{kv("ok", true)})
	})
}
