// Package releases is POST /v1/admin/apps/releases: publishing an app release and the files it offers for download. A
// deployment may add policies (which apps and channels are accepted, a machine credential tied to one store, a check of the
// body); this repository adds none, and then any signed-in staff member with the releases permission publishes any app.
// This is TypeScript's releases/release-registration.ts and registration-policy.ts.
package releases

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Route is the pattern this package serves. No policy can take it over.
const Route = "POST /v1/admin/apps/releases"

// Policy is what one deployment adds for the apps it claims.
type Policy struct {
	// Name identifies the policy in a startup error.
	Name string
	// Apps are the claimed app keys; nil claims every app. Once any policy exists, an app none claims is refused.
	Apps []string
	// Channels are the accepted channels; nil accepts any.
	Channels []string
	// Credential lets a release pipeline publish these apps into one store without a staff session; nil: none.
	Credential *Credential
	// RepointArtifacts moves an artifact key that another release holds to this one. Without it the old row stays.
	RepointArtifacts bool
	// Validate checks or normalises the body; an error (or a panic) is answered as an invalid payload, without its text.
	// The returned body is written; its AppKey must be the one received.
	Validate func(ctx context.Context, body Body, by Publisher) (Body, error)
}

// Credential is a bearer token known by its SHA-256 only.
type Credential struct {
	SHA256    string // 64 hexadecimal digits, either case
	StoreSlug string
}

// Publisher says who sends the body that Validate checks.
type Publisher struct {
	StoreID string
	Service bool // the policy's credential, not a staff session
}

// Body is a release as received.
type Body struct {
	AppKey, Version, Channel string
	Platform                 *string
	// Manifest is the release's document as JSON text. A body without one is refused; null cannot be written.
	Manifest  json.RawMessage
	Artifacts []Artifact
	// Sent is the whole body received, with the fields this route does not know.
	Sent json.RawMessage
}

// Artifact is one downloadable file of a release.
type Artifact struct {
	Key, Path string
	SHA256    *string
	SizeBytes *int64
}

var sha256Hex = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// Check refuses a set of policies that could answer one request two ways. A process does not start with one.
func Check(policies []Policy) error {
	for _, p := range policies {
		if c := p.Credential; c != nil && (!sha256Hex.MatchString(c.SHA256) || c.StoreSlug == "") {
			return fmt.Errorf("plugin %q: invalid release service credential (needs 64-hex sha256 and storeSlug)", p.Name)
		}
		if p.Apps != nil && len(p.Apps) == 0 {
			return fmt.Errorf("plugin %q: release registration claims an empty app list", p.Name)
		}
	}
	for i, a := range policies {
		for _, b := range policies[i+1:] {
			hit := ""
			if a.Apps == nil || b.Apps == nil {
				hit = "(catch-all)"
			} else if n := slices.IndexFunc(a.Apps, func(app string) bool { return slices.Contains(b.Apps, app) }); n >= 0 {
				hit = a.Apps[n]
			}
			if hit != "" {
				return fmt.Errorf("release registration conflict: plugins %q and %q both claim app %s", a.Name, b.Name, hit)
			}
			if a.Credential != nil && b.Credential != nil && strings.EqualFold(a.Credential.SHA256, b.Credential.SHA256) {
				return fmt.Errorf("release registration conflict: plugins %q and %q share a service credential", a.Name, b.Name)
			}
		}
	}
	return nil
}

// Deps is what the route needs.
type Deps struct {
	DB       *tenancy.DB
	Auth     *auth.Service
	Stores   func(ctx context.Context, slug string) (*stores.Store, error) // for a credential's store
	Policies []Policy
	Now      func() time.Time // nil: the clock
}

type Service struct{ Deps }

// New checks the policies.
func New(d Deps) (*Service, error) {
	if err := Check(d.Policies); err != nil {
		return nil, err
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	d.Policies = slices.Clone(d.Policies)
	return &Service{d}, nil
}

// The schema in two parts: the source refuses a body without a manifest, between the fields before it and those after.
var (
	leading = []reqin.Field{
		{Name: "appKey", Type: reqin.String(reqin.Min(1))},
		{Name: "version", Type: reqin.String(reqin.Min(1))},
		{Name: "channel", Type: reqin.Default(reqin.String(), "stable")},
		{Name: "platform", Type: reqin.Nullish(reqin.String())},
	}
	head   = reqin.Shape(leading...)
	schema = reqin.Shape(append(slices.Clip(leading),
		reqin.Field{Name: "manifest", Type: reqin.Any()},
		reqin.Field{Name: "artifacts", Type: reqin.Optional(reqin.Array(reqin.Shape(
			reqin.Field{Name: "artifactKey", Type: reqin.String(reqin.Min(1))},
			reqin.Field{Name: "path", Type: reqin.String(reqin.Min(1))},
			reqin.Field{Name: "sha256", Type: reqin.Nullish(reqin.String())},
			reqin.Field{Name: "sizeBytes", Type: reqin.Nullish(reqin.Int(reqin.Positive()))},
		)))})...)
)

// finite is the value as JSON.stringify can write it: a number no float holds becomes null.
func finite(v any) any {
	switch x := v.(type) {
	case float64:
		if math.IsInf(x, 0) || math.IsNaN(x) {
			return nil
		}
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = finite(e)
		}
		return out
	case *reqin.Object:
		out := jsval.Fields{}
		for _, k := range x.Keys() {
			out.Add(k, finite(x.Value(k)))
		}
		return out
	}
	return v
}

func has(v any, name string) bool {
	o, ok := v.(*reqin.Object)
	return ok && o.Has(name)
}

// read checks the body. It comes before the credentials, as in the other engine, so that a malformed one is named first.
func read(r *http.Request) (Body, error) {
	sent, err := io.ReadAll(r.Body)
	if err != nil {
		return Body{}, err
	}
	parse := func(t reqin.Type) (*reqin.Object, error) {
		r.Body = io.NopCloser(bytes.NewReader(sent))
		return reqin.Body(r, t)
	}
	if _, err := parse(head); err != nil {
		return Body{}, err
	}
	// The first part passed, so the body is an object, or nothing at all, which names no appKey and did not pass.
	if v, _ := reqin.Decode(bytes.TrimPrefix(sent, []byte("\xEF\xBB\xBF"))); !has(v, "manifest") {
		return Body{}, adminreq.Coded(http.StatusBadRequest, "VALIDATION_ERROR", "manifest", "invalid request")
	}
	in, err := parse(schema)
	if err != nil {
		return Body{}, err
	}
	b := Body{AppKey: in.Text("appKey"), Version: in.Text("version"), Channel: in.Text("channel"), Platform: in.Ptr("platform")}
	if b.Manifest, err = jsonx.Marshal(finite(in.Value("manifest"))); err != nil {
		return Body{}, err
	}
	for _, v := range in.List("artifacts") {
		a := v.(*reqin.Object)
		art := Artifact{Key: a.Text("artifactKey"), Path: a.Text("path"), SHA256: a.Ptr("sha256")}
		if n, ok := a.Value("sizeBytes").(int64); ok {
			art.SizeBytes = &n
		}
		b.Artifacts = append(b.Artifacts, art)
	}
	if len(sent) > 0 { // it decoded above
		b.Sent = json.RawMessage(bytes.TrimPrefix(sent, []byte("\xEF\xBB\xBF")))
	}
	return b, nil
}

var bearer = regexp.MustCompile(`(?i)^Bearer[` + jsval.SpaceClass + `]+(.+)$`)

// credential is the policy whose token the request carries.
func (s *Service) credential(r *http.Request) *Policy {
	header, _ := auth.Header(r, "Authorization")
	m := bearer.FindStringSubmatch(header)
	if m == nil {
		return nil
	}
	token := jsnum.Trim(m[1])
	if token == "" {
		return nil
	}
	sum := sha256.Sum256([]byte(token))
	for i := range s.Policies {
		if c := s.Policies[i].Credential; c != nil {
			if want, err := hex.DecodeString(c.SHA256); err == nil && subtle.ConstantTimeCompare(sum[:], want) == 1 {
				return &s.Policies[i]
			}
		}
	}
	return nil
}

func (s *Service) claiming(app string) *Policy {
	for i := range s.Policies {
		if p := &s.Policies[i]; p.Apps == nil || slices.Contains(p.Apps, app) {
			return p
		}
	}
	return nil
}

func invalid() error { return adminreq.Refuse(http.StatusBadRequest, "invalid release payload") }

func validate(ctx context.Context, p *Policy, body Body, by Publisher) (out Body, err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("the release check panicked")
		}
	}()
	return p.Validate(ctx, body, by)
}

// authenticate returns the store to publish into and, for a credential, its policy.
func (s *Service) authenticate(r *http.Request) (storeID string, with *Policy, err error) {
	if p := s.credential(r); p != nil {
		slug, sent := auth.Header(r, "x-store-slug")
		if !sent {
			slug = p.Credential.StoreSlug
		}
		if slug != p.Credential.StoreSlug {
			return "", nil, adminreq.Refuse(http.StatusForbidden, "release service token is restricted to "+p.Credential.StoreSlug)
		}
		st, err := s.Stores(r.Context(), p.Credential.StoreSlug)
		if err != nil {
			return "", nil, err
		}
		return st.ID, p, nil
	}
	admin, _, err := s.Auth.RequireAdmin(r)
	if err != nil {
		return "", nil, err
	}
	st, err := auth.RequireStore(admin, r)
	if err != nil {
		return "", nil, err
	}
	if err := auth.RequireWrite(st); err != nil {
		return "", nil, err
	}
	return st.StoreID, nil, auth.RequirePermission(st, "releases")
}

// Create publishes a release, or publishes it again with another manifest.
func (s *Service) Create(w http.ResponseWriter, r *http.Request) error {
	body, err := read(r)
	if err != nil {
		return err
	}
	storeID, with, err := s.authenticate(r)
	if err != nil {
		return err
	}
	policy := s.claiming(body.AppKey)
	switch {
	case len(s.Policies) > 0 && policy == nil, with != nil && policy != with:
		return invalid()
	case policy != nil && policy.Channels != nil && !slices.Contains(policy.Channels, body.Channel):
		return invalid()
	}
	if policy != nil && policy.Validate != nil {
		app := body.AppKey
		if body, err = validate(r.Context(), policy, body, Publisher{StoreID: storeID, Service: with != nil}); err != nil || body.AppKey != app {
			return invalid()
		}
	}
	if err := checkPaths(storeID, body.Artifacts); err != nil {
		return err
	}
	id, err := s.write(r.Context(), storeID, body, policy != nil && policy.RepointArtifacts)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, adminreq.Obj{adminreq.KV("id", id)})
}

// write stores the release and its artifacts in one transaction.
func (s *Service) write(ctx context.Context, storeID string, b Body, repoint bool) (id string, err error) {
	var manifest *string
	if text := string(bytes.TrimSpace(b.Manifest)); text != "" && text != "null" {
		manifest = &text
	}
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		at := s.Now().UTC().Truncate(time.Millisecond)
		if err := tx.QueryRow(ctx, `INSERT INTO app_release (store_id, app_key, version, channel, platform, manifest) VALUES ($1, $2, $3, $4, $5, $6::text::jsonb)
			ON CONFLICT (store_id, app_key, channel, platform, version) DO UPDATE SET manifest = $6::text::jsonb, published_at = $7 RETURNING id`,
			storeID, b.AppKey, b.Version, b.Channel, b.Platform, manifest, at).Scan(&id); err != nil {
			return err
		}
		if len(b.Artifacts) == 0 {
			return nil
		}
		keys, paths := make([]string, len(b.Artifacts)), make([]string, len(b.Artifacts))
		sums, sizes := make([]*string, len(b.Artifacts)), make([]*int64, len(b.Artifacts))
		for i, a := range b.Artifacts {
			keys[i], paths[i], sums[i], sizes[i] = a.Key, a.Path, a.SHA256, a.SizeBytes
		}
		// One statement, as in the other engine: a key sent twice is refused when it repoints and skipped when it does not.
		statement := `INSERT INTO download_artifact (store_id, app_release_id, artifact_key, path, sha256, size_bytes)
			SELECT $1, $2, a.key, a.path, a.sha256, a.size_bytes FROM unnest($3::text[], $4::text[], $5::text[], $6::bigint[]) AS a(key, path, sha256, size_bytes)
			ON CONFLICT DO NOTHING`
		if repoint {
			statement = `INSERT INTO download_artifact (store_id, app_release_id, artifact_key, path, sha256, size_bytes)
			SELECT $1, $2, a.key, a.path, a.sha256, a.size_bytes FROM unnest($3::text[], $4::text[], $5::text[], $6::bigint[]) AS a(key, path, sha256, size_bytes)
			ON CONFLICT (store_id, artifact_key) DO UPDATE SET app_release_id = excluded.app_release_id, path = excluded.path, sha256 = excluded.sha256, size_bytes = excluded.size_bytes`
		}
		_, err := tx.Exec(ctx, statement, storeID, id, keys, paths, sums, sizes)
		return err
	})
	return id, err
}

// Routes is the one route.
func (s *Service) Routes() map[string]adminreq.Handler {
	return map[string]adminreq.Handler{Route: adminreq.Public(s.Create)}
}
