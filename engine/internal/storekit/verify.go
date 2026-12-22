// Package storekit turns purchases made in Apple's App Store into licences: it verifies what Apple signed, links a
// purchase to a customer's account, and follows Apple's notifications about renewals, refunds and expiry.
//
// Nothing the client says about a purchase counts. Every fact comes out of a text Apple signed, checked against Apple's
// published roots.
package storekit

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	_ "embed" // roots.pem
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/ocsp"
)

// Failure is why a signed text was not accepted. "" is success.
type Failure string

const (
	Malformed        Failure = "malformed"
	BadSignature     Failure = "bad_signature"
	Retryable        Failure = "retryable" // Apple's revocation service did not answer
	WrongBundle      Failure = "wrong_bundle"
	WrongProduct     Failure = "wrong_product"
	WrongEnvironment Failure = "wrong_environment"
	Refunded         Failure = "revoked" // transactions only
)

const (
	production = "Production"
	sandbox    = "Sandbox" // also every purchase made through TestFlight
)

//go:embed roots.pem
var rootsPEM []byte

// AppleRoots returns Apple's three published roots. All are trusted, not only the one in use, so that Apple can move to
// another. Each must match the fingerprint written here.
func AppleRoots() ([]*x509.Certificate, error) {
	pins := map[string]bool{
		"b0b1730ecbc7ff4505142c49f1295e6eda6bcaed7e2c68c5be91b5a11001f024": true, // Apple Inc. Root
		"c2b9b042dd57830e7d117dac55ac8ae19407d38e41d88f3215bc3a890444a050": true, // Apple Root CA - G2
		"63343abfb89a6a03ebb57e9b3f5fa7be7c4f5c756f3017b3a8c488c3653e9179": true, // Apple Root CA - G3
	}
	var out []*x509.Certificate
	for rest := rootsPEM; ; {
		block, tail := pem.Decode(rest)
		if block == nil {
			break
		}
		sum := sha256.Sum256(block.Bytes)
		if !pins[hex.EncodeToString(sum[:])] {
			return nil, errors.New("storekit: an Apple root does not match its pin")
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		out, rest = append(out, c), tail
	}
	if len(out) != len(pins) {
		return nil, errors.New("storekit: an Apple root is missing")
	}
	return out, nil
}

// Verifier checks Apple's signatures. Online asks Apple whether a certificate was revoked, and judges the certificates'
// dates by the clock instead of the signing date; only a network that cannot reach Apple may turn it off.
type Verifier struct {
	Roots  []*x509.Certificate
	Online bool
	Client *http.Client     // nil: http.DefaultClient
	Now    func() time.Time // nil: the clock
}

func (v *Verifier) now() time.Time {
	if v.Now == nil {
		return time.Now()
	}
	return v.Now()
}

var (
	compact    = regexp.MustCompile(`^[a-zA-Z0-9_-]+\.[a-zA-Z0-9_-]+\.[a-zA-Z0-9_-]*$`)
	leafMark   = asn1.ObjectIdentifier{1, 2, 840, 113635, 100, 6, 11, 1} // Apple's marks on the certificates it signs receipts with
	middleMark = asn1.ObjectIdentifier{1, 2, 840, 113635, 100, 6, 2, 1}
)

const clockSkew = time.Minute

// verification is the work for one request. It remembers each chain it found good, so a notification and the
// transaction inside it ask Apple once.
type verification struct {
	*Verifier
	ctx  context.Context
	good map[string]*ecdsa.PublicKey
}

func decodeSegment(s string) ([]byte, bool) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	return b, err == nil
}

// open returns the payload of a signed text once its form, its certificates and its signature are right.
func (v *verification) open(jws string, form *shape) (map[string]json.RawMessage, Failure) {
	if !compact.MatchString(jws) {
		return nil, BadSignature
	}
	part := strings.Split(jws, ".")
	head, ok1 := decodeSegment(part[0])
	payload, ok2 := decodeSegment(part[1])
	signature, ok3 := decodeSegment(part[2])
	header := object(head)
	if !ok1 || !ok2 || !ok3 || header == nil {
		return nil, BadSignature
	}
	payload = bytes.TrimSpace(payload)
	if valid := json.Valid(payload); textOf(header["typ"]) == "JWT" && (!valid || string(payload) == "null") {
		return nil, BadSignature
	} else if !valid || payload[0] != '{' {
		payload = []byte("{}") // it names nothing, so it cannot pass the checks that follow
	}
	switch ok, crashed := form.fits(payload); {
	case crashed:
		return nil, BadSignature
	case !ok:
		return nil, Malformed
	}
	claims := object(payload)
	var chain []string
	if json.Unmarshal(header["x5c"], &chain) != nil || len(chain) != 3 {
		return nil, BadSignature
	}
	at := v.now()
	if signed := numberOf(claims["signedDate"]); !v.Online && signed != nil {
		at = time.UnixMilli(int64(min(max(*signed, -8.64e15), 8.64e15))) // a date no clock can show is out of every certificate's range
	}
	key, failure := v.chain(chain[0], chain[1], at)
	if failure != "" {
		return nil, failure
	}
	// Apple signs with ES256 and nothing else. The algorithm is fixed here: the header is the sender's own word.
	digest := sha256.Sum256([]byte(part[0] + "." + part[1]))
	if textOf(header["alg"]) != "ES256" || len(signature) != 64 || !ecdsa.Verify(key, digest[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		return nil, BadSignature
	}
	seconds := float64(v.now().Unix())
	if raw, set := claims["nbf"]; set {
		if n := numberOf(raw); n == nil || *n > seconds {
			return nil, BadSignature
		}
	}
	if raw, set := claims["exp"]; set {
		if n := numberOf(raw); n == nil || seconds >= *n {
			return nil, BadSignature
		}
	}
	return claims, ""
}

func parseCertificate(text string) (*x509.Certificate, error) {
	der, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}

func signedBy(c, issuer *x509.Certificate) bool {
	return c.Issuer.String() == issuer.Subject.String() && issuer.CheckSignature(c.SignatureAlgorithm, c.RawTBSCertificate, c.Signature) == nil
}

func marked(c *x509.Certificate, mark asn1.ObjectIdentifier) bool {
	for _, e := range c.Extensions {
		if e.Id.Equal(mark) {
			return true
		}
	}
	return false
}

func currentAt(c *x509.Certificate, at time.Time) bool {
	return !c.NotBefore.After(at.Add(clockSkew)) && !c.NotAfter.Before(at.Add(-clockSkew))
}

// chain checks the signing certificate and its issuer up to a trusted root. The root in the text itself is never used.
func (v *verification) chain(leafText, middleText string, at time.Time) (*ecdsa.PublicKey, Failure) {
	id := leafText + "\n" + middleText
	if key := v.good[id]; key != nil {
		return key, ""
	}
	leaf, err1 := parseCertificate(leafText)
	middle, err2 := parseCertificate(middleText)
	if err1 != nil || err2 != nil {
		return nil, BadSignature
	}
	var root *x509.Certificate
	for _, r := range v.Roots {
		if signedBy(middle, r) {
			root = r
		}
	}
	if root == nil || !signedBy(leaf, middle) || !middle.BasicConstraintsValid || !middle.IsCA || !marked(leaf, leafMark) || !marked(middle, middleMark) {
		return nil, BadSignature
	}
	if !currentAt(leaf, at) || !currentAt(middle, at) || !currentAt(root, at) {
		return nil, BadSignature
	}
	key, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, BadSignature
	}
	if v.Online {
		for _, pair := range [][2]*x509.Certificate{{leaf, middle}, {middle, root}} {
			if f := v.notRevoked(pair[0], pair[1]); f != "" {
				return nil, f
			}
		}
		v.good[id] = key // offline the dates depend on each text's own signing date, so nothing is remembered
	}
	return key, ""
}

// notRevoked asks the certificate's OCSP service. No answer is Retryable: Apple then sends the notification again.
func (v *verification) notRevoked(c, issuer *x509.Certificate) Failure {
	if len(c.OCSPServer) == 0 {
		return BadSignature
	}
	ask, err := ocsp.CreateRequest(c, issuer, &ocsp.RequestOptions{Hash: crypto.SHA256})
	if err != nil {
		return BadSignature
	}
	ctx, cancel := context.WithTimeout(v.ctx, 30*time.Second)
	defer cancel()
	q, err := http.NewRequestWithContext(ctx, http.MethodPost, c.OCSPServer[0], bytes.NewReader(ask))
	if err != nil {
		return BadSignature
	}
	q.Header.Set("Content-Type", "application/ocsp-request")
	client := v.Client
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(q)
	if err != nil {
		return Retryable
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil || res.StatusCode/100 != 2 {
		return Retryable
	}
	answer, err := ocsp.ParseResponseForCert(body, c, issuer) // it checks that the issuer, or somebody the issuer certified, signed
	if err != nil {
		return BadSignature
	}
	now := v.now()
	if by := answer.Certificate; by != nil && !bytes.Equal(by.Raw, issuer.Raw) {
		if !currentAt(by, now) || !mayAnswer(by) {
			return BadSignature
		}
	}
	switch answer.SignatureAlgorithm {
	case x509.SHA256WithRSA, x509.SHA384WithRSA, x509.SHA512WithRSA, x509.ECDSAWithSHA256, x509.ECDSAWithSHA384, x509.ECDSAWithSHA512:
	default:
		return Malformed
	}
	if answer.Status != ocsp.Good || answer.ThisUpdate.After(now.Add(clockSkew)) || answer.NextUpdate.IsZero() || answer.NextUpdate.Before(now.Add(-clockSkew)) {
		return Malformed
	}
	return ""
}

func mayAnswer(c *x509.Certificate) bool {
	for _, u := range c.ExtKeyUsage {
		if u == x509.ExtKeyUsageOCSPSigning {
			return true
		}
	}
	return false
}

// Transaction is a purchase as Apple signed it. Times are milliseconds since 1970.
type Transaction struct {
	ID, OriginalID, BundleID, ProductID, Environment string
	PurchaseDate, OriginalPurchaseDate, ExpiresDate  *float64
	AppAccountToken, Type                            *string
	RevocationReason                                 *float64
}

// Notification is what Apple reports about a purchase. The purchase fields are nil when it is about none.
type Notification struct {
	Type, UUID, Environment            string
	OriginalID, TransactionID, Product *string
	ExpiresDate, RevocationDate        *float64
	SignedDate                         *float64 // when Apple signed it: the order of a purchase's notifications
}

// environments lists the ones an app accepts, in the order they are tried. Without an App Store id real purchases are
// never accepted, rather than accepted unchecked.
func (a App) environments() ([]string, error) {
	var out []string
	if a.AppleID != nil {
		out = append(out, production)
	}
	if a.AllowSandbox {
		out = append(out, sandbox)
	}
	if out == nil {
		return nil, errors.New("storekit: the app accepts no App Store environment")
	}
	return out, nil
}

func (v *Verifier) start(ctx context.Context) *verification {
	return &verification{v, ctx, map[string]*ecdsa.PublicKey{}}
}

// each tries the app's environments until one does not say "another environment". Any other failure ends the search:
// hiding it behind the next attempt would misreport it. Only inconclusive lets the search go on, and it stands unless a
// later environment claims the text. The environment comes from the signed text, never from the caller.
func each(a App, inconclusive Failure, try func(environment string) Failure) (matched string, f Failure, err error) {
	all, err := a.environments()
	if err != nil {
		return "", "", err
	}
	var answer Failure
	for _, e := range all {
		switch f = try(e); {
		case f == "":
			return e, "", nil
		case f == inconclusive && answer == "":
			answer = f
		case f != WrongEnvironment:
			return "", f, nil
		}
	}
	if answer != "" {
		f = answer
	}
	return "", f, nil
}

// transaction opens a signed purchase of this app in one environment.
func (v *verification) transaction(jws string, a App, environment string) (map[string]json.RawMessage, Failure) {
	c, f := v.open(jws, transactionShape())
	switch {
	case f != "":
		return nil, f
	case textOf(c["bundleId"]) != a.BundleID:
		return nil, WrongBundle
	case textOf(c["environment"]) != environment:
		return nil, WrongEnvironment
	}
	return c, ""
}

func optionalText(raw json.RawMessage) *string {
	if raw == nil {
		return nil
	}
	s := textOf(raw)
	return &s
}

// Transaction verifies a purchase for an app. An error means the app is set up wrong, not that the text is bad.
func (v *Verifier) Transaction(ctx context.Context, jws string, a App) (out Transaction, f Failure, err error) {
	job := v.start(ctx)
	_, f, err = each(a, WrongEnvironment, func(environment string) Failure {
		c, f := job.transaction(jws, a, environment)
		if f == Retryable {
			return BadSignature // a purchase is answered at once: the app asks again by itself
		}
		if f != "" {
			return f
		}
		out = Transaction{ID: textOf(c["transactionId"]), OriginalID: textOf(c["originalTransactionId"]), BundleID: textOf(c["bundleId"]), ProductID: textOf(c["productId"]), Environment: environment,
			PurchaseDate: numberOf(c["purchaseDate"]), OriginalPurchaseDate: numberOf(c["originalPurchaseDate"]), ExpiresDate: numberOf(c["expiresDate"]), AppAccountToken: optionalText(c["appAccountToken"]), Type: optionalText(c["type"]),
			RevocationReason: numberOf(c["revocationReason"])}
		if out.PurchaseDate == nil { // Apple always sends it; the other engine stores 1970 when it does not
			out.PurchaseDate = new(float64)
		}
		switch {
		case out.ProductID == "" || out.OriginalID == "" || out.ID == "":
			return Malformed
		case !a.sells(out.ProductID):
			return WrongProduct
		case c["revocationDate"] != nil:
			return Refunded
		}
		return ""
	})
	if f != "" || err != nil {
		return Transaction{}, f, err
	}
	return out, "", nil
}

// about returns the part of a notification that says which app and environment it is for.
func about(c map[string]json.RawMessage) (app map[string]json.RawMessage, environment string) {
	for _, name := range []string{"data", "summary", "externalPurchaseToken", "appData"} {
		if raw := c[name]; raw != nil {
			app = object(raw)
			environment = textOf(app["environment"])
			if name == "externalPurchaseToken" {
				if environment = production; strings.HasPrefix(textOf(app["externalPurchaseId"]), "SANDBOX") {
					environment = sandbox
				}
			}
			return app, environment
		}
	}
	return nil, ""
}

// Notification verifies an App Store Server Notification and the purchase inside it. matched is the environment.
func (v *Verifier) Notification(ctx context.Context, payload string, a App) (out Notification, matched string, f Failure, err error) {
	job := v.start(ctx)
	// A sandbox notification has no App Store id (developer.apple.com/documentation/appstoreservernotifications/data), so it
	// is a WrongBundle to production before its environment is looked at: sandbox then decides. A real notification without
	// the exact id is sandbox to nobody and stays refused.
	matched, f, err = each(a, WrongBundle, func(environment string) Failure {
		c, f := job.open(payload, notificationShape())
		if f != "" {
			return f
		}
		app, signedFor := about(c)
		id := numberOf(app["appAppleId"])
		if textOf(app["bundleId"]) != a.BundleID || environment == production && (id == nil || *id != float64(*a.AppleID)) {
			return WrongBundle
		}
		if signedFor != environment {
			return WrongEnvironment
		}
		if a.AppleID != nil && id != nil && *id != float64(*a.AppleID) {
			return WrongBundle // one that names an app must name this one, also in sandbox
		}
		data := object(c["data"])
		out = Notification{Type: textOf(c["notificationType"]), UUID: textOf(c["notificationUUID"]), Environment: textOf(data["environment"]), SignedDate: numberOf(c["signedDate"])}
		if out.Type == "" || out.UUID == "" || out.Environment == "" {
			return Malformed
		}
		signed := textOf(data["signedTransactionInfo"])
		if signed == "" {
			return ""
		}
		t, f := job.transaction(signed, a, environment)
		if f != "" {
			return f
		}
		out.OriginalID, out.TransactionID, out.Product = optionalText(t["originalTransactionId"]), optionalText(t["transactionId"]), optionalText(t["productId"])
		if empty(out.OriginalID) || empty(out.TransactionID) || empty(out.Product) {
			return Malformed
		}
		if !a.sells(*out.Product) {
			return WrongProduct
		}
		out.ExpiresDate, out.RevocationDate = numberOf(t["expiresDate"]), numberOf(t["revocationDate"])
		return ""
	})
	if f != "" || err != nil {
		return Notification{}, "", f, err
	}
	return out, matched, "", nil
}

func empty(s *string) bool { return s == nil || *s == "" }
