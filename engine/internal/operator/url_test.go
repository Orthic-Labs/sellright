package operator

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// testdata/url_corpus.json is produced by scripts/oracle/operator-url.vec.ts (seed 1) from the real TypeScript.
func TestURLsAsTheTypeScriptReadsThem(t *testing.T) {
	raw, err := os.ReadFile("testdata/url_corpus.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Input                string
		Hostname, Storefront *string
	}
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) == 0 {
		t.Fatalf("corpus: %v", err)
	}
	for _, row := range rows {
		address := jsnum.Trim(row.Input)
		if !strings.Contains(address, "://") {
			address = "https://" + address
		}
		host, ok := urlHostname(address)
		if ok != (row.Hostname != nil) || ok && host != *row.Hostname {
			t.Errorf("hostname of %q: %q %t, want %s", row.Input, host, ok, show(row.Hostname))
		}
		got, ok := storefrontURL(row.Input)
		if ok != (row.Storefront != nil) || ok && got != *row.Storefront {
			t.Errorf("storefront URL of %q: %q %t, want %s", row.Input, got, ok, show(row.Storefront))
		}
		if t.Failed() {
			return
		}
	}
}

func show(s *string) string {
	if s == nil {
		return "refused"
	}
	return `"` + *s + `"`
}
