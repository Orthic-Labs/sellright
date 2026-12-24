package adminsystem

import (
	"context"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/adminsettings"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Checklist is GET /v1/admin/system/checklist: the readiness that publishing goes by. Any role of the store may read it.
func (s *Service) Checklist() adminreq.Handler {
	ready := adminsettings.Readiness{DB: s.DB, Key: s.Key, Stripe: s.Stripe, Accounts: s.Accounts, SMTPHost: s.SMTPHost}
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		checks, err := ready.Checks(c)
		if err != nil {
			return err
		}
		return c.OK(adminsettings.Checklist(checks))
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
