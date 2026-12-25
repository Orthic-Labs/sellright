package admincatalog

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/pictures"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	maxImage = 10 << 20
	// UploadLimit is the body cap of POST /v1/admin/assets: one image and the form around it. The server's own cap is lower and
	// must leave this route alone.
	UploadLimit = maxImage + 256<<10
)

// WebP is a re-encoded image.
type WebP struct {
	Data          []byte
	Width, Height int64
	Smaller       map[string][]byte // by preset (package pictures)
}

// ImageError refuses an image with a status of its own: 413 too large, 415 not an image we take.
type ImageError struct {
	Status  int
	Message string
}

func (e *ImageError) Error() string { return e.Message }

// ImageCodec turns an upload into WebP at quality 85, upright and without its metadata, first page only. It takes jpeg, png, webp, avif and
// gif up to 16383 px per edge and 64 million pixels, judged from the header before anything is decoded, and refuses the rest,
// broken files included, with an *ImageError. web says what else happens to it.
type ImageCodec interface {
	Reencode(ctx context.Context, image io.Reader, web Web) (WebP, error)
}

// Web is how a picture whose original is kept elsewhere goes public. A longer edge than Edge is made smaller; 0 keeps the size. Mark is a
// picture to put on it.
type Web struct {
	Edge int
	Mark []byte
}

// ExecCodec runs a program per image, so that a decoder crash or a decompression bomb ends that process and not the engine. The
// program reads the image from standard input and writes one line of JSON, {"width":w,"height":h} followed by the WebP bytes, with
// "sizes" [{"preset":p,"bytes":n}] the bytes of each smaller version after them, or
// {"status":415,"message":"..."}. It gets two arguments for a Web: the edge and the length of the mark, whose bytes come before those of the
// image. Arrival is added to Timeout for a picture with an edge, which may
// still be on its way.
type ExecCodec struct {
	Command          []string
	Timeout, Arrival time.Duration
}

func (x ExecCodec) Reencode(ctx context.Context, image io.Reader, web Web) (WebP, error) {
	args, limit := x.Command[1:], x.Timeout
	if web.Edge > 0 {
		args, limit = append(slices.Clone(args), strconv.Itoa(web.Edge), strconv.Itoa(len(web.Mark))), limit+x.Arrival
		image = io.MultiReader(bytes.NewReader(web.Mark), image)
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, x.Command[0], args...)
	cmd.Stdin, cmd.WaitDelay = image, time.Second   // a picture that never arrives must not hold a program that has ended
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")} // the decoder reads untrusted bytes; it gets no secrets
	out, err := cmd.Output()
	if err != nil {
		return WebP{}, fmt.Errorf("image codec: %w", err)
	}
	line, data, _ := bytes.Cut(out, []byte("\n"))
	var head struct {
		Width, Height int64
		Status        int
		Message       string
		Sizes         []struct {
			Preset string
			Bytes  int
		}
	}
	if err := json.Unmarshal(line, &head); err != nil {
		return WebP{}, fmt.Errorf("image codec: %w", err)
	}
	if head.Status != 0 {
		return WebP{}, &ImageError{head.Status, head.Message}
	}
	smaller := map[string][]byte{}
	for _, s := range slices.Backward(head.Sizes) {
		at := len(data) - s.Bytes
		if s.Bytes <= 0 || at <= 0 {
			return WebP{}, errors.New("image codec: a size is cut short")
		}
		smaller[s.Preset], data = data[at:], data[:at]
	}
	if len(data) == 0 {
		return WebP{}, errors.New("image codec: no image")
	}
	return WebP{data, head.Width, head.Height, smaller}, nil
}

var (
	partHeader = regexp.MustCompile(`^form-data; name="([^"]*)"(; filename)?`)
	urlEncoded = regexp.MustCompile(`(?i)^application/x-www-form-urlencoded(;|$)`)

	errForm = httpx.NewError(http.StatusBadRequest, "INVALID_JSON", "request body is not valid JSON") // the source's answer to any body it cannot parse
)

func badField(name string) error {
	return coded(http.StatusBadRequest, "VALIDATION_ERROR", name, "invalid request")
}

// imageForm reads the fields "file" and "alt". Names and types the client claims for the file are ignored: neither reaches the
// disk or decides what the file is.
func imageForm(r *http.Request) (image []byte, alt string, err error) {
	header, _ := auth.Header(r, "Content-Type")
	kind, params, err := mime.ParseMediaType(header)
	if kind != "multipart/form-data" || err != nil {
		if strings.HasPrefix(strings.ToLower(header), "multipart/form-data") {
			return nil, "", errForm
		}
		if header != "" && !urlEncoded.MatchString(header) {
			return nil, "", httpx.NewError(http.StatusUnsupportedMediaType, "BAD_REQUEST", "bad request")
		}
		return nil, "", badField("file")
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, "", err
	}
	if !bytes.HasPrefix(body, []byte("--"+params["boundary"])) {
		return nil, "", errForm
	}
	files, alts, altFile := 0, 0, false
	for form := multipart.NewReader(bytes.NewReader(body), params["boundary"]); ; {
		part, err := form.NextRawPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "", errForm
		}
		m := partHeader.FindStringSubmatch(part.Header.Get("Content-Disposition"))
		if m == nil {
			return nil, "", errForm
		}
		data, err := io.ReadAll(part)
		if err != nil {
			return nil, "", errForm
		}
		switch {
		case m[1] == "file" && m[2] != "":
			files++
			image = data
		case m[1] == "file":
			files += 2 // text is not a file
		case m[1] == "alt":
			alts++
			alt, altFile = strings.ToValidUTF8(string(data), "�"), altFile || m[2] != ""
		}
	}
	if files != 1 {
		return nil, "", badField("file")
	}
	if alts > 1 || altFile {
		return nil, "", badField("alt")
	}
	return image, alt, nil
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0F|0x40, b[8]&0x3F|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

var errTooLarge = refuse(http.StatusRequestEntityTooLarge, "max 10MB")

type admitted struct{}

// AdmitUpload goes in front of the agent guard and of anything that reads a body. It checks the credentials, the size the
// client declares and the free slot of an image upload before a byte of it is read, and holds the slot until the file and its
// row are in place, or the file is gone again. Other requests pass.
func (s *Service) AdmitUpload(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		at := auth.RequestPath(r)
		if r.Method != http.MethodPost || at != "/v1/admin/assets" && at != "/v1/admin/assets/import" && (!strings.HasPrefix(at, "/v1/admin/assets/uploads/") || !strings.HasSuffix(at, "/finish")) {
			next.ServeHTTP(w, r)
			return
		}
		if err := s.mayUpload(r); err != nil {
			httpx.Fail(w, r, s.Log, false, err)
			return
		}
		select {
		case s.upload <- struct{}{}:
			defer func() { <-s.upload }()
		default:
			e := httpx.NewError(http.StatusServiceUnavailable, "", "image processing busy; retry shortly")
			e.RetryAfter = time.Second
			httpx.WriteError(w, r, e)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, UploadLimit)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), admitted{}, true)))
	})
}

func (s *Service) mayUpload(r *http.Request) error {
	admin, _, err := s.Auth.RequireAdmin(r)
	if err != nil {
		return err
	}
	st, err := auth.RequireStore(admin, r)
	if err != nil {
		return err
	}
	if err := auth.RequireWrite(st); err != nil {
		return err
	}
	if n, _ := strconv.ParseInt(r.Header.Get("Content-Length"), 10, 64); max(n, r.ContentLength) > maxImage {
		return errTooLarge
	}
	return nil
}

// Upload is POST /v1/admin/assets. It answers only behind AdmitUpload.
func (s *Service) Upload() Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		if r.Context().Value(admitted{}) == nil {
			return errors.New("the image upload is served without AdmitUpload")
		}
		admin, _, err := s.Auth.RequireAdmin(r)
		if err != nil {
			return err
		}
		st, err := auth.RequireStore(admin, r)
		if err != nil {
			return err
		}
		raw, alt, err := imageForm(r)
		if err != nil {
			return err
		}
		if len(raw) > maxImage {
			return errTooLarge
		}
		b, err := s.bucketOf(r.Context(), st.StoreID)
		if err != nil {
			return err
		}
		var web Web
		if b != nil {
			web.Edge = webEdge
		}
		image, err := s.Images.Reencode(r.Context(), bytes.NewReader(raw), web)
		if err != nil {
			return codecRefusal(err)
		}
		var kept *original
		if b != nil {
			if kept, err = s.keep(r.Context(), st, b, raw); err != nil {
				return err
			}
		}
		made, err := s.publish(r.Context(), st, image, alt, kept)
		if err != nil {
			return err
		}
		return httpx.WriteJSON(w, http.StatusCreated, made.answer())
	}
}

func codecRefusal(err error) error {
	var refused *ImageError
	if errors.As(err, &refused) {
		return refuse(refused.Status, refused.Message)
	}
	return err
}

// publish stores the files of a picture and its row, with its original if there is one.
func (s *Service) publish(ctx context.Context, st *auth.StoreAccess, image WebP, alt string, from *original) (*asset, error) {
	a := &asset{id: newUUID(), path: st.Slug + "/" + s.nowMS().Format("2006-01") + "/" + newUUID() + ".webp", width: &image.Width, height: &image.Height}
	if alt = jsval.Slice(jsnum.Trim(alt), 1000); alt != "" {
		a.alt = &alt
	}
	made := files(a.path, image)
	err := s.store(made)
	if err == nil {
		err = s.DB.WithStore(ctx, st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
			if _, err := tx.Exec(ctx, "insert into asset (id, store_id, type, path, width, height, alt) values ($1, $2, 'image', $3, $4, $5, $6)", a.id, tx.StoreID(), a.path, a.width, a.height, a.alt); err != nil || from == nil {
				return err
			}
			return from.attach(ctx, tx, a.id)
		})
	}
	if err != nil {
		for name := range made {
			_ = os.Remove(filepath.Join(s.AssetDir, name)) // the first error is the one to report
		}
		return nil, err
	}
	return a, nil
}

func (s *Service) store(files map[string][]byte) error {
	for name, data := range files {
		file := filepath.Join(s.AssetDir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(file, data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// Assets is GET /v1/admin/assets.
func (s *Service) Assets() Handler {
	type row struct {
		ID        string  `json:"id"`
		Path      string  `json:"path"`
		Width     *int64  `json:"width"`
		Height    *int64  `json:"height"`
		Alt       *string `json:"alt"`
		CreatedAt string  `json:"createdAt"`
		URL       string  `json:"url"`

		at time.Time
	}
	return s.route(input{query: page(50)}, func(c *call) error {
		var rows []row
		var total int64
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			limit, offset := c.window()
			if rows, err = scan(ctx, tx, func(r *row) []any { return []any{&r.ID, &r.Path, &r.Width, &r.Height, &r.Alt, &r.at} },
				"select id::text, path, width, height, alt, created_at from asset order by created_at, id limit $1 offset $2", limit, offset); err != nil {
				return err
			}
			return tx.QueryRow(ctx, "select count(*)::int from asset").Scan(&total)
		}); err != nil {
			return err
		}
		for i := range rows {
			rows[i].CreatedAt, rows[i].URL = jsval.ISO(rows[i].at), "/assets/"+rows[i].Path
		}
		return c.ok(obj{kv("items", rows), kv("total", total)})
	})
}

// DeleteAsset is DELETE /v1/admin/assets/{id}. An image still in use stays. The file goes only after the row is gone for good.
func (s *Service) DeleteAsset() Handler {
	return s.route(writing("id", nil), func(c *call) error {
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			var path string
			var uses int64
			err := tx.QueryRow(ctx, `select path, (select count(*) from product where featured_asset_id = $1) + (select count(*) from product_asset where asset_id = $1)
				+ (select count(*) from variant_asset where asset_id = $1) + (select count(*) from collection where image_asset_id = $1) + (select count(*) from collection_asset where asset_id = $1)
				+ (select count(*) from blog_post where featured_asset_id = $1)
				+ (select count(*) from store where id = asset.store_id and config->'watermark'->>'assetId' = asset.id::text) from asset where id = $1`, c.id).Scan(&path, &uses)
			if tenancy.NoRows(err) {
				return errMissing
			}
			if err != nil {
				return err
			}
			if uses > 0 {
				return refuse(http.StatusConflict, "asset is referenced by a product/variant/collection; remove the reference first")
			}
			if err := detachOriginal(ctx, tx, c.id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "delete from asset where id = $1", c.id); err != nil {
				return err
			}
			tx.AfterCommit(func() {
				if filepath.IsLocal(path) { // an imported path must not reach outside the folder
					for _, name := range append(pictures.All(path), path) {
						_ = os.Remove(filepath.Join(s.AssetDir, name))
					}
				}
			})
			return nil
		}); err != nil {
			return found(err, "asset not found")
		}
		return c.ok(done)
	})
}
