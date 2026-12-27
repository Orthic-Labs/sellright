package storekit_test

import (
	"crypto/x509"
	"encoding/base64"
	"os"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/licensing/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/storekit"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func owner(t *testing.T) replay.Owner {
	c := testdb.Owner(t)
	return replay.Owner{
		Exec: func(sql string) error { _, err := c.Exec(t.Context(), sql); return err },
		Texts: func(sql string, args ...any) (out []string, err error) {
			rows, err := c.Query(t.Context(), sql, args...)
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
		},
	}
}

// TestScenarios plays what scripts/oracle/storekit.vec.ts recorded from the TypeScript engine.
func TestScenarios(t *testing.T) {
	path := "testdata/root.txt"
	if p := os.Getenv("STOREKIT_CORPUS"); p != "" {
		path = p + ".root"
	}
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	der, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(text)))
	if err != nil {
		t.Fatal(err)
	}
	root, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pem, public := replay.Key()
	app, err := replay.New(replay.Options{DB: testdb.Open(t, "8"), SigningKey: pem, Verifier: &storekit.Verifier{Roots: []*x509.Certificate{root}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	const refunded = "a refund of a purchase nobody has linked is remembered (#250)"
	replay.Test{Path: "testdata/scenarios.jsonl.gz", Env: "STOREKIT_CORPUS", App: app, Owner: owner(t), Need: []string{
		"POST /v1/webhooks/apple/storekit 200", "POST /v1/webhooks/apple/storekit 500 INTERNAL_ERROR", "POST /v1/shop/pro/link-storekit 200", "POST /v1/shop/pro/link-storekit 409 DEVICE_SEAT_LIMIT_REACHED", "together POST /v1/webhooks/apple/storekit 200", "together POST /v1/shop/pro/link-storekit 409 DEVICE_SEAT_LIMIT_REACHED"},
		Differs: map[string]string{"story 6": refunded, "story 10": refunded, "story 15": refunded, "story 20": refunded, "story 22": refunded, "story 29": refunded, "paired 2": refunded, "paired 6": refunded, "wrong": refunded},
		Public:  public}.Run(t)
}
