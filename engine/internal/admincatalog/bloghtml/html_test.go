package bloghtml

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
)

// The corpus was produced by the TypeScript engine's sanitizer (testdata/README.md). ENGINE_BLOGHTML_CORPUS points at a
// larger file.
func TestMatchesTypeScript(t *testing.T) {
	path := os.Getenv("ENGINE_BLOGHTML_CORPUS")
	if path == "" {
		path = "testdata/html.jsonl.gz"
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var in io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		if in, err = gzip.NewReader(f); err != nil {
			t.Fatal(err)
		}
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, 1<<24)
	n, bad := 0, 0
	for sc.Scan() {
		var r struct {
			In, Out, Excerpt string
			Minutes          int64
		}
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		n++
		got := Sanitize(r.In)
		if got != r.Out || Excerpt(got) != r.Excerpt || ReadingMinutes(got) != r.Minutes {
			if bad++; bad <= 10 {
				t.Errorf("%q\n got: %q\nwant: %q\nexcerpt %q, want %q; %d, want %d", r.In, got, r.Out, Excerpt(got), r.Excerpt, ReadingMinutes(got), r.Minutes)
			}
		}
	}
	if n < 100 {
		t.Error("the corpus is too small")
	}
	t.Logf("%d documents, %d mismatches", n, bad)
}
