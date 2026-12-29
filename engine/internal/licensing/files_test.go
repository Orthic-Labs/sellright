package licensing_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/licensing/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// Two stores share one download directory. A release row is the store's own word, so a valid link to it must still not
// lead to the other store's file.
func TestAStoreServesOnlyItsOwnFiles(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LICENSING_FILES", dir)
	pem, _ := replay.Key()
	app, err := replay.New(replay.Options{DB: testdb.Open(t, "4"), SigningKey: pem})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	c := testdb.Owner(t)
	a, b := testdb.Store(t, c, "files-a", `{}`), testdb.Store(t, c, "files-b", `{}`)
	for name, text := range map[string]string{a + "/app.zip": "of a", b + "/app.zip": "of b", b + "/sub/deep.zip": "deep of b", "beside.zip": "whose?"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, to := range map[string]string{"link.zip": "../" + b + "/app.zip", "folder": "../" + b, "own.zip": "app.zip"} {
		if err := os.Symlink(to, filepath.Join(dir, a, link)); err != nil {
			t.Fatal(err)
		}
	}
	for i, x := range []struct{ path, want string }{
		{"app.zip", "of a"}, {a + "/app.zip", "of a"}, {filepath.Join(dir, a, "app.zip"), "of a"}, {"x/../app.zip", "of a"}, {"own.zip", "of a"},
		{b + "/app.zip", ""}, {b + "/sub/deep.zip", ""}, {"./" + b + "/app.zip", ""}, {"../" + b + "/app.zip", ""}, {a + "/../" + b + "/app.zip", ""}, {a + "/" + b + "/app.zip", ""},
		{filepath.Join(dir, b, "app.zip"), ""}, {"link.zip", ""}, {"folder/app.zip", ""}, {"beside.zip", ""}, {"sub", ""}, {".", ""}, {a, ""}, {"/etc/hostname", ""},
	} {
		var release string
		key := fmt.Sprintf("file-%d", i)
		if err := c.QueryRow(t.Context(), `WITH r AS (INSERT INTO app_release (store_id, app_key, version, channel, platform, manifest) VALUES ($1, 'acme', $2, 'stable', 'mac', '{}') RETURNING id)
			INSERT INTO download_artifact (store_id, app_release_id, artifact_key, path) SELECT $1, id, $2, $3 FROM r RETURNING app_release_id::text`, a, key, x.path).Scan(&release); err != nil {
			t.Fatal(err)
		}
		expires := fmt.Sprint(time.Now().Unix() + 60)
		mac := hmac.New(sha256.New, []byte("synthetic-download-secret"))
		mac.Write([]byte("v2|" + a + "|" + key + "|" + release + "|" + expires))
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest("GET", "/v1/dl/"+key+"?store="+a+"&exp="+expires+"&rel="+release+"&sig="+base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil))
		if x.want == "" && w.Code != 404 || x.want != "" && (w.Code != 200 || w.Body.String() != x.want) {
			t.Errorf("%s: %d %q, want %q", x.path, w.Code, w.Body, x.want)
		}
	}
}
