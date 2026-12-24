package container

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/dbroles"
	"github.com/Orthic-Labs/sellright/engine/internal/edge"
)

func TestInit(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	if err := initialize([]string{"--domain", "admin.shop.io", "--storefront", "shop.io"}, dir, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	read := func(name string) map[string]string {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return config.ParseEnvFile(string(raw))
	}
	values := read("sellright.env")
	get := func(name string) (string, bool) { v, set := values[name]; return v, set }
	if c, err := config.FromLookup(get); err != nil || !c.Production() {
		t.Fatal(err)
	}
	if front, on, err := edge.ConfigFrom(get); err != nil || !on || front.TLS || len(front.Storefronts) != 1 {
		t.Fatal(front, on, err)
	}
	database := read("database.env")
	for _, address := range []string{values["DATABASE_URL"], database["OWNER_DATABASE_URL"]} {
		if _, err := dbroles.Password("x", address); err != nil {
			t.Fatal(err)
		}
	}
	for name := range database {
		if _, leaked := values[name]; leaked {
			t.Fatalf("the service sees %s", name)
		}
	}
	if err := initialize([]string{"--domain", "admin.shop.io"}, dir, &out, io.Discard); err == nil || !strings.Contains(err.Error(), "already there") {
		t.Fatalf("a second run: %v", err)
	}
}
