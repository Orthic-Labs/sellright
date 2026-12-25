package admincatalog

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/bucket"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// shelf is a bucket: objects by their key. broken answers everything with 500, and cut ends every download early.
type shelf struct {
	objects     map[string][]byte
	broken, cut bool
}

func (b *shelf) Do(_ context.Context, r outbound.Request) (*outbound.Response, error) {
	u, err := url.Parse(r.URL)
	if err != nil {
		return nil, err
	}
	key := strings.TrimPrefix(u.Path, "/originals-bucket/")
	data, there := b.objects[key]
	switch {
	case b.broken:
		return &outbound.Response{Status: 500}, nil
	case r.Method == "PUT":
		b.objects[key] = r.Body
	case r.Method == "DELETE":
		delete(b.objects, key)
	case !there:
		return &outbound.Response{Status: 404}, nil
	case r.Method == "HEAD":
		return &outbound.Response{Status: 200, Header: http.Header{"Content-Length": {strconv.Itoa(len(data))}}}, nil
	case int64(len(data)) > r.Limit:
		return nil, outbound.ErrLimit
	case b.cut:
		_, _ = r.To.Write(data[:1])
		return nil, io.ErrUnexpectedEOF
	default:
		if _, err := r.To.Write(data); err != nil {
			return nil, err
		}
	}
	return &outbound.Response{Status: 200}, nil
}

// webbed takes any picture but "no picture", and notes what it was asked for.
type webbed struct {
	edge *int
	mark *string
}

func (c webbed) Reencode(_ context.Context, in io.Reader, web Web) (WebP, error) {
	*c.edge, *c.mark = web.Edge, string(web.Mark)
	data, err := io.ReadAll(in)
	if err != nil {
		return WebP{}, err
	}
	if string(data) == "no picture" {
		return WebP{}, &ImageError{415, "unsupported image format"}
	}
	return WebP{Data: []byte("web"), Width: 2048, Height: 1365, Smaller: map[string][]byte{"card": []byte("card")}}, nil
}

func TestOriginalsStayInTheBucket(t *testing.T) {
	db := testdb.Open(t, "4")
	s, send := staffed(t, db, "admin-originals")
	own := testdb.Owner(t)
	var store string
	if err := own.QueryRow(t.Context(), "SELECT id::text FROM store WHERE slug = 'admin-originals'").Scan(&store); err != nil {
		t.Fatal(err)
	}
	mark := ""
	edge, objects := -1, &shelf{objects: map[string][]byte{}}
	s.Images = webbed{&edge, &mark}
	connected, name := false, "originals-bucket"
	s.Bucket = func(context.Context, string) (*bucket.Bucket, error) {
		if !connected {
			return nil, nil
		}
		return &bucket.Bucket{Endpoint: "https://storage.example.com", Name: name, AccessKey: "AKIDEXAMPLE1", Secret: "synthetic", HTTP: objects}, nil
	}
	type answer struct {
		Direct                     bool
		ID, URL, ContentType, Path string
		Width                      int
		Alt                        *string
	}
	ask := func(want int, method, at, body string) (a answer) {
		t.Helper()
		w := send(method, at, "application/json", body)
		if w.Code != want {
			t.Fatalf("%s %s: %d %s", method, at, w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	const uploads = "/v1/admin/assets/uploads"
	public := func() (n int) {
		_ = filepath.WalkDir(s.AssetDir, func(_ string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				n++
			}
			return nil
		})
		return n
	}
	// start asks for a link and sends data to it, as a browser would.
	start := func(file, data string) answer {
		t.Helper()
		a := ask(200, "POST", uploads, `{"name":"`+file+`","size":`+strconv.Itoa(len(data))+`}`)
		u, err := url.Parse(a.URL)
		if err != nil || !a.Direct || a.ContentType == "" || u.Query().Get("X-Amz-SignedHeaders") != "content-length;content-type;host" || strings.Contains(a.URL, "synthetic") {
			t.Fatalf("%+v %v", a, err)
		}
		objects.objects[strings.TrimPrefix(u.Path, "/originals-bucket/")] = []byte(data)
		return a
	}
	finish := func(id string) string { return uploads + "/" + id + "/finish" }

	if a := ask(200, "POST", uploads, `{"name":"a.jpg","size":5}`); a.Direct || a.URL != "" {
		t.Errorf("a link without a bucket: %+v", a)
	}
	connected = true
	ask(413, "POST", uploads, `{"name":"a.jpg","size":104857601}`)
	ask(400, "POST", uploads, `{"name":"a.jpg","size":0}`)

	up := start(`C:\\shots\\DSC 1.JPG`, "the whole photograph")
	var key string
	for key = range objects.objects {
	}
	if !strings.HasPrefix(key, "originals/admin-originals/") || !strings.HasSuffix(key, up.ID+".jpg") {
		t.Error("key", key)
	}
	got := ask(200, "POST", finish(up.ID), `{"alt":" A street "}`)
	if edge != webEdge || got.Width != 2048 || got.Alt == nil || *got.Alt != "A street" || public() != 2 {
		t.Errorf("edge %d, %+v, %d public files", edge, got, public())
	}
	if again := ask(200, "POST", finish(up.ID), `{}`); again.ID != got.ID || again.Path != got.Path || public() != 2 {
		t.Errorf("finished twice: %+v", again)
	}
	row := func(where string) (s string) {
		t.Helper()
		if err := own.QueryRow(t.Context(), "SELECT coalesce(string_agg(concat_ws(' ', name, bytes, left(sha256, 8), asset_id IS NOT NULL, delete_after IS NOT NULL), ';'), '') FROM asset_original WHERE store_id = $1 AND "+where, store).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if r := row("id = '" + up.ID + "'"); r != "DSC 1.JPG 20 "+sumOf("the whole photograph")+" t f" {
		t.Error("row:", r)
	}

	// A watermark goes where it is asked for, cannot be deleted while it is chosen, and never goes missing silently.
	ask(200, "POST", finish(start("b.jpg", "unmarked").ID), `{"watermark":true}`)
	if mark != "" {
		t.Error("a mark that nobody chose")
	}
	if _, err := own.Exec(t.Context(), "UPDATE store SET config = jsonb_set(config, '{watermark}', jsonb_build_object('assetId', $1::text)) WHERE id = $2", got.ID, store); err != nil {
		t.Fatal(err)
	}
	ask(200, "POST", finish(start("b.jpg", "with a mark").ID), `{"watermark":true}`)
	if mark != "web" {
		t.Errorf("mark %q", mark)
	}
	ask(200, "POST", finish(start("b.jpg", "not asked").ID), `{}`)
	if mark != "" {
		t.Errorf("mark %q without asking", mark)
	}
	ask(409, "DELETE", "/v1/admin/assets/"+got.ID, "")
	if err := os.Rename(filepath.Join(s.AssetDir, got.Path), filepath.Join(s.AssetDir, "away")); err != nil {
		t.Fatal(err)
	}
	ask(409, "POST", finish(start("b.jpg", "no mark").ID), `{"watermark":true}`)
	if err := os.Rename(filepath.Join(s.AssetDir, "away"), filepath.Join(s.AssetDir, got.Path)); err != nil {
		t.Fatal(err)
	}
	if _, err := own.Exec(t.Context(), "UPDATE store SET config = config - 'watermark' WHERE id = $1", store); err != nil {
		t.Fatal(err)
	}

	// Only an owner downloads the original, under its own name.
	down := ask(200, "POST", "/v1/admin/assets/"+got.ID+"/original-link", "")
	if u, err := url.Parse(down.URL); err != nil || strings.TrimPrefix(u.Path, "/originals-bucket/") != key || u.Query().Get("X-Amz-Expires") != "300" ||
		u.Query().Get("response-content-disposition") != "attachment; filename*=UTF-8''DSC%201.JPG" {
		t.Error("download:", down.URL, err)
	}
	ask(404, "POST", "/v1/admin/assets/adac0000-0000-4000-8000-00000000ffff/original-link", "")
	role := func(name string) {
		t.Helper()
		if _, err := own.Exec(t.Context(), "UPDATE admin_user_store SET role = $1 WHERE store_id = $2", name, store); err != nil {
			t.Fatal(err)
		}
	}
	role("manager")
	ask(403, "POST", "/v1/admin/assets/"+got.ID+"/original-link", "")
	role("owner")
	name = "another-bucket"
	ask(409, "POST", "/v1/admin/assets/"+got.ID+"/original-link", "")
	name = "originals-bucket"

	// What must not become a picture.
	refused := func(want int, a answer) {
		t.Helper()
		before := public()
		ask(want, "POST", finish(a.ID), `{}`)
		if public() != before {
			t.Error("a refused upload left public files")
		}
	}
	refused(415, start("a.jpg", "no picture"))
	never := ask(200, "POST", uploads, `{"name":"a.jpg","size":5}`)
	refused(409, never)
	short := ask(200, "POST", uploads, `{"name":"a.jpg","size":5}`)
	objects.objects["originals/admin-originals/"+s.nowMS().Format("2006-01")+"/"+short.ID+".jpg"] = []byte("abc")
	refused(409, short)
	other := start("a.jpg", "picture")
	objects.cut = true
	refused(502, other)
	objects.cut, objects.broken = false, true
	refused(502, other)
	objects.broken, name = false, "another-bucket"
	refused(409, other)
	name = "originals-bucket"
	ask(404, "POST", finish("adac0000-0000-4000-8000-00000000ffff"), `{}`)
	ask(200, "POST", finish(other.ID), `{}`)

	// The form of the first engine keeps its file too.
	w := send("POST", "/v1/admin/assets", "multipart/form-data; boundary=b", "--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a\"\r\n\r\nposted\r\n--b--\r\n")
	if w.Code != 201 || edge != webEdge || row("bytes = 6") != " 6 "+sumOf("posted")+" t f" {
		t.Error(w.Code, w.Body, row("bytes = 6"))
	}
	objects.broken = true
	if w := send("POST", "/v1/admin/assets", "multipart/form-data; boundary=b", "--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a\"\r\n\r\nposted\r\n--b--\r\n"); w.Code != 502 {
		t.Error("a picture was published without its original:", w.Code, w.Body)
	}
	objects.broken = false

	// Nothing is removed before its day; then only what has no picture.
	sweep := func(want int) {
		t.Helper()
		if n, err := s.SweepOriginals(t.Context(), store); err != nil || n != want {
			t.Errorf("%d removed, %v; want %d", n, err, want)
		}
	}
	sweep(0)
	ask(200, "DELETE", "/v1/admin/assets/"+got.ID, "")
	if r := row("id = '" + up.ID + "' and delete_after > now() + interval '29 days'"); r != "DSC 1.JPG 20 "+sumOf("the whole photograph")+" f t" {
		t.Error("after the picture was deleted:", r)
	}
	sweep(0)
	if _, err := own.Exec(t.Context(), "UPDATE asset_original SET delete_after = now() - interval '1 minute' WHERE store_id = $1 AND asset_id IS NULL", store); err != nil {
		t.Fatal(err)
	}
	refused(409, never)
	objects.broken = true
	if n, err := s.SweepOriginals(t.Context(), store); err == nil || n != 0 {
		t.Error("a file that could not be removed was forgotten")
	}
	objects.broken, name = false, "another-bucket"
	sweep(0)
	name = "originals-bucket"
	sweep(6) // the deleted picture's, the unmarked, the refused, the missing, the short one and the failed form's
	if len(objects.objects) != 5 || row("true") == "" || strings.Count(row("true"), ";") != 4 {
		t.Errorf("%d objects and rows %q are left", len(objects.objects), row("true"))
	}
	sweep(0)

	// A file that was in the bucket before becomes an original where it is, once.
	const imports, check = "/v1/admin/assets/import", "/v1/admin/assets/originals/check"
	ask(404, "POST", imports, `{"key":"original/7-street.jpg"}`)
	objects.objects["original/7-street.jpg"], objects.objects["original/8-text.jpg"] = []byte("an older photograph"), []byte("no picture")
	files := public()
	ask(415, "POST", imports, `{"key":"original/8-text.jpg"}`)
	objects.broken = true
	ask(502, "POST", imports, `{"key":"original/7-street.jpg"}`)
	objects.broken = false
	if public() != files || row("object_key like 'original/%'") != "" || objects.objects["original/8-text.jpg"] == nil {
		t.Error("a failed import left something, or removed the file")
	}
	old := ask(200, "POST", imports, `{"key":"original/7-street.jpg","alt":"Street"}`)
	if again := ask(200, "POST", imports, `{"key":"original/7-street.jpg"}`); again.ID != old.ID {
		t.Error("imported twice")
	}
	if r := row("object_key = 'original/7-street.jpg'"); r != "7-street.jpg 19 "+sumOf("an older photograph")+" t f" {
		t.Error("row:", r)
	}
	ask(200, "DELETE", "/v1/admin/assets/"+old.ID, "")
	if again := ask(200, "POST", imports, `{"key":"original/7-street.jpg"}`); again.ID == old.ID || row("object_key = 'original/7-street.jpg'") != "7-street.jpg 19 "+sumOf("an older photograph")+" t f" {
		t.Error("a deleted picture's file cannot come back")
	}
	role("manager")
	report := func() string {
		t.Helper()
		w := send("POST", check, "application/json", `{}`)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
		return w.Body.String()
	}
	if r := report(); r != `{"checked":6,"wrong":[],"next":null}` {
		t.Error("all there:", r)
	}
	objects.objects["original/7-street.jpg"] = []byte("cut")
	if r := report(); strings.Count(r, `"reason"`) != 1 || !strings.Contains(r, `"name":"7-street.jpg","reason":"size"`) {
		t.Error("another size:", r)
	}
	delete(objects.objects, "original/7-street.jpg")
	if r := report(); strings.Count(r, `"reason"`) != 1 || !strings.Contains(r, `"reason":"missing"`) {
		t.Error("missing:", r)
	}
	name = "another-bucket"
	if r := report(); strings.Count(r, `"reason":"other-bucket"`) != 6 {
		t.Error("another bucket:", r)
	}
	name, objects.broken = "originals-bucket", true
	ask(502, "POST", check, `{}`)
	role("staff")
	ask(403, "POST", imports, `{"key":"original/7-street.jpg"}`)
}

func sumOf(data string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(data)))[:8] }
