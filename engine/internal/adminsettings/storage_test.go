package adminsettings

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
)

// shelf is a bucket. deny names the methods that its key may not use.
type shelf struct {
	objects map[string][]byte
	deny    string
	public  bool
	missing bool
	during  func()
}

func (b *shelf) Do(_ context.Context, r outbound.Request) (*outbound.Response, error) {
	if b.during != nil {
		b.during()
		b.during = nil
	}
	answer := func(status int, body []byte) (*outbound.Response, error) {
		return &outbound.Response{Status: status, Header: http.Header{}, Body: body}, nil
	}
	signed := strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE1/")
	switch {
	case b.missing:
		return answer(404, []byte("<Error><Code>NoSuchBucket</Code></Error>"))
	case !signed && !b.public, strings.Contains(b.deny, r.Method):
		return answer(403, nil)
	}
	switch r.Method {
	case "PUT":
		b.objects[r.URL] = r.Body
	case "DELETE":
		delete(b.objects, r.URL)
		return answer(204, nil)
	}
	return answer(200, b.objects[r.URL])
}

const bucketBody = `{"endpoint":"https://Storage.example.com/","bucket":"originals","accessKeyId":"AKIDEXAMPLE1"`

func TestStorage(t *testing.T) {
	x := newShop(t, "storage-settings", `{}`)
	const at, test = "/v1/admin/storage/settings", "/v1/admin/storage/settings/test"
	x.want(200, `{"config":null,"secretConfigured":false,"watermark":null}`, "GET", at, "")
	x.want(200, `No storage settings saved yet`, "POST", test, "")

	for _, wrong := range []string{`"endpoint":"http://storage.example.com"`, `"endpoint":"https://storage.example.com:9000"`, `"endpoint":"https://storage.example.com/x"`, `"endpoint":"https://10.0.0.1"`,
		`"endpoint":"https://inside.example.com"`, `"endpoint":"https://missing.example.com"`, `"bucket":"../other"`, `"region":"a/b"`, `"accessKeyId":"a b"`} {
		name, _, _ := strings.Cut(wrong, ":")
		parts := []string{wrong}
		for _, p := range []string{`"endpoint":"https://storage.example.com"`, `"bucket":"originals"`, `"accessKeyId":"AKIDEXAMPLE1"`} {
			if !strings.HasPrefix(p, name+":") {
				parts = append(parts, p)
			}
		}
		x.want(400, "VALIDATION_ERROR", "PUT", at, "{"+strings.Join(parts, ",")+"}")
	}

	x.want(200, "", "PUT", at, bucketBody+"}")
	x.want(200, `No secret access key saved yet`, "POST", test, "")
	const secret = "synthetic-storage-secret-0001"
	x.want(200, "", "PUT", at, bucketBody+`,"secretAccessKey":"`+secret+`"}`)
	seen := x.want(200, `"secretConfigured":true`, "GET", at, "")
	if !strings.Contains(seen, `"endpoint":"https://storage.example.com","region":"auto","bucket":"originals"`) || strings.Contains(seen, secret) || strings.Contains(seen, "verifiedAt") {
		t.Error(seen)
	}
	kept := strings.Join(x.texts("select row_to_json(s)::text from store_secret s where store_id = $store union all select config::text from store where id = $store union all select row_to_json(a)::text from audit_log a where store_id = $store"), "\n")
	if strings.Contains(kept, secret) || !strings.Contains(kept, `"s3"`) {
		t.Error("the secret is stored in the clear, or not at all")
	}

	manager := x.member("manager")
	if status, answer := x.as(manager, "PUT", at, bucketBody+`,"secretAccessKey":"other-synthetic-secret"}`); status != 403 {
		t.Error("a manager changed the bucket:", status, answer)
	}

	for _, c := range []struct {
		b    shelf
		want string
	}{
		{shelf{deny: "PUT"}, "refused the access key while writing"}, {shelf{deny: "GET"}, "refused the access key while reading"}, {shelf{deny: "DELETE"}, "refused the access key while deleting"},
		{shelf{missing: true}, "This bucket does not exist"}, {shelf{public: true}, "Anyone can read this bucket"},
	} {
		c.b.objects = map[string][]byte{}
		x.s.storage = &c.b
		x.want(200, c.want, "POST", test, "")
		if c.b.deny != "DELETE" && len(c.b.objects) > 0 {
			t.Error("the test object stays after:", c.want)
		}
	}
	if strings.Contains(x.want(200, "", "GET", at, ""), "verifiedAt") {
		t.Error("a failed test counts as passed")
	}

	good := &shelf{objects: map[string][]byte{}}
	x.s.storage = good
	x.want(200, `{"working":true}`, "POST", test, "")
	x.want(200, `"verifiedAt":"`, "GET", at, "")
	if len(good.objects) > 0 {
		t.Error("the test object stays")
	}
	x.want(200, "", "PUT", at, strings.Replace(bucketBody, "originals", "others", 1)+"}")
	if s := x.want(200, `"bucket":"others"`, "GET", at, ""); strings.Contains(s, "verifiedAt") || !strings.Contains(s, `"secretConfigured":true`) {
		t.Error("new settings count as tested, or lost their key:", s)
	}
	good.during = func() { x.want(200, "", "PUT", at, bucketBody+"}") }
	x.want(200, `{"working":true}`, "POST", test, "")
	if strings.Contains(x.want(200, `"bucket":"originals"`, "GET", at, ""), "verifiedAt") {
		t.Error("a test of other settings counts for the ones saved meanwhile")
	}

	const mark, picture = "/v1/admin/storage/watermark", "adac0000-0000-4000-8000-0000000000aa"
	x.want(404, "asset not found", "PUT", mark, `{"assetId":"`+picture+`"}`)
	x.texts("insert into asset (id, store_id, type, path) values ('" + picture + "', $store, 'image', 's/mark.webp') returning id::text")
	x.want(200, "", "PUT", mark, `{"assetId":"`+picture+`"}`)
	x.want(200, `"watermark":{"assetId":"`+picture+`","path":"s/mark.webp"}`, "GET", at, "")
	x.want(200, `"bucket":"originals"`, "GET", at, "")
	x.want(200, "", "PUT", mark, `{"assetId":null}`)
	x.want(200, `"watermark":null`, "GET", at, "")
}
