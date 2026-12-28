package adminsettings

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/bucket"
	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The secret access key of a store's bucket, as store_secret names it.
const (
	storageProvider = secrets.Provider("s3")
	storageMode     = "default"
	storageField    = "secretAccessKey"
	storageDeadline = 30 * time.Second
	settleTries     = 5
)

var (
	storageHost = regexp.MustCompile(`^https://[a-z0-9]([a-z0-9.-]*[a-z0-9])?\.[a-z]{2,}$`) // no port, no path, no address
	bucketName  = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	regionName  = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)
	accessKey   = regexp.MustCompile(`^[A-Za-z0-9_-]{8,128}$`)

	uploadOrigin = regexp.MustCompile(`^https://[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?$`)
	settle       = 2 * time.Second // tests do not wait
)

// savedStorage is the store's bucket, or nil.
func savedStorage(cfg obj) *reqin.Object {
	saved, ok := reqin.Parse(adminreq.Value(cfg, "storage"), reqin.Shape(field("endpoint", reqin.String()), field("region", reqin.String()), field("bucket", reqin.String()),
		field("accessKeyId", reqin.String()), field("verifiedAt", reqin.Optional(reqin.String()))))
	if !ok {
		return nil
	}
	return saved
}

// StorageSettings is GET /v1/admin/storage/settings.
func (s *Service) StorageSettings() adminreq.Handler {
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		_, cfg, err := s.configOf(c)
		if err != nil {
			return err
		}
		var configured bool
		var mark any
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			configured, err = adminreq.Exists(ctx, tx, "select 1 from store_secret where store_id = $1 and provider = $2 and mode = $3 and field = $4 and last4 <> ''",
				tx.StoreID(), string(storageProvider), storageMode, storageField)
			if err != nil {
				return err
			}
			var id, path string
			err = tx.QueryRow(ctx, "select a.id::text, a.path from store s join asset a on a.store_id = s.id and a.id::text = s.config->'watermark'->>'assetId' where s.id = $1", tx.StoreID()).Scan(&id, &path)
			if tenancy.NoRows(err) {
				return nil
			}
			mark = obj{kv("assetId", id), kv("path", path)}
			return err
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("config", savedStorage(cfg)), kv("secretConfigured", configured), kv("watermark", mark)})
	})
}

// SetWatermark is PUT /v1/admin/storage/watermark: the picture that is put on new gallery pictures, or null for none. Pictures that are
// already there keep what they have.
func (s *Service) SetWatermark() adminreq.Handler {
	return s.desk.Route(managing("", reqin.Shape(field("assetId", reqin.Nullable(reqin.String(reqin.UUID()))))), func(c *call) error {
		id := strings.ToLower(c.Body.Text("assetId"))
		if _, err := s.configs.Edit(c.Context(), c.Store.StoreID, adminreq.Edit{
			Before: func(ctx context.Context, tx *tenancy.Tx) error {
				if id == "" {
					return nil
				}
				there, err := adminreq.Exists(ctx, tx, "select 1 from asset where id = $1 for key share", id) // it cannot be deleted before this commits
				if err == nil && !there {
					return refuse(http.StatusNotFound, "asset not found")
				}
				return err
			},
			Change: func(cfg obj) obj {
				if id == "" {
					return adminreq.Set(cfg, "watermark", nil)
				}
				return adminreq.Set(cfg, "watermark", obj{kv("assetId", id)})
			},
			Record: record(c, "settings_update", func(_, _ obj) obj { return obj{kv("section", "watermark"), kv("assetId", id)} }),
		}); err != nil {
			return err
		}
		return c.OK(done())
	})
}

// SetStorageSettings is PUT /v1/admin/storage/settings. Only an owner may: whoever holds the bucket holds the originals.
func (s *Service) SetStorageSettings() adminreq.Handler {
	text := func(most int64) reqin.Type { return reqin.String(reqin.Max(most)) }
	in := editing("", nil, reqin.Shape(field("endpoint", text(253)), field("region", reqin.Optional(text(40))), field("bucket", text(63)), field("accessKeyId", text(128)),
		field("secretAccessKey", reqin.Optional(text(512)))))
	in.May = append(in.May, adminreq.Owner)
	return s.desk.Route(in, func(c *call) error {
		clean := func(name string) string { return strings.TrimSpace(c.Body.Text(name)) }
		endpoint, region, name, id, secret := strings.TrimSuffix(strings.ToLower(clean("endpoint")), "/"), clean("region"), clean("bucket"), clean("accessKeyId"), clean("secretAccessKey")
		if region == "" {
			region = "auto" // what Cloudflare R2 calls its only region
		}
		bad := func(name, why string) error { return coded(http.StatusBadRequest, "VALIDATION_ERROR", name, why) }
		switch {
		case !storageHost.MatchString(endpoint):
			return bad("endpoint", "The endpoint must look like https://storage.example.com, without a port or a path")
		case !bucketName.MatchString(name):
			return bad("bucket", "This is not a bucket name")
		case !regionName.MatchString(region):
			return bad("region", "This is not a region")
		case !accessKey.MatchString(id):
			return bad("accessKeyId", "This is not an access key ID")
		}
		switch _, err := s.Outbound.AssertSafe(c.Context(), endpoint+"/"); {
		case errors.Is(err, outbound.ErrUnresolved):
			return bad("endpoint", "The endpoint could not be resolved")
		case err != nil:
			return bad("endpoint", "The endpoint must not point to a private, local or internal address")
		}
		// Untested again: verifiedAt goes.
		if err := s.keepStorage(c, obj{kv("endpoint", endpoint), kv("region", region), kv("bucket", name), kv("accessKeyId", id)}, endpoint, name, secret); err != nil {
			return err
		}
		return c.OK(done())
	})
}

// keepStorage saves a bucket as an owner. Without a secret the one that is saved stays.
func (s *Service) keepStorage(c *call, saved obj, endpoint, name, secret string) error {
	_, err := s.configs.Edit(c.Context(), c.Store.StoreID, adminreq.Edit{
		Before: ownersOnly(c),
		Change: func(cfg obj) obj { return adminreq.Set(cfg, "storage", saved) },
		Record: record(c, "settings_update", func(_, _ obj) obj { return obj{kv("section", "storage"), kv("endpoint", endpoint), kv("bucket", name)} }),
		After: func(ctx context.Context, tx *tenancy.Tx) error {
			if secret == "" {
				return nil
			}
			if err := s.seal(ctx, tx, c, storageProvider, storageMode, storageField, secret, nil); err != nil {
				return err
			}
			return s.auditSecret(ctx, tx, c, storageProvider, storageMode, storageField, secret)
		},
	})
	return err
}

// ConnectR2 is POST /v1/admin/storage/r2: one Cloudflare key becomes a private bucket that works. The key itself is not kept, only the
// R2 access key that follows from it. Nothing is saved unless the bucket has passed the test.
func (s *Service) ConnectR2() adminreq.Handler {
	in := editing("", nil, reqin.Shape(field("token", reqin.String(reqin.Max(512))), field("bucket", reqin.String(reqin.Max(63))), field("origin", reqin.String(reqin.Max(300))),
		field("account", reqin.Optional(reqin.String(reqin.Max(32))))))
	in.May = append(in.May, adminreq.Owner)
	return s.desk.Route(in, func(c *call) error {
		bad := func(name, why string) error { return coded(http.StatusBadRequest, "VALIDATION_ERROR", name, why) }
		token, name, origin := secrets.Secret(strings.TrimSpace(c.Body.Text("token"))), strings.TrimSpace(c.Body.Text("bucket")), c.Body.Text("origin")
		switch {
		case !cloudflareKey.MatchString(token.Reveal()):
			return bad("token", "This is not a Cloudflare API token")
		case !cache.ShelfName(name):
			return bad("bucket", "A bucket name has 3 to 63 small letters, digits and hyphens")
		case !uploadOrigin.MatchString(origin):
			return bad("origin", "The admin's address must start with https://")
		}
		made, among, wrong := s.Cache.Shelve(c.Context(), token, c.Body.Text("account"), name, origin)
		if wrong != "" {
			return bad("token", wrong)
		}
		if len(among) > 0 {
			choose := make([]obj, len(among))
			for i, a := range among {
				choose[i] = obj{kv("id", a.ID), kv("name", a.Name)}
			}
			return c.OK(obj{kv("connected", false), kv("accounts", choose)})
		}
		started := s.now()
		b := bucket.Bucket{Endpoint: made.Endpoint, Region: "auto", Name: made.Bucket, AccessKey: made.AccessKey, Secret: made.Secret, HTTP: s.storage, Now: s.now}
		for tries := 1; ; tries++ {
			if wrong = tryBucket(c.Context(), b, "sellright-connection-test/"+rand.Text()); wrong == "" {
				break
			}
			if tries == settleTries { // a new key or bucket takes a moment to be known everywhere
				return bad("token", wrong)
			}
			select {
			case <-time.After(settle):
			case <-c.Context().Done():
				return c.Context().Err()
			}
		}
		if err := s.keepStorage(c, obj{kv("endpoint", b.Endpoint), kv("region", b.Region), kv("bucket", b.Name), kv("accessKeyId", b.AccessKey), kv("verifiedAt", jsval.ISO(started))},
			b.Endpoint, b.Name, b.Secret.Reveal()); err != nil {
			return err
		}
		return c.OK(obj{kv("connected", true), kv("bucket", b.Name), kv("made", made.Made)})
	})
}

func (s *Service) open(ctx context.Context, tx *tenancy.Tx, saved *reqin.Object) (bucket.Bucket, error) {
	key, err := secrets.Resolve(ctx, tx, s.Key, secrets.Scope{Provider: storageProvider, Mode: storageMode, Field: storageField}, "")
	return bucket.Bucket{Endpoint: saved.Text("endpoint"), Region: saved.Text("region"), Name: saved.Text("bucket"), AccessKey: saved.Text("accessKeyId"), Secret: key.Value, HTTP: s.storage, Now: s.now}, err
}

// Bucket opens the store's bucket. It is nil until one is saved and has passed the test with the settings it has now.
func (s *Service) Bucket(ctx context.Context, storeID string) (found *bucket.Bucket, err error) {
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		raw, err := config(ctx, tx)
		if err != nil {
			return err
		}
		v, err := reqin.Decode(raw)
		if err != nil {
			return err
		}
		saved := savedStorage(adminreq.Object(v))
		if saved == nil || saved.Text("verifiedAt") == "" {
			return nil
		}
		b, err := s.open(ctx, tx, saved)
		if err == nil && b.Secret != "" {
			found = &b
		}
		return err
	})
	return found, err
}

// TestStorage is POST /v1/admin/storage/settings/test. It writes a small object, reads it back, asks for it without a signature and
// removes it. The answer names a kind of failure, never what the other side said.
func (s *Service) TestStorage() adminreq.Handler {
	return s.desk.Route(adminreq.Input{May: []adminreq.May{adminreq.Manage}}, func(c *call) error {
		started := s.now()
		_, cfg, err := s.configOf(c)
		if err != nil {
			return err
		}
		saved := savedStorage(cfg)
		if saved == nil {
			return c.OK(obj{kv("working", false), kv("error", "No storage settings saved yet")})
		}
		var b bucket.Bucket
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) { b, err = s.open(ctx, tx, saved); return err }); err != nil {
			return err
		}
		if b.Secret == "" {
			return c.OK(obj{kv("working", false), kv("error", "No secret access key saved yet")})
		}
		if wrong := tryBucket(c.Context(), b, "sellright-connection-test/"+rand.Text()); wrong != "" {
			return c.OK(obj{kv("working", false), kv("error", wrong)})
		}
		if _, err := s.configs.Edit(c.Context(), c.Store.StoreID, adminreq.Edit{Change: func(now obj) obj {
			current := savedStorage(now)
			if current == nil || current.Text("endpoint") != b.Endpoint || current.Text("region") != b.Region || current.Text("bucket") != b.Name || current.Text("accessKeyId") != b.AccessKey {
				return now // changed while the test ran, so it says nothing about them
			}
			return adminreq.Set(now, "storage", adminreq.Set(adminreq.Object(adminreq.Value(now, "storage")), "verifiedAt", jsval.ISO(started)))
		}}); err != nil {
			return err
		}
		return c.OK(obj{kv("working", true)})
	})
}

// tryBucket returns what is wrong with a bucket, or "".
func tryBucket(ctx context.Context, b bucket.Bucket, key string) (wrong string) {
	ctx, cancel := context.WithTimeout(ctx, storageDeadline)
	defer cancel()
	say := func(doing string, err error) string {
		switch {
		case errors.Is(err, bucket.ErrDenied):
			return "The storage service refused the access key while " + doing + ". It needs to read, write and delete objects in this bucket"
		case errors.Is(err, bucket.ErrBucket):
			return "This bucket does not exist"
		}
		return "The storage service did not answer as expected while " + doing
	}
	data := []byte("SellRight writes this object to test the connection and removes it again.\n")
	if err := b.Put(ctx, key, "text/plain", data); err != nil {
		return say("writing", err)
	}
	defer func() { // whatever happened, the object goes; a failure to remove it is a finding of its own
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storageDeadline)
		defer cancel()
		if err := b.Delete(ctx, key); err != nil && wrong == "" {
			wrong = say("deleting", err)
		}
	}()
	switch back, err := b.Get(ctx, key); {
	case err != nil:
		return say("reading", err)
	case !bytes.Equal(back, data):
		return "The storage service returned something else than what was written"
	}
	switch public, err := b.Public(ctx, key); {
	case err != nil:
		return say("checking that strangers cannot read", err)
	case public:
		return "Anyone can read this bucket. Originals need a private one"
	}
	return ""
}
