package adminsystem

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
)

// Reports describes the running process. The two answers hold install-wide facts (paths, database identity, secret fingerprints,
// job state), which is why both routes want an installation administrator who also owns the store.
type Reports interface {
	// BuildInfo is the build identity of the running artifact.
	BuildInfo(ctx context.Context) (obj, error)
	// EffectiveConfig is the config/v1 projection for one store. Secrets appear only as fingerprints.
	EffectiveConfig(ctx context.Context, store *auth.StoreAccess) (any, error)
}

// Build reads the build identity from the artifact's directory: BUILD-INFO.json and drizzle/meta/_journal.json. Without the
// first file the build is null, never a guess.
type Build struct {
	Root          string // the package root, with a trailing slash in the TypeScript engine; either works here
	EngineVersion string
	Node          string // the runtime's version, as `process.version` words it
	Plugins       []string
}

func (b Build) file(name string) (raw []byte, found bool, err error) {
	raw, err = os.ReadFile(filepath.Join(b.Root, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	return raw, err == nil, err
}

// BuildInfo is collectBuildInfo.
func (b Build) BuildInfo(context.Context) (obj, error) {
	var build any
	if raw, found, err := b.file("BUILD-INFO.json"); err != nil {
		return nil, err
	} else if found {
		var f struct {
			SHA   *string `json:"sha"`
			Dirty any     `json:"dirty"`
			Time  *string `json:"time"`
			Node  any     `json:"node"`
		}
		// A file that does not parse, or lacks a sha or time, is no build.
		if json.Unmarshal(raw, &f) == nil && f.SHA != nil && f.Time != nil {
			node, _ := f.Node.(string)
			build = obj{kv("sha", *f.SHA), kv("dirty", f.Dirty == true), kv("time", *f.Time), kv("node", node)}
		}
	}
	var sum, head any
	if raw, found, err := b.file("drizzle/meta/_journal.json"); err != nil {
		return nil, err
	} else if found {
		var j struct {
			Entries []struct {
				Tag string `json:"tag"`
			} `json:"entries"`
		}
		if err := json.Unmarshal(raw, &j); err != nil {
			return nil, err
		}
		h := sha256.Sum256(raw)
		sum = hex.EncodeToString(h[:])
		if n := len(j.Entries); n > 0 {
			head = j.Entries[n-1].Tag
		}
	}
	plugins := append([]string{}, b.Plugins...)
	return obj{kv("engine", obj{kv("name", "@sellright/api"), kv("version", b.EngineVersion)}), kv("build", build), kv("node", b.Node), kv("migrationJournalSha256", sum),
		kv("migrationHead", head), kv("plugins", plugins)}, nil
}

// BuildInfo is GET /v1/admin/system/build-info.
func (s *Service) BuildInfo() adminreq.Handler {
	return s.signedIn(nil, func(w http.ResponseWriter, r *http.Request, _ *reqin.Object, admin *auth.AdminPrincipal, _ string) error {
		st, err := s.installationOwner(admin, r)
		_ = st
		if err != nil {
			return err
		}
		out, err := s.Reports.BuildInfo(r.Context())
		if err != nil {
			return err
		}
		return httpx.WriteJSON(w, http.StatusOK, out)
	})
}

// installationOwner: an installation administrator, then the store, then its owner, in the order of the TypeScript routes.
func (s *Service) installationOwner(admin *auth.AdminPrincipal, r *http.Request) (*auth.StoreAccess, error) {
	if err := auth.RequireInstallationAdmin(admin); err != nil {
		return nil, err
	}
	st, err := auth.RequireStore(admin, r)
	if err != nil {
		return nil, err
	}
	return st, auth.RequireOwner(st)
}

// EffectiveConfig is GET /v1/admin/system/effective-config.
func (s *Service) EffectiveConfig() adminreq.Handler {
	return s.signedIn(nil, func(w http.ResponseWriter, r *http.Request, _ *reqin.Object, admin *auth.AdminPrincipal, _ string) error {
		st, err := s.installationOwner(admin, r)
		if err != nil {
			return err
		}
		out, err := s.Reports.EffectiveConfig(r.Context(), st)
		if err != nil {
			return err
		}
		return httpx.WriteJSON(w, http.StatusOK, out)
	})
}
