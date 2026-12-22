package staticrules

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEngineObeysTheRules(t *testing.T) {
	got, err := Check("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range got {
		t.Errorf("%s: [%s] %s", v.File, v.Rule, v.Detail)
	}
}

// Each case removes one protection. A rule that no longer notices is itself a failure.
func TestRulesCatchTheirViolations(t *testing.T) {
	cases := map[string]struct{ path, src, rule string }{
		"route imports the pool":    {"internal/server/x.go", "package server\nimport _ \"github.com/jackc/pgx/v5/pgxpool\"\n", "pool-ownership"},
		"job imports pgx":           {"internal/jobs/x.go", "package jobs\nimport _ \"github.com/jackc/pgx/v5\"\n", "pool-ownership"},
		"extension uses sql":        {"internal/ext/x.go", "package ext\nimport _ \"database/sql\"\n", "pool-ownership"},
		"tenancy returns a pool":    {"internal/tenancy/x.go", "package tenancy\nimport \"github.com/jackc/pgx/v5/pgxpool\"\nfunc Pool() *pgxpool.Pool { return nil }\n", "pool-ownership"},
		"tenancy exports the field": {"internal/tenancy/x.go", "package tenancy\nimport \"github.com/jackc/pgx/v5/pgxpool\"\ntype D struct{ Pool *pgxpool.Pool }\n", "pool-ownership"},
		"tenancy embeds a pool":     {"internal/tenancy/x.go", "package tenancy\nimport \"github.com/jackc/pgx/v5/pgxpool\"\ntype D struct{ *pgxpool.Pool }\n", "pool-ownership"},
		"serving code migrates":     {"internal/compose/x.go", "package compose\nimport _ \"github.com/Orthic-Labs/sellright/engine/internal/migrator\"\n", "migrate-only-by-command"},
		"production uses testdb":    {"internal/server/x.go", "package server\nimport _ \"github.com/Orthic-Labs/sellright/engine/internal/testdb\"\n", "test-only"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			p := filepath.Join(root, c.path)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(c.src), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := Check(root)
			if err != nil || len(got) != 1 || got[0].Rule != c.rule {
				t.Fatalf("got %+v (err %v), want one %s violation", got, err, c.rule)
			}
		})
	}
}
