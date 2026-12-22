package adminsystem

import (
	"context"
	"net/http"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

func writeOK(w http.ResponseWriter) error {
	return httpx.WriteJSON(w, http.StatusOK, obj{kv("ok", true)})
}

// RecoveryKit is GET /v1/admin/system/recovery-kit. This answer holds the master key, so it is for the installation
// administrator alone, in a session that proved the password under the current epoch moments ago. The key is not logged and not
// audited: the audit row says only that the kit was taken.
func (s *Service) RecoveryKit() adminreq.Handler {
	return s.signedIn(nil, func(w http.ResponseWriter, r *http.Request, _ *reqin.Object, admin *auth.AdminPrincipal, _ string) error {
		if err := auth.RequireInstallationAdmin(admin); err != nil {
			return err
		}
		if err := s.Auth.RequireStepUpEpoch(admin); err != nil {
			return err
		}
		key := jsnum.Trim(s.MasterKey)
		if key == "" {
			return refuse(http.StatusServiceUnavailable, "SELLRIGHT_MASTER_KEY is not configured on this server")
		}
		ctx := r.Context()
		if err := s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
			_, err := tx.Exec(ctx, "update admin_user set recovery_kit_downloaded_at = $2 where id = $1", admin.ID, s.nowMS())
			return err
		}); err != nil {
			return err
		}
		if err := s.installationAudit(ctx, admin, "recovery_kit_download"); err != nil {
			return err
		}
		var kitID any
		if s.RecoveryKitID != nil {
			kitID = *s.RecoveryKitID
		}
		return httpx.WriteJSON(w, http.StatusOK, obj{kv("kitId", kitID), kv("generatedAt", jsval.ISO(s.nowMS())), kv("masterKeyPresent", true), kv("masterKey", key),
			kv("note", "Store this offline, away from this server. It is required to restore this install and is never re-derivable. Off-site backups are encrypted with a key derived from it.")})
	})
}
