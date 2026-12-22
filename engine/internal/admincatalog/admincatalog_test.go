package admincatalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/admincatalog/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func owner(t *testing.T) replay.Owner {
	c := testdb.Owner(t)
	return replay.Owner{Exec: func(sql string) error { _, err := c.Exec(context.Background(), sql); return err }, Texts: func(sql string) (out []string, err error) {
		rows, err := c.Query(context.Background(), sql)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return out, rows.Err()
	}}
}

// recorded answers with what the TypeScript engine's image library made of the same bytes.
type recorded struct{ world *replay.World }

func (r recorded) Reencode(_ context.Context, image []byte) (WebP, error) {
	x, ok := r.world.Images[fmt.Sprintf("%x", sha256.Sum256(image))]
	if !ok {
		return WebP{}, errors.New("an image the corpus does not hold")
	}
	if x.Status != 0 {
		return WebP{}, &ImageError{x.Status, x.Message}
	}
	return WebP{x.Data, x.Width, x.Height}, nil
}

func service(t *testing.T, db *tenancy.DB, w *replay.World) (*Service, *auth.Service) {
	none := func(string) (string, bool) { return "", false }
	config, err := auth.ConfigFromLookup(none)
	if err != nil {
		t.Fatal(err)
	}
	limits, err := ratelimit.ConfigFromLookup(none)
	if err != nil {
		t.Fatal(err)
	}
	quiet := slog.New(slog.DiscardHandler)
	edge, err := cache.New(context.Background(), db, cache.Config{StorefrontURL: "https://store.example.com", Token: "synthetic", Zone: "synthetic"}, quiet,
		cache.Options{TestEndpoint: w.Edge.URL + "/client/v4", TestBackoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	sessions := auth.New(config, db, quiet)
	s, err := New(Deps{DB: db, Auth: sessions, Publish: w, Cache: edge, Loyalty: loyalty.New(locks.New(db), func(context.Context, *tenancy.Tx, loyalty.PointsMail) error { return nil }),
		Mail: effects.Config{StorefrontURL: "https://store.example.com", SMTPFrom: "shop@default.example.com"}, Images: recorded{w}, AssetDir: w.AssetDir,
		Limiter: ratelimit.NewWithBackend(limits, ratelimit.NewMemory()), ClientIP: limits.ClientIP, StoreChanged: w.StoreChanged, CacheAdminToken: "synthetic-cache-admin-token-synthetic-cache", IndexNow: w.IndexNow, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	return s, sessions
}

// Every request was answered by the TypeScript engine over the same rows (testdata/README.md).
func TestMatchesTypeScript(t *testing.T) {
	db := testdb.Open(t, "6")
	replay.Run(t, "admincatalog.jsonl.gz", "ENGINE_ADMINCATALOG_CORPUS", owner(t), func(w *replay.World) (http.Handler, func()) {
		s, sessions := service(t, db, w)
		h, err := replay.Stack(s.Routes(), sessions, s.AdmitUpload)
		if err != nil {
			t.Fatal(err)
		}
		return h, s.Cache.Wait
	})
}

func TestExecCodec(t *testing.T) {
	run := func(script string) (WebP, error) {
		return ExecCodec{Command: []string{"sh", "-c", script}, Timeout: 2 * time.Second}.Reencode(t.Context(), []byte("image"))
	}
	if got, err := run(`printf '{"width":3,"height":4}\n'; cat`); err != nil || got.Width != 3 || got.Height != 4 || !bytes.Equal(got.Data, []byte("image")) {
		t.Errorf("got %+v, %v", got, err)
	}
	var refused *ImageError
	if _, err := run(`echo '{"status":415,"message":"no"}'`); !errors.As(err, &refused) || refused.Status != 415 || refused.Message != "no" {
		t.Errorf("refusal: %v", err)
	}
	for _, script := range []string{"exit 1", "echo nothing", `echo '{"width":1,"height":1}'`, "exec sleep 5"} {
		if got, err := run(script); err == nil || errors.As(err, &refused) {
			t.Errorf("%s: got %+v, %v", script, got, err)
		}
	}
	t.Setenv("SYNTHETIC_SECRET", "leak")
	if got, err := run(`printf '{}\n'; env`); err != nil || strings.Contains(string(got.Data), "leak") {
		t.Errorf("the decoder sees the environment: %s %v", got.Data, err)
	}
}

// ENGINE_IMAGE_CODEC names the package.json from which scripts/image-codec.mjs loads its library. The program must give the
// bytes the TypeScript engine stored.
func TestImageProgramMatchesTypeScript(t *testing.T) {
	library := os.Getenv("ENGINE_IMAGE_CODEC")
	if library == "" {
		t.Skip("ENGINE_IMAGE_CODEC is not set")
	}
	codec := ExecCodec{Command: []string{"node", "../../scripts/image-codec.mjs", library}, Timeout: 30 * time.Second}
	images := replay.Images(t, "admincatalog.jsonl.gz", "ENGINE_ADMINCATALOG_CORPUS")
	if len(images) < 10 {
		t.Fatalf("only %d images", len(images))
	}
	for _, x := range images {
		got, err := codec.Reencode(t.Context(), x.In)
		var refused *ImageError
		if errors.As(err, &refused) {
			got, err = WebP{}, nil
		} else {
			refused = &ImageError{}
		}
		if err != nil || !bytes.Equal(got.Data, x.Data) || got.Width != x.Width || got.Height != x.Height || refused.Status != x.Status || refused.Message != x.Message {
			t.Errorf("%d bytes in: got %dx%d %d bytes %v %v, want %dx%d %d bytes %d %s", len(x.In), got.Width, got.Height, len(got.Data), refused, err, x.Width, x.Height, len(x.Data), x.Status, x.Message)
		}
	}
}

type waiting struct{ entered, leave chan struct{} }

func (c waiting) Reencode(context.Context, []byte) (WebP, error) {
	c.entered <- struct{}{}
	<-c.leave
	return WebP{}, &ImageError{http.StatusUnsupportedMediaType, "unsupported image format"}
}

// staffed returns the routes for the owner of a new store.
func staffed(t *testing.T, db *tenancy.DB, slug string) (*Service, func(method, path, kind, body string) *httptest.ResponseRecorder) {
	c := testdb.Owner(t)
	id := testdb.Store(t, c, slug, "{}")
	if _, err := c.Exec(t.Context(), `WITH u AS (INSERT INTO admin_user (email) VALUES ('`+slug+`@example.com') RETURNING id), a AS (INSERT INTO admin_user_store (admin_user_id, store_id, role) SELECT id, '`+id+`', 'owner' FROM u)
		INSERT INTO session (admin_user_id, token_hash, expires_at) SELECT id, encode(sha256('`+slug+`'), 'hex'), '2099-01-01' FROM u`); err != nil {
		t.Fatal(err)
	}
	s, sessions := service(t, db, replay.NewWorld(t))
	h, err := replay.Stack(s.Routes(), sessions, s.AdmitUpload)
	if err != nil {
		t.Fatal(err)
	}
	return s, func(method, path, kind, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+slug)
		r.Header.Set("Content-Type", kind)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
}

func TestOnlyOneImageIsDecodedAtATime(t *testing.T) {
	s, send := staffed(t, testdb.Open(t, "4"), "admin-upload")
	codec := waiting{make(chan struct{}), make(chan struct{})}
	s.Images = codec
	const form = "--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a\"\r\n\r\nx\r\n--b--\r\n"
	upload := func() *httptest.ResponseRecorder {
		return send("POST", "/v1/admin/assets", "multipart/form-data; boundary=b", form)
	}
	first := make(chan int)
	go func() { first <- upload().Code }()
	<-codec.entered
	if w := upload(); w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "1" {
		t.Errorf("second upload: %d %v %s", w.Code, w.Header(), w.Body)
	}
	codec.leave <- struct{}{}
	if code := <-first; code != http.StatusUnsupportedMediaType {
		t.Errorf("first upload: %d", code)
	}
	go func() { <-codec.entered; codec.leave <- struct{}{} }()
	if w := upload(); w.Code != http.StatusUnsupportedMediaType {
		t.Errorf("the slot was not given back: %d", w.Code)
	}
}

// Many editors who all saw the same number try to replace it at once: one may, and no movement is lost or invented.
func TestStaleStockWritesLose(t *testing.T) {
	db := testdb.Open(t, "8")
	_, send := staffed(t, db, "admin-race")
	c := testdb.Owner(t)
	const variant = "adac0000-0000-4000-8000-000000000003"
	if _, err := c.Exec(t.Context(), `WITH s AS (SELECT id FROM store WHERE slug = 'admin-race'), p AS (INSERT INTO product (id, store_id, slug, name) SELECT 'adac0000-0000-4000-8000-000000000002', id, 'race', 'Race' FROM s RETURNING id, store_id),
		v AS (INSERT INTO product_variant (id, store_id, product_id, sku, name, price) SELECT '`+variant+`', store_id, id, 'RACE', 'Race', 1 FROM p RETURNING id, store_id) INSERT INTO stock (variant_id, store_id, on_hand) SELECT id, store_id, 100 FROM v`); err != nil {
		t.Fatal(err)
	}
	codes := make(chan int)
	for i := range 12 {
		go func() {
			codes <- send("PATCH", "/v1/admin/variants/"+variant+"/stock", "application/json", fmt.Sprintf(`{"onHand":%d,"expectedOnHand":100}`, i)).Code
		}()
	}
	won := 0
	for range 12 {
		switch code := <-codes; code {
		case http.StatusOK:
			won++
		case http.StatusConflict:
		default:
			t.Errorf("status %d", code)
		}
	}
	var onHand, moved, count int64
	if err := c.QueryRow(t.Context(), "SELECT on_hand, (SELECT coalesce(sum(delta), 0) FROM stock_movement WHERE variant_id = $1), (SELECT count(*) FROM stock_movement WHERE variant_id = $1) FROM stock WHERE variant_id = $1", variant).Scan(&onHand, &moved, &count); err != nil {
		t.Fatal(err)
	}
	if won != 1 || count != 1 || onHand != 100+moved {
		t.Errorf("%d writes won, %d movements of %d, on hand %d", won, count, moved, onHand)
	}
}
