package admincatalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/admincatalog/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/imagecodec"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/pictures"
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

func (r recorded) Reencode(_ context.Context, in io.Reader, _ Web) (WebP, error) {
	image, err := io.ReadAll(in)
	if err != nil {
		return WebP{}, err
	}
	x, ok := r.world.Images[fmt.Sprintf("%x", sha256.Sum256(image))]
	if !ok {
		return WebP{}, errors.New("an image the corpus does not hold")
	}
	if x.Status != 0 {
		return WebP{}, &ImageError{x.Status, x.Message}
	}
	return WebP{Data: x.Data, Width: x.Width, Height: x.Height}, nil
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
		return ExecCodec{Command: []string{"sh", "-c", script}, Timeout: 2 * time.Second}.Reencode(t.Context(), strings.NewReader("image"), Web{})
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
	got, err := run(`printf '{"width":3,"height":4,"sizes":[{"preset":"card","bytes":3},{"preset":"thumb","bytes":2}]}\nPICTUREcccTT'`)
	if err != nil || string(got.Data) != "PICTURE" || string(got.Smaller["card"]) != "ccc" || string(got.Smaller["thumb"]) != "TT" || len(got.Smaller) != 2 {
		t.Errorf("smaller versions: %+v, %v", got, err)
	}
	if got, err := run(`printf '{"width":3,"height":4,"sizes":[{"preset":"card","bytes":9}]}\nshort'`); err == nil {
		t.Errorf("a version cut short was taken: %+v", got)
	}
	t.Setenv("SYNTHETIC_SECRET", "leak")
	if got, err := run(`printf '{}\n'; env`); err != nil || strings.Contains(string(got.Data), "leak") {
		t.Errorf("the decoder sees the environment: %s %v", got.Data, err)
	}
}

// Whatever the first engine took or refused, with the same status and size, this one does too.
func TestImagesAreTakenAsRecorded(t *testing.T) {
	images := replay.Images(t, "admincatalog.jsonl.gz", "ENGINE_ADMINCATALOG_CORPUS")
	if len(images) < 10 {
		t.Fatalf("only %d images", len(images))
	}
	for _, x := range images {
		data, size, err := imagecodec.Convert(x.In)
		var refused *imagecodec.Refusal
		if !errors.As(err, &refused) {
			refused = &imagecodec.Refusal{}
		}
		if refused.Status != x.Status || x.Status == 0 && (err != nil || len(data) == 0 || int64(size.X) != x.Width || int64(size.Y) != x.Height) {
			t.Errorf("%d bytes in: got %v %d bytes %v, want %dx%d %d %s", len(x.In), size, len(data), err, x.Width, x.Height, x.Status, x.Message)
		}
	}
}

type waiting struct{ entered, leave chan struct{} }

func (c waiting) Reencode(context.Context, io.Reader, Web) (WebP, error) {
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

// A bulk write and a repeated change also lose against a number that moved.
func TestStockWritesOverTheNumberThatWasSeen(t *testing.T) {
	db := testdb.Open(t, "4")
	_, send := staffed(t, db, "admin-seen")
	c := testdb.Owner(t)
	const variant = "adac0000-0000-4000-8000-000000000013"
	if _, err := c.Exec(t.Context(), `WITH s AS (SELECT id FROM store WHERE slug = 'admin-seen'), p AS (INSERT INTO product (id, store_id, slug, name) SELECT 'adac0000-0000-4000-8000-000000000012', id, 'seen', 'Seen' FROM s RETURNING id, store_id),
		v AS (INSERT INTO product_variant (id, store_id, product_id, sku, name, price) SELECT '`+variant+`', store_id, id, 'SEEN', 'Seen', 1 FROM p RETURNING id, store_id) INSERT INTO stock (variant_id, store_id, on_hand) SELECT id, store_id, 10 FROM v`); err != nil {
		t.Fatal(err)
	}
	const bulk, adjust = "/v1/admin/variants/stock/bulk", "/v1/admin/variants/" + variant + "/stock/adjust"
	for i, w := range []struct {
		method, path, body string
		code               int
		onHand             int64
	}{
		{"POST", adjust, `{"delta":5,"reason":"count","expectedOnHand":10}`, 200, 15},
		{"POST", adjust, `{"delta":5,"reason":"count","expectedOnHand":10}`, 409, 15}, // sent again
		{"PATCH", bulk, `{"items":[{"id":"` + variant + `","onHand":12,"expectedOnHand":10}]}`, 409, 15},
		{"PATCH", bulk, `{"items":[{"id":"` + variant + `","onHand":12,"expectedOnHand":15}]}`, 200, 12},
		{"PATCH", bulk, `{"items":[{"id":"` + variant + `","onHand":9}]}`, 200, 9},
	} {
		got := send(w.method, w.path, "application/json", w.body)
		var onHand int64
		if err := c.QueryRow(t.Context(), "SELECT on_hand FROM stock WHERE variant_id = $1", variant).Scan(&onHand); err != nil {
			t.Fatal(err)
		}
		if got.Code != w.code || onHand != w.onHand || got.Code == 409 && w.path == bulk && !strings.Contains(got.Body.String(), "SEEN") {
			t.Errorf("%d: %d %s, on hand %d", i, got.Code, got.Body, onHand)
		}
	}
}

// A delivery and an option choice sent again, or over somebody else's, change nothing.
func TestReceiptsAndOptionsCountOnce(t *testing.T) {
	db := testdb.Open(t, "4")
	_, send := staffed(t, db, "admin-once")
	c := testdb.Owner(t)
	const product, variant = "adac0000-0000-4000-8000-000000000021", "adac0000-0000-4000-8000-000000000022"
	const small, large = "adac0000-0000-4000-8000-000000000023", "adac0000-0000-4000-8000-000000000024"
	if _, err := c.Exec(t.Context(), `WITH s AS (SELECT id FROM store WHERE slug = 'admin-once'), p AS (INSERT INTO product (id, store_id, slug, name) SELECT '`+product+`', id, 'once', 'Once' FROM s RETURNING id, store_id),
		v AS (INSERT INTO product_variant (id, store_id, product_id, sku, name, price, backorder_label) SELECT '`+variant+`', store_id, id, 'ONCE', 'Once', 1, 'Ships later' FROM p RETURNING id, store_id),
		g AS (INSERT INTO product_option_group (id, store_id, product_id, name) SELECT 'adac0000-0000-4000-8000-000000000025', store_id, id, 'Size' FROM p RETURNING id, store_id),
		o AS (INSERT INTO product_option (id, store_id, group_id, value) SELECT x::uuid, store_id, id, x FROM g, unnest(array['`+small+`', '`+large+`']) x RETURNING id)
		INSERT INTO stock (variant_id, store_id, on_hand, incoming) SELECT id, store_id, 0, 10 FROM v`); err != nil {
		t.Fatal(err)
	}
	receive, options := "/v1/admin/variants/"+variant+"/stock/receive", "/v1/admin/variants/"+variant+"/options"
	for i, w := range []struct {
		method, path, body string
		code               int
		says               string
		onHand, chosen     int64
	}{
		{"POST", receive, `{"quantity":4,"expectedIncoming":10}`, 200, "", 4, 0},
		{"POST", receive, `{"quantity":4,"expectedIncoming":10}`, 409, "INCOMING_CHANGED", 4, 0}, // sent again
		{"POST", receive, `{"quantity":4}`, 200, "", 8, 0},
		{"PUT", options, `{"optionIds":["` + small + `"],"expectedOptionIds":[]}`, 200, "", 8, 1},
		{"PUT", options, `{"optionIds":["` + large + `"],"expectedOptionIds":[]}`, 409, "OPTIONS_CHANGED", 8, 1},
		{"PUT", options, `{"optionIds":["` + small + `","` + large + `"],"expectedOptionIds":["` + small + `"]}`, 200, "", 8, 2},
		{"PUT", options, `{"optionIds":[]}`, 200, "", 8, 0},
	} {
		got := send(w.method, w.path, "application/json", w.body)
		var onHand, chosen int64
		if err := c.QueryRow(t.Context(), "SELECT on_hand, (SELECT count(*) FROM variant_option WHERE variant_id = $1) FROM stock WHERE variant_id = $1", variant).Scan(&onHand, &chosen); err != nil {
			t.Fatal(err)
		}
		if got.Code != w.code || onHand != w.onHand || chosen != w.chosen || !strings.Contains(got.Body.String(), w.says) {
			t.Errorf("%d: %d %s, on hand %d, %d options", i, got.Code, got.Body, onHand, chosen)
		}
	}
}

type sized struct{}

func (sized) Reencode(context.Context, io.Reader, Web) (WebP, error) {
	return WebP{Data: []byte("whole"), Width: 3000, Height: 2000, Smaller: map[string][]byte{"card": []byte("card"), "xl": []byte("xl")}}, nil
}

func TestSmallerPicturesComeAndGoWithTheirPicture(t *testing.T) {
	s, send := staffed(t, testdb.Open(t, "4"), "admin-sizes")
	s.Images = sized{}
	w := send("POST", "/v1/admin/assets", "multipart/form-data; boundary=b", "--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a\"\r\n\r\nx\r\n--b--\r\n")
	var up struct{ ID, Path string }
	if err := json.Unmarshal(w.Body.Bytes(), &up); w.Code != http.StatusCreated || err != nil {
		t.Fatal(w.Code, w.Body, err)
	}
	other := filepath.Join(s.AssetDir, "_derived", up.Path+".__card.avif") // from a shop's own job
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{up.Path: "whole", pictures.File(up.Path, "card"): "card", pictures.File(up.Path, "xl"): "xl"} {
		if got, err := os.ReadFile(filepath.Join(s.AssetDir, file)); err != nil || string(got) != want {
			t.Errorf("%s: %q %v", file, got, err)
		}
	}
	if w := send("DELETE", "/v1/admin/assets/"+up.ID, "application/json", ""); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body)
	}
	if err := filepath.WalkDir(s.AssetDir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			t.Errorf("%s stayed", p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
