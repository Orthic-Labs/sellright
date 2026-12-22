package storekit

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func readCorpus(t *testing.T, path, env string) (rows *bufio.Scanner, root *x509.Certificate) {
	t.Helper()
	rootPath := "testdata/root.txt"
	if p := os.Getenv(env); p != "" {
		path, rootPath = p, p+".root"
	}
	text, err := os.ReadFile(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	der, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(text)))
	if err != nil {
		t.Fatal(err)
	}
	if root, err = x509.ParseCertificate(der); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	var in io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		if in, err = gzip.NewReader(f); err != nil {
			t.Fatal(err)
		}
	}
	rows = bufio.NewScanner(in)
	rows.Buffer(nil, 1<<24)
	return rows, root
}

func null[T any](v *T) any {
	if v == nil {
		return nil
	}
	return *v
}

// TestVerifyCorpus compares every verdict with the one Apple's own library gave in the TypeScript engine
// (scripts/oracle/storekit-verify.vec.ts). The certificates come from a synthetic authority.
func TestVerifyCorpus(t *testing.T) {
	rows, root := readCorpus(t, "testdata/verify.jsonl.gz", "STOREKIT_VERIFY_CORPUS")
	seen, bad, n := map[string]int{}, 0, 0
	for rows.Scan() {
		var row struct {
			Kind string
			In   struct {
				JWS, Label string
				App        struct {
					AppleID  *int64
					Sandbox  bool
					Products []string
					Answers  map[string]string
				}
			}
			Out json.RawMessage
		}
		if err := json.Unmarshal(rows.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		n++
		a := App{BundleID: "com.example.synthetic", AppleID: row.In.App.AppleID, AllowSandbox: row.In.App.Sandbox, Products: map[string]Product{}}
		for _, p := range row.In.App.Products {
			a.Products[p] = Product{}
		}
		v := &Verifier{Roots: []*x509.Certificate{root}, Online: strings.HasSuffix(row.Kind, "online"), Client: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			b, err := base64.StdEncoding.DecodeString(row.In.App.Answers[strings.TrimPrefix(r.URL.Path, "/")])
			status := 200
			if len(b) == 0 {
				status = 503
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(b)), Request: r}, err
		})}}
		var got jsval.Fields
		var failure Failure
		var err error
		environment := ""
		if strings.HasPrefix(row.Kind, "transaction") {
			var x Transaction
			if x, failure, err = v.Transaction(context.Background(), row.In.JWS, a); failure == "" && err == nil {
				environment = x.Environment
				got = jsval.Fields{{Key: "kind", Value: "ok"}, {Key: "payload", Value: jsval.Fields{{Key: "transactionId", Value: x.ID}, {Key: "originalTransactionId", Value: x.OriginalID}, {Key: "bundleId", Value: x.BundleID},
					{Key: "productId", Value: x.ProductID}, {Key: "environment", Value: x.Environment}, {Key: "purchaseDate", Value: null(x.PurchaseDate)}, {Key: "originalPurchaseDate", Value: null(x.OriginalPurchaseDate)},
					{Key: "expiresDate", Value: null(x.ExpiresDate)}, {Key: "appAccountToken", Value: null(x.AppAccountToken)}, {Key: "revocationDate", Value: nil}, {Key: "revocationReason", Value: null(x.RevocationReason)}, {Key: "type", Value: null(x.Type)}}}}
			}
		} else {
			var x Notification
			if x, environment, failure, err = v.Notification(context.Background(), row.In.JWS, a); failure == "" && err == nil {
				got = jsval.Fields{{Key: "kind", Value: "ok"}, {Key: "payload", Value: jsval.Fields{{Key: "notificationType", Value: x.Type}, {Key: "notificationUUID", Value: x.UUID}, {Key: "environment", Value: x.Environment},
					{Key: "originalTransactionId", Value: null(x.OriginalID)}, {Key: "transactionId", Value: null(x.TransactionID)}, {Key: "productId", Value: null(x.Product)}, {Key: "expiresDate", Value: null(x.ExpiresDate)}, {Key: "revocationDate", Value: null(x.RevocationDate)}, {Key: "signedDate", Value: null(x.SignedDate)}}}}
			}
		}
		switch {
		case err != nil:
			got = jsval.Fields{{Key: "kind", Value: "error"}}
		case failure != "":
			got = jsval.Fields{{Key: "kind", Value: failure}, {Key: "matchedEnvironment", Value: nil}}
		default:
			got.Add("matchedEnvironment", environment)
		}
		b, err := jsonx.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		g, w := canonical(t, b), canonical(t, row.Out)
		var want struct{ Kind string }
		_ = json.Unmarshal(row.Out, &want)
		seen[row.Kind+" "+want.Kind]++
		if row.In.Label == "corrupt signedDate" && failure == BadSignature && want.Kind != string(BadSignature) {
			continue // stricter on purpose: the library skips the certificates' dates when Apple's signing date is no date
		}
		if g != w {
			if bad++; bad <= 15 {
				t.Errorf("%s, %s, app %+v\n got: %s\nwant: %s", row.Kind, row.In.Label, row.In.App.AppleID != nil, g, w)
			}
		}
	}
	for _, k := range []string{"transaction ok", "transaction bad_signature", "transaction malformed", "transaction wrong_bundle", "transaction wrong_product", "transaction wrong_environment", "transaction revoked", "transaction error",
		"notification ok", "notification bad_signature", "notification malformed", "notification wrong_bundle", "notification wrong_product", "notification wrong_environment", "notification error",
		"notification online ok", "notification online retryable", "transaction online ok", "transaction online bad_signature"} {
		if seen[k] == 0 {
			t.Errorf("the corpus holds no %q", k)
		}
	}
	t.Logf("%d verdicts compared, %d mismatches; %v", n, bad, seen)
}

func canonical(t *testing.T, raw json.RawMessage) string {
	s := string(raw)
	b, err := jsval.Canonical(&s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAppleRoots(t *testing.T) {
	roots, err := AppleRoots()
	if err != nil || len(roots) != 3 {
		t.Fatalf("%d roots, %v", len(roots), err)
	}
	for _, r := range roots {
		if !r.IsCA {
			t.Errorf("%s is not an authority", r.Subject)
		}
	}
}
