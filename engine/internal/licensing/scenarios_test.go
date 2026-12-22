package licensing_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/licensing/replay"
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

// TestScenarios plays what scripts/oracle/licensing.vec.ts recorded from the TypeScript engine.
func TestScenarios(t *testing.T) {
	files := filepath.Join(t.TempDir(), "files")
	for name, data := range map[string][]byte{"app.zip": []byte("PK synthetic"), "sub/été.bin": {0, 255, 10}, "../outside.txt": []byte("secret")} {
		path := filepath.Join(files, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("LICENSING_FILES", files)
	pem, public := replay.Key()
	app, err := replay.New(replay.Options{DB: testdb.Open(t, "8"), SigningKey: pem})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	replay.Test{Path: "testdata/scenarios.jsonl.gz", Env: "LICENSING_CORPUS", App: app, Owner: owner(t), Need: []string{
		"POST /v1/licenses/activate 200 active", "POST /v1/licenses/activate 409 seat_limit_reached", "POST /v1/licenses/activate 429 rate_limited", "POST /v1/licenses/refresh 200 active", "POST /v1/licenses/refresh 200 invalid", "POST /v1/licenses/trial 200 sent", "POST /v1/apps/acme/licenses/activate 200 active", "together POST /v1/licenses/activate 200 active", "together POST /v1/licenses/activate 409 seat_limit_reached", "call lease ok", "call lease full", "call renew ok", "call renew revoked", "GET /v1/pro/revocations 200"},
		Public: public}.Run(t)
}
