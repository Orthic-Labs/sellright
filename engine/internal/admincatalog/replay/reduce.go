package replay

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Reduce copies a corpus with every recorded answer passed through reduce, and points Run at the copy: for answers that this
// engine gives differently on purpose. The caller reduces its own answers the same way.
func Reduce(t *testing.T, file, env string, reduce func(method, path, body string) string) {
	path := os.Getenv(env)
	if path == "" {
		path = "testdata/" + file
	}
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.Open(path)
	must(err)
	defer f.Close()
	var in io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		in, err = gzip.NewReader(f)
		must(err)
	}
	copied := filepath.Join(t.TempDir(), "corpus.jsonl")
	out, err := os.Create(copied)
	must(err)
	defer out.Close()
	lines, write := json.NewDecoder(in), json.NewEncoder(out)
	write.SetEscapeHTML(false)
	for {
		var line struct {
			Steps []map[string]json.RawMessage `json:"steps"`
		}
		if err := lines.Decode(&line); errors.Is(err, io.EOF) {
			break
		} else {
			must(err)
		}
		for _, step := range line.Steps {
			var method, path, body string
			_ = json.Unmarshal(step["m"], &method)
			_ = json.Unmarshal(step["p"], &path)
			_ = json.Unmarshal(step["b"], &body)
			if less := reduce(method, path, body); less != body {
				step["b"], err = json.Marshal(less)
				must(err)
			}
		}
		must(write.Encode(line))
	}
	t.Setenv(env, copied)
}
