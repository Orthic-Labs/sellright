package admincatalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/bucket"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/pictures"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// A store with a bucket keeps the untouched file of every picture there, and nobody but staff can reach it. In public are only versions
// for the web, webEdge pixels at most. The browser sends the file to the bucket itself: StartUpload hands out a link for one object of
// one size, FinishUpload reads the object and makes the picture.
const (
	maxOriginal  = 100 << 20
	webEdge      = 2048
	linkLife     = 15 * time.Minute
	downloadLife = 5 * time.Minute
	finishTime   = 90 * time.Second // a proxy in front gives up at about 100 s
	sweepBatch   = 200
	checkBatch   = 100
)

var (
	originalEnding = regexp.MustCompile(`^\.[a-z0-9]{1,5}$`)

	errExpired = coded(http.StatusConflict, "UPLOAD_EXPIRED", "", "this upload has expired; send the file again")
	errTaken   = coded(http.StatusConflict, "ORIGINAL_IN_USE", "key", "this file is the original of another picture, or is about to be removed")
	errStorage = coded(http.StatusBadGateway, "STORAGE_UNAVAILABLE", "", "the picture storage did not answer as expected; try again, or test the connection in the storage settings")
	errPartial = coded(http.StatusConflict, "UPLOAD_INCOMPLETE", "", "the file did not arrive completely; send it again")
)

// original is a file in the bucket that becomes the original of a picture.
type original struct {
	id, key, sha256 string

	// Of a file that was in the bucket before: it has no row yet.
	place, name string
	bytes       int64
}

// bucketOf is the store's bucket, or nil: then uploads work without one.
func (s *Service) bucketOf(ctx context.Context, storeID string) (*bucket.Bucket, error) {
	if s.Bucket == nil {
		return nil, nil
	}
	return s.Bucket(ctx, storeID)
}

// expect notes a file before it is sent, so that one which never becomes a picture is found and removed.
func (s *Service) expect(ctx context.Context, st *auth.StoreAccess, b *bucket.Bucket, name string, size int64) (original, error) {
	o := original{id: newUUID()}
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	name = jsval.Slice(name[strings.LastIndexAny(name, `/\`)+1:], 200)
	o.key = "originals/" + st.Slug + "/" + s.nowMS().Format("2006-01") + "/" + o.id
	if ending := strings.ToLower(path.Ext(name)); originalEnding.MatchString(ending) {
		o.key += ending
	}
	return o, s.DB.WithStore(ctx, st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, "insert into asset_original (id, store_id, place, object_key, name, bytes, delete_after) values ($1, $2, $3, $4, $5, $6, now() + interval '1 day')",
			o.id, tx.StoreID(), b.Place(), o.key, name, size)
		return err
	})
}

// StartUpload is POST /v1/admin/assets/uploads. Without a bucket it answers {"direct":false}: the file goes to POST /v1/admin/assets.
func (s *Service) StartUpload() Handler {
	return s.route(writing("", reqin.Shape(field("name", reqin.String(reqin.Max(1000))), field("size", reqin.Int(reqin.AtLeast(1))))), func(c *call) error {
		b, err := s.bucketOf(c.Context(), c.st.StoreID)
		if err != nil {
			return err
		}
		if b == nil {
			return c.ok(obj{kv("direct", false)})
		}
		size := c.body.Int("size")
		if size > maxOriginal {
			return refuse(http.StatusRequestEntityTooLarge, "max 100MB")
		}
		o, err := s.expect(c.Context(), c.st, b, c.body.Text("name"), size)
		if err != nil {
			return err
		}
		const kind = "application/octet-stream" // whatever it is, nobody opens it as a page
		link, err := b.Link(http.MethodPut, o.key, linkLife, http.Header{"Content-Type": {kind}, "Content-Length": {strconv.FormatInt(size, 10)}}, url.Values{})
		if err != nil {
			return err
		}
		return c.ok(obj{kv("direct", true), kv("id", o.id), kv("url", link), kv("contentType", kind)})
	})
}

// FinishUpload is POST /v1/admin/assets/uploads/{id}/finish. It answers only behind AdmitUpload. Asked again it gives the same picture.
func (s *Service) FinishUpload() Handler {
	in := writing("id", reqin.Shape(field("alt", reqin.Optional(reqin.String(reqin.Max(1000)))), field("watermark", reqin.Optional(reqin.Bool()))))
	in.id = uuidParam
	return s.route(in, func(c *call) error {
		if c.Request.Context().Value(admitted{}) == nil {
			return errors.New("an upload is finished without AdmitUpload")
		}
		ctx, cancel := context.WithTimeout(c.Context(), finishTime)
		defer cancel()
		o := original{id: c.id}
		var place string
		var size int64
		var open bool
		var made *asset
		if err := s.DB.WithStore(ctx, c.st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
			var id *string
			err := tx.QueryRow(ctx, "select asset_id::text, place, object_key, bytes, coalesce(delete_after > now(), false) from asset_original where id = $1", c.id).Scan(&id, &place, &o.key, &size, &open)
			if tenancy.NoRows(err) {
				return errMissing
			}
			if err != nil || id == nil {
				return err
			}
			made = &asset{id: *id}
			return tx.QueryRow(ctx, "select path, width, height, alt from asset where id = $1", *id).Scan(&made.path, &made.width, &made.height, &made.alt)
		}); err != nil {
			return found(err, "upload not found")
		}
		if made != nil {
			return c.ok(made.answer())
		}
		b, err := s.bucketOf(ctx, c.st.StoreID)
		if err != nil {
			return err
		}
		if !open || b == nil || b.Place() != place {
			return errExpired
		}
		image, err := s.fetch(ctx, c, b, &o, size)
		if err != nil {
			return err
		}
		if made, err = s.publish(ctx, c.st, image, c.body.Text("alt"), &o); err != nil {
			return err
		}
		return c.ok(made.answer())
	})
}

// ImportOriginal is POST /v1/admin/assets/import: a picture of a file that is in the bucket already. The file stays where it is and becomes
// the original. The same file again gives the same picture, and a failure leaves nothing behind. It answers only behind AdmitUpload.
func (s *Service) ImportOriginal() Handler {
	in := writing("", reqin.Shape(field("key", reqin.String(reqin.Min(1), reqin.Max(1024))), field("alt", reqin.Optional(reqin.String(reqin.Max(1000)))), field("watermark", reqin.Optional(reqin.Bool()))))
	in.may = append(in.may, auth.RequireManage)
	return s.route(in, func(c *call) error {
		if c.Request.Context().Value(admitted{}) == nil {
			return errors.New("an original is imported without AdmitUpload")
		}
		ctx, cancel := context.WithTimeout(c.Context(), finishTime)
		defer cancel()
		b, err := s.bucketOf(ctx, c.st.StoreID)
		if err != nil {
			return err
		}
		if b == nil {
			return coded(http.StatusConflict, "NO_STORAGE", "", "connect and test a bucket first")
		}
		o := original{id: newUUID(), key: c.body.Text("key"), place: b.Place()}
		o.name = jsval.Slice(path.Base(o.key), 200)
		made := &asset{}
		err = s.DB.WithStore(ctx, c.st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
			return tx.QueryRow(ctx, "select a.id::text, a.path, a.width, a.height, a.alt from asset_original o join asset a on a.id = o.asset_id where o.place = $1 and o.object_key = $2", o.place, o.key).
				Scan(&made.id, &made.path, &made.width, &made.height, &made.alt)
		})
		if err == nil {
			return c.ok(made.answer())
		}
		if !tenancy.NoRows(err) {
			return err
		}
		switch about, err := b.Head(ctx, o.key); {
		case errors.Is(err, bucket.ErrMissing):
			return refuse(http.StatusNotFound, "there is no such file in the bucket")
		case err != nil:
			s.Log.Error("an original could not be looked up", "err", err)
			return errStorage
		case about.Size > maxOriginal:
			return refuse(http.StatusRequestEntityTooLarge, "max 100MB")
		default:
			o.bytes = about.Size
		}
		image, err := s.fetch(ctx, c, b, &o, o.bytes)
		if err != nil {
			return err
		}
		if made, err = s.publish(ctx, c.st, image, c.body.Text("alt"), &o); err != nil {
			return err
		}
		return c.ok(made.answer())
	})
}

// CheckOriginals is POST /v1/admin/assets/originals/check. It looks for the originals of up to checkBatch pictures, by id from after on, and
// names those that are not in the bucket or have another size. next is where to go on, or null.
func (s *Service) CheckOriginals() Handler {
	type picture struct {
		AssetID string `json:"assetId"`
		Path    string `json:"path"`
		Name    string `json:"name"`
		Reason  string `json:"reason"` // missing, size or other-bucket

		place, key string
		bytes      int64
	}
	in := writing("", reqin.Shape(field("after", reqin.Nullish(reqin.String(reqin.UUID())))))
	in.may = append(in.may, auth.RequireManage)
	return s.route(in, func(c *call) error {
		b, err := s.bucketOf(c.Context(), c.st.StoreID)
		if err != nil {
			return err
		}
		if b == nil {
			return coded(http.StatusConflict, "NO_STORAGE", "", "connect and test a bucket first")
		}
		after := c.body.Text("after")
		if after == "" {
			after = "00000000-0000-0000-0000-000000000000"
		}
		var list []picture
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			list, err = scan(ctx, tx, func(p *picture) []any { return []any{&p.AssetID, &p.Path, &p.Name, &p.place, &p.key, &p.bytes} },
				"select a.id::text, a.path, o.name, o.place, o.object_key, o.bytes from asset_original o join asset a on a.id = o.asset_id where a.id > $1 order by a.id limit $2", after, checkBatch)
			return err
		}); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(c.Context(), finishTime)
		defer cancel()
		failed := make([]error, len(list))
		slots := make(chan struct{}, 8)
		var all sync.WaitGroup
		for i := range list {
			p := &list[i]
			if p.place != b.Place() {
				p.Reason = "other-bucket"
				continue
			}
			slots <- struct{}{}
			all.Go(func() {
				defer func() { <-slots }()
				about, err := b.Head(ctx, p.key)
				switch {
				case errors.Is(err, bucket.ErrMissing):
					p.Reason = "missing"
				case err != nil:
					failed[i] = err
				case about.Size != p.bytes:
					p.Reason = "size"
				}
			})
		}
		all.Wait()
		if err := errors.Join(failed...); err != nil { // no answer says nothing about a file
			s.Log.Error("originals could not be checked", "err", err)
			return errStorage
		}
		var next *string
		if len(list) == checkBatch {
			next = &list[len(list)-1].AssetID
		}
		return c.ok(obj{kv("checked", len(list)), kv("wrong", slices.DeleteFunc(slices.Clone(list), func(p picture) bool { return p.Reason == "" })), kv("next", next)})
	})
}

// OriginalLink is POST /v1/admin/assets/{id}/original-link: an address that downloads the original for a few minutes. Only an owner gets one.
func (s *Service) OriginalLink() Handler {
	in := writing("id", nil)
	in.id, in.may = uuidParam, append(in.may, auth.RequireOwner)
	return s.route(in, func(c *call) error {
		var place, key, name string
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			err := tx.QueryRow(ctx, "select place, object_key, name from asset_original where asset_id = $1", c.id).Scan(&place, &key, &name)
			if tenancy.NoRows(err) {
				return errMissing
			}
			return err
		}); err != nil {
			return found(err, "this picture has no original in the bucket")
		}
		b, err := s.bucketOf(c.Context(), c.st.StoreID)
		if err != nil {
			return err
		}
		if b == nil || b.Place() != place {
			return coded(http.StatusConflict, "OTHER_STORAGE", "", "the original is in a bucket that this store no longer uses")
		}
		if name == "" {
			name = path.Base(key)
		}
		link, err := b.Link(http.MethodGet, key, downloadLife, nil, url.Values{"response-content-disposition": {"attachment; filename*=UTF-8''" + strings.ReplaceAll(url.QueryEscape(name), "+", "%20")}})
		if err != nil {
			return err
		}
		return c.ok(obj{kv("url", link), kv("name", name)})
	})
}

// watermark reads the picture that the store chose as its mark; nil without one. One that is gone is an error: nobody wants to find out
// later that a gallery went public without it.
func (s *Service) watermark(ctx context.Context, storeID string) ([]byte, error) {
	var chosen, at *string
	if err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "select config->'watermark'->>'assetId', (select path from asset where id::text = config->'watermark'->>'assetId') from store where id = $1", tx.StoreID()).Scan(&chosen, &at)
	}); err != nil || chosen == nil {
		return nil, err
	}
	if at != nil && filepath.IsLocal(*at) {
		if data, err := os.ReadFile(filepath.Join(s.AssetDir, *at)); err == nil && len(data) > 0 {
			return data, nil
		}
	}
	return nil, coded(http.StatusConflict, "WATERMARK_MISSING", "", "the watermark's file is missing; choose it again in the storage settings")
}

type counter int64

func (n *counter) Write(p []byte) (int, error) { *n += counter(len(p)); return len(p), nil }

// fetch makes the web versions of an object while it arrives: the engine never holds the whole file.
func (s *Service) fetch(ctx context.Context, c *call, b *bucket.Bucket, o *original, size int64) (_ WebP, err error) {
	web := Web{Edge: webEdge}
	if c.body.Flag("watermark") {
		if web.Mark, err = s.watermark(ctx, c.st.StoreID); err != nil {
			return WebP{}, err
		}
	}
	in, out := io.Pipe()
	sum, arrived := sha256.New(), counter(0)
	copied := make(chan error, 1)
	go func() {
		err := b.Copy(ctx, o.key, io.MultiWriter(out, sum, &arrived), size)
		_ = out.CloseWithError(err)
		copied <- err
	}()
	image, err := s.Images.Reencode(ctx, in, web)
	_ = in.Close() // the converter may have ended early; the copy ends with it
	switch copyErr := <-copied; {
	case errors.Is(copyErr, bucket.ErrMissing):
		return WebP{}, errPartial
	case copyErr != nil && !errors.Is(copyErr, io.ErrClosedPipe):
		s.Log.Error("an original could not be read", "err", copyErr)
		return WebP{}, errStorage
	case copyErr == nil && int64(arrived) != size:
		return WebP{}, errPartial
	case err != nil:
		return WebP{}, codecRefusal(err)
	case copyErr != nil:
		return WebP{}, fmt.Errorf("a picture was made of a part of its file: %w", copyErr)
	}
	o.sha256 = hex.EncodeToString(sum.Sum(nil))
	return image, nil
}

// keep puts a file that came through the engine into the bucket.
func (s *Service) keep(ctx context.Context, st *auth.StoreAccess, b *bucket.Bucket, raw []byte) (*original, error) {
	o, err := s.expect(ctx, st, b, "", int64(len(raw)))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, finishTime)
	defer cancel()
	if err := b.Put(ctx, o.key, "application/octet-stream", raw); err != nil {
		s.Log.Error("an original could not be stored", "err", err)
		return nil, errStorage
	}
	sum := sha256.Sum256(raw)
	o.sha256 = hex.EncodeToString(sum[:])
	return &o, nil
}

// attach makes o the original of a picture, in the transaction that creates the picture.
func (o *original) attach(ctx context.Context, tx *tenancy.Tx, asset string) error {
	if o.place != "" { // it may be the original of a picture that was deleted a while ago
		n, err := tx.Exec(ctx, `insert into asset_original as o (id, store_id, asset_id, place, object_key, name, bytes, sha256) values ($1, $2, $3, $4, $5, $6, $7, $8)
			on conflict (place, object_key) do update set asset_id = excluded.asset_id, sha256 = excluded.sha256, bytes = excluded.bytes, delete_after = null where o.asset_id is null and o.delete_after > now()`,
			o.id, tx.StoreID(), asset, o.place, o.key, o.name, o.bytes, o.sha256)
		if err == nil && n != 1 {
			return errTaken
		}
		return err
	}
	n, err := tx.Exec(ctx, "update asset_original set asset_id = $1, sha256 = $2, delete_after = null where id = $3 and asset_id is null and delete_after > now()", asset, o.sha256, o.id)
	if err == nil && n != 1 {
		return errExpired
	}
	return err
}

// detachOriginal lets go of a picture's original. The file stays for 30 days: until then a restored backup still finds it.
func detachOriginal(ctx context.Context, tx *tenancy.Tx, asset string) error {
	_, err := tx.Exec(ctx, "update asset_original set asset_id = null, delete_after = now() + interval '30 days' where asset_id = $1", asset)
	return err
}

// SweepOriginals removes the files of unfinished uploads and of pictures deleted long ago. The row goes last: a file that could not be
// removed is tried again. Nothing can claim a row past its date.
func (s *Service) SweepOriginals(ctx context.Context, storeID string) (removed int, err error) {
	type file struct{ id, key string }
	var due []file
	b, err := s.bucketOf(ctx, storeID)
	if err != nil || b == nil {
		return 0, err
	}
	if err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		due, err = scan(ctx, tx, func(f *file) []any { return []any{&f.id, &f.key} },
			"select id::text, object_key from asset_original where asset_id is null and delete_after < now() and place = $1 order by delete_after, id limit $2", b.Place(), sweepBatch)
		return err
	}); err != nil {
		return 0, err
	}
	for _, f := range due {
		one, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := b.Delete(one, f.key)
		cancel()
		if err != nil {
			return removed, fmt.Errorf("an original could not be removed: %w", err)
		}
		if err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
			_, err := tx.Exec(ctx, "delete from asset_original where id = $1 and asset_id is null and delete_after < now()", f.id)
			return err
		}); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// asset is a row of the table, as the upload routes answer it.
type asset struct {
	id, path      string
	width, height *int64
	alt           *string
}

func (a *asset) answer() obj {
	return obj{kv("id", a.id), kv("path", a.path), kv("url", "/assets/"+a.path), kv("width", a.width), kv("height", a.height), kv("alt", a.alt)}
}

// files are the public files of a picture, by their place below ASSET_DIR.
func files(key string, image WebP) map[string][]byte {
	out := map[string][]byte{key: image.Data}
	for preset, data := range image.Smaller {
		out[pictures.File(key, preset)] = data
	}
	return out
}
