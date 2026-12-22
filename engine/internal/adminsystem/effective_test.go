package adminsystem

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// seedKey is the generator's made-up signing key for a seed, so that the corpus holds no key.
func seedKey(t *testing.T, seed string) string {
	sum := sha256.Sum256([]byte(seed))
	der, err := x509.MarshalPKCS8PrivateKey(ed25519.NewKeyFromSeed(sum[:]))
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func maskProcess(o obj) obj {
	for i, f := range o {
		if f.Key != "deployment" {
			continue
		}
		d := f.Value.(obj)
		for j := range d {
			if d[j].Key == "build" || d[j].Key == "process" {
				d[j].Value = "<" + d[j].Key + ">"
			}
		}
		o[i].Value = d
	}
	return o
}

func TestEffectiveConfigMatchesTypeScript(t *testing.T) {
	db := testdb.Open(t, "4")
	own := testdb.Owner(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := own.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const store, slug = "ec000000-0000-4000-8000-000000000001", "effective-shop"
	exec("INSERT INTO store (id, slug, name) VALUES ($1, $2, 'Effective') ON CONFLICT DO NOTHING", store, slug)
	exec("INSERT INTO installation_setting (key, value) VALUES ('config_fingerprint_salt', $1) ON CONFLICT (key) DO UPDATE SET value = excluded.value", strings.Repeat("5a", 32))

	f, err := os.Open("testdata/effective.jsonl.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(z)
	lines.Buffer(nil, 1<<20)
	cases, bad := 0, 0
	for lines.Scan() {
		var c struct {
			Env    map[string]string
			Config string
			Want   string
		}
		if err := json.Unmarshal(lines.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		cases++
		if v, ok := c.Env["LICENSE_SIGNING_KEY"]; ok {
			if seed, is := strings.CutPrefix(v, "ed25519:"); is {
				c.Env["LICENSE_SIGNING_KEY"] = seedKey(t, seed)
			} else if seed, is := strings.CutPrefix(v, "ed25519-escaped:"); is {
				c.Env["LICENSE_SIGNING_KEY"] = strings.ReplaceAll(seedKey(t, seed), "\n", `\n`)
			}
		}
		cfg, err := config.FromLookup(lookup(c.Env))
		if err != nil {
			t.Fatalf("case %d: %v", cases, err)
		}
		exec("UPDATE store SET config = $1::jsonb WHERE id = $2", c.Config, store)
		out, err := Running{DB: db, Config: cfg}.EffectiveConfig(ctx, &auth.StoreAccess{StoreID: store, Slug: slug})
		if err != nil {
			t.Fatalf("case %d: %v", cases, err)
		}
		got, err := jsonx.Marshal(maskProcess(out.(jsval.Fields)))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != c.Want {
			if bad++; bad <= 3 {
				i := 0
				for i < len(got) && i < len(c.Want) && got[i] == c.Want[i] {
					i++
				}
				from := max(0, i-120)
				t.Errorf("case %d differs at %d\n go: %s\n ts: %s", cases, i, got[from:min(len(got), i+120)], c.Want[from:min(len(c.Want), i+120)])
			}
		}
		for name, v := range c.Env { // no secret of the environment is in the answer
			if strings.Contains(name, "SECRET") || strings.Contains(name, "PASS") || strings.Contains(name, "TOKEN") || strings.Contains(name, "KEY_P8") {
				if len(v) > 8 && strings.Contains(string(got), v) {
					t.Fatalf("case %d: the answer holds %s", cases, name)
				}
			}
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	t.Logf("effective-config: %d cases, %d differ", cases, bad)
	if cases < 500 || bad > 0 {
		t.Fatalf("%d of %d cases differ", bad, cases)
	}
}
