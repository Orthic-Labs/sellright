// Package bucket talks to an S3-compatible service (Cloudflare R2, Amazon S3, Backblaze B2, MinIO): the few calls that keep a store's
// originals, signed with Signature Version 4. Objects are addressed as <endpoint>/<bucket>/<key>, which all of them answer.
package bucket

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
)

const (
	stamp    = "20060102T150405Z"
	unsigned = "UNSIGNED-PAYLOAD"
	// MaxLink is the longest life of a signed link that the protocol allows.
	MaxLink = 7 * 24 * time.Hour
)

var (
	ErrMissing = errors.New("the object does not exist")
	ErrDenied  = errors.New("the storage service refused the access key")
	ErrBucket  = errors.New("the bucket does not exist")
)

// Doer sends a request. It is an outbound.Client, which refuses private addresses.
type Doer interface {
	Do(ctx context.Context, r outbound.Request) (*outbound.Response, error)
}

// Bucket is one bucket and the key to it. Endpoint is https://host, without a path.
type Bucket struct {
	Endpoint, Region, Name string
	AccessKey              string
	Secret                 secrets.Secret
	HTTP                   Doer
	Now                    func() time.Time // nil is time.Now
}

// Object is what the service knows about an object.
type Object struct {
	Size int64
	Type string
}

func (b Bucket) now() time.Time {
	if b.Now != nil {
		return b.Now().UTC()
	}
	return time.Now().UTC()
}

func (b Bucket) url(key string) string {
	return strings.TrimSuffix(b.Endpoint, "/") + escape("/"+b.Name+"/"+key, true)
}

// Put stores data under key.
func (b Bucket) Put(ctx context.Context, key, kind string, data []byte) error {
	_, err := b.do(ctx, http.MethodPut, key, http.Header{"Content-Type": {kind}}, data)
	return err
}

// Head describes an object, or returns ErrMissing.
func (b Bucket) Head(ctx context.Context, key string) (Object, error) {
	res, err := b.do(ctx, http.MethodHead, key, nil, nil)
	if err != nil {
		return Object{}, err
	}
	size, err := strconv.ParseInt(res.Header.Get("Content-Length"), 10, 64)
	if err != nil {
		return Object{}, fmt.Errorf("the storage service gave no size: %w", err)
	}
	return Object{Size: size, Type: res.Header.Get("Content-Type")}, nil
}

// Get reads a small object. outbound.MaxResponseBytes is its limit.
func (b Bucket) Get(ctx context.Context, key string) ([]byte, error) {
	res, err := b.do(ctx, http.MethodGet, key, nil, nil)
	if err != nil {
		return nil, err
	}
	return res.Body, nil
}

// Copy writes an object of at most limit bytes to to while it arrives. What was written is the whole object only if err is nil.
func (b Bucket) Copy(ctx context.Context, key string, to io.Writer, limit int64) error {
	_, err := b.request(ctx, outbound.Request{Method: http.MethodGet, To: to, Limit: limit}, key)
	return err
}

// Place names the bucket itself, for telling whether an object is in it.
func (b Bucket) Place() string { return b.Endpoint + "/" + b.Name }

// Delete removes an object. One that is not there is no error.
func (b Bucket) Delete(ctx context.Context, key string) error {
	_, err := b.do(ctx, http.MethodDelete, key, nil, nil)
	if errors.Is(err, ErrMissing) {
		return nil
	}
	return err
}

// Public reports whether anyone can read an object without a signature.
func (b Bucket) Public(ctx context.Context, key string) (bool, error) {
	res, err := b.HTTP.Do(ctx, outbound.Request{Method: http.MethodGet, URL: b.url(key)})
	if err != nil {
		return false, err
	}
	return res.Status < 300, nil
}

func (b Bucket) do(ctx context.Context, method, key string, header http.Header, data []byte) (*outbound.Response, error) {
	return b.request(ctx, outbound.Request{Method: method, Header: header, Body: data}, key)
}

func (b Bucket) request(ctx context.Context, r outbound.Request, key string) (*outbound.Response, error) {
	if r.Header == nil {
		r.Header = http.Header{}
	}
	r.URL = b.url(key)
	sum := sha256.Sum256(r.Body)
	if err := b.sign(r.Method, r.URL, r.Header, hex.EncodeToString(sum[:])); err != nil {
		return nil, err
	}
	res, err := b.HTTP.Do(ctx, r)
	if err != nil {
		return nil, err
	}
	switch {
	case res.Status < 300:
		return res, nil
	case res.Status == http.StatusNotFound && strings.Contains(string(res.Body), "<Code>NoSuchBucket</Code>"):
		return nil, ErrBucket
	case res.Status == http.StatusNotFound:
		return nil, ErrMissing
	case res.Status == http.StatusUnauthorized || res.Status == http.StatusForbidden:
		return nil, ErrDenied
	}
	return nil, fmt.Errorf("the storage service answered %d", res.Status)
}

// sign adds the date, the payload hash and the Authorization header. Every header in it is signed.
func (b Bucket) sign(method, raw string, header http.Header, payload string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	at := b.now()
	header.Set("X-Amz-Date", at.Format(stamp))
	header.Set("X-Amz-Content-Sha256", payload)
	names, lines := canonicalHeaders(u.Host, header)
	header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+b.AccessKey+"/"+b.scope(at)+",SignedHeaders="+names+",Signature="+
		b.signature(at, method, u, "", lines, names, payload))
	return nil
}

// Link is an address that performs method on key until it expires, without the key to the bucket. header holds what the caller must
// send along unchanged: a Content-Length there limits an upload to exactly that size. query adds response settings such as
// response-content-disposition.
func (b Bucket) Link(method, key string, life time.Duration, header http.Header, query url.Values) (string, error) {
	if life < time.Second || life > MaxLink {
		return "", errors.New("a signed link lives from a second to seven days")
	}
	u, err := url.Parse(b.url(key))
	if err != nil {
		return "", err
	}
	at := b.now()
	names, lines := canonicalHeaders(u.Host, header)
	q := url.Values{"X-Amz-Algorithm": {"AWS4-HMAC-SHA256"}, "X-Amz-Credential": {b.AccessKey + "/" + b.scope(at)}, "X-Amz-Date": {at.Format(stamp)},
		"X-Amz-Expires": {strconv.Itoa(int(life / time.Second))}, "X-Amz-SignedHeaders": {names}}
	for name, values := range query {
		q[name] = values
	}
	text := canonicalQuery(q)
	return b.url(key) + "?" + text + "&X-Amz-Signature=" + b.signature(at, method, u, text, lines, names, unsigned), nil
}

func (b Bucket) scope(at time.Time) string {
	return at.Format("20060102") + "/" + cmp.Or(b.Region, "auto") + "/s3/aws4_request"
}

func (b Bucket) signature(at time.Time, method string, u *url.URL, query, headerLines, names, payload string) string {
	request := strings.Join([]string{method, cmp.Or(u.EscapedPath(), "/"), query, headerLines, names, payload}, "\n")
	sum := sha256.Sum256([]byte(request))
	key := []byte("AWS4" + b.Secret.Reveal())
	for part := range strings.SplitSeq(b.scope(at), "/") {
		key = mac(key, part)
	}
	return hex.EncodeToString(mac(key, "AWS4-HMAC-SHA256\n"+at.Format(stamp)+"\n"+b.scope(at)+"\n"+hex.EncodeToString(sum[:])))
}

func mac(key []byte, text string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(text))
	return h.Sum(nil)
}

func canonicalHeaders(host string, header http.Header) (names, lines string) {
	all := map[string]string{"host": host}
	for name, values := range header {
		all[strings.ToLower(name)] = strings.Join(strings.Fields(strings.Join(values, ",")), " ")
	}
	keys := make([]string, 0, len(all))
	for name := range all {
		keys = append(keys, name)
	}
	slices.Sort(keys)
	var b strings.Builder
	for _, name := range keys {
		b.WriteString(name + ":" + all[name] + "\n")
	}
	return strings.Join(keys, ";"), b.String()
}

func canonicalQuery(q url.Values) string {
	var parts []string
	for name, values := range q {
		for _, v := range values {
			parts = append(parts, escape(name, false)+"="+escape(v, false))
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, "&")
}

// escape is the protocol's own percent encoding: everything but letters, digits and -._~ (and / in a path).
func escape(s string, path bool) string {
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0 || path && c == '/' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
