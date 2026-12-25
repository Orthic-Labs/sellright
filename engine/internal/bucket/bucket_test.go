package bucket

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
)

// The examples of "Authenticating Requests (AWS Signature Version 4)" in the Amazon S3 API reference. They put the bucket into the
// host name, so the bucket and the start of the path are empty here.
func example() Bucket {
	return Bucket{Endpoint: "https://examplebucket.s3.amazonaws.com", Region: "us-east-1", AccessKey: "AKIAIOSFODNN7EXAMPLE", Secret: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		Now: func() time.Time { return time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC) }}
}

const nothing = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

func TestSignsLikeTheReference(t *testing.T) {
	for _, x := range []struct {
		method, url, payload, want string
		header                     http.Header
	}{
		{"GET", "https://examplebucket.s3.amazonaws.com/test.txt", nothing, "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41", http.Header{"Range": {"bytes=0-9"}}},
		{"PUT", "https://examplebucket.s3.amazonaws.com" + escape("/test$file.text", true), "44ce7dd67c959e0d3524ffac1771dfbba87d2b6b4b4e99e42034a8b803f8b072", "98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd",
			http.Header{"Date": {"Fri, 24 May 2013 00:00:00 GMT"}, "X-Amz-Storage-Class": {"REDUCED_REDUNDANCY"}}},
	} {
		if err := example().sign(x.method, x.url, x.header, x.payload); err != nil {
			t.Fatal(err)
		}
		if got := x.header.Get("Authorization"); !strings.HasSuffix(got, "Signature="+x.want) {
			t.Errorf("%s %s: %s", x.method, x.url, got)
		}
	}
}

// The reference's signed link. Its object lies at the root of the host; Link always names a bucket, so the signature is checked below it.
func TestLinkSignsLikeTheReference(t *testing.T) {
	b := example()
	u, _ := url.Parse("https://examplebucket.s3.amazonaws.com/test.txt")
	names, lines := canonicalHeaders(u.Host, nil)
	query := canonicalQuery(url.Values{"X-Amz-Algorithm": {"AWS4-HMAC-SHA256"}, "X-Amz-Credential": {"AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request"},
		"X-Amz-Date": {"20130524T000000Z"}, "X-Amz-Expires": {"86400"}, "X-Amz-SignedHeaders": {"host"}})
	if got := b.signature(b.now(), "GET", u, query, lines, names, unsigned); got != "aeeed9bbccd4d02ee5c0109b86d86835f995330da4c265957d157751f604d404" {
		t.Error(got)
	}
	b.Name = "photos"
	link, err := b.Link("PUT", "a b/ü.jpg", 5*time.Minute, http.Header{"Content-Length": {"12"}}, nil)
	if err != nil || !strings.HasPrefix(link, "https://examplebucket.s3.amazonaws.com/photos/a%20b/%C3%BC.jpg?") || !strings.Contains(link, "X-Amz-SignedHeaders=content-length%3Bhost&") {
		t.Error(link, err)
	}
	if strings.Contains(link, "bPxRfiCY") {
		t.Error("the link holds the secret")
	}
	for _, life := range []time.Duration{0, MaxLink + time.Second} {
		if _, err := b.Link("GET", "x", life, nil, nil); err == nil {
			t.Error("a link of", life)
		}
	}
}

type peer func(outbound.Request) *outbound.Response

func (p peer) Do(_ context.Context, r outbound.Request) (*outbound.Response, error) { return p(r), nil }

func TestAnswers(t *testing.T) {
	b := example()
	b.Name = "photos"
	for _, x := range []struct {
		status int
		body   string
		want   error
	}{{404, "", ErrMissing}, {404, "<Error><Code>NoSuchBucket</Code></Error>", ErrBucket}, {403, "", ErrDenied}, {401, "", ErrDenied}} {
		b.HTTP = peer(func(outbound.Request) *outbound.Response {
			return &outbound.Response{Status: x.status, Body: []byte(x.body)}
		})
		if _, err := b.Get(t.Context(), "k"); !errors.Is(err, x.want) {
			t.Error(x.status, x.body, err)
		}
	}
	b.HTTP = peer(func(r outbound.Request) *outbound.Response {
		if r.Method != "HEAD" || r.URL != "https://examplebucket.s3.amazonaws.com/photos/k" || r.Header.Get("Authorization") == "" {
			t.Error(r.Method, r.URL)
		}
		return &outbound.Response{Status: 200, Header: http.Header{"Content-Length": {"7"}, "Content-Type": {"image/jpeg"}}}
	})
	if o, err := b.Head(t.Context(), "k"); err != nil || o != (Object{7, "image/jpeg"}) {
		t.Error(o, err)
	}
	b.HTTP = peer(func(outbound.Request) *outbound.Response { return &outbound.Response{Status: 404} })
	if err := b.Delete(t.Context(), "k"); err != nil {
		t.Error(err)
	}
	b.HTTP = peer(func(r outbound.Request) *outbound.Response {
		if r.Header.Get("Authorization") != "" {
			t.Error("Public signed its request")
		}
		return &outbound.Response{Status: 200}
	})
	if public, err := b.Public(t.Context(), "k"); err != nil || !public {
		t.Error(public, err)
	}
}
