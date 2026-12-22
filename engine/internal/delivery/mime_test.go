package delivery

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// lines reads a recorded corpus: the checked-in sample, or the file the environment names.
func lines(t *testing.T, file, env string, each func(n int, line []byte)) {
	t.Helper()
	path := os.Getenv(env)
	if path == "" {
		path = "testdata/" + file
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		if r, err = gzip.NewReader(f); err != nil {
			t.Fatal(err)
		}
	}
	s := bufio.NewScanner(r)
	s.Buffer(nil, 64<<20)
	n := 0
	for ; s.Scan(); n++ {
		each(n, s.Bytes())
	}
	if err := s.Err(); err != nil || n == 0 {
		t.Fatalf("%d lines, %v", n, err)
	}
}

func TestComposesTheSameBytes(t *testing.T) {
	same, bad, refused := 0, 0, 0
	lines(t, "mime.jsonl.gz", "ENGINE_MIME_CORPUS", func(n int, line []byte) {
		var c struct {
			Mail Mail
			Odd  bool
			Out  struct {
				Raw      []byte
				ID       string
				Envelope struct {
					From any
					To   []string
				}
			}
		}
		if err := json.Unmarshal(line, &c); err != nil {
			t.Fatal(err)
		}
		got, err := compose(c.Mail, time.Date(2026, 12, 3, 4, 5, 6, 0, time.UTC), func(n int) string { return strings.Repeat("ab", n) })
		if c.Odd {
			refused++
			if err == nil && (len(c.Out.Envelope.To) != 1 || got.from != c.Out.Envelope.From) {
				t.Errorf("line %d: %q is read as %q, the source reads %v", n, c.Mail.From, got.from, c.Out.Envelope.From)
			}
			return
		}
		if err != nil {
			bad++
			t.Errorf("line %d: %v for %q, %q", n, err, c.Mail.From, c.Mail.To)
			return
		}
		if !bytes.Equal(got.data, c.Out.Raw) || got.from != c.Out.Envelope.From || got.to != c.Out.Envelope.To[0] || got.messageID != c.Out.ID {
			if bad++; bad < 6 {
				i := 0
				for i < min(len(got.data), len(c.Out.Raw)) && got.data[i] == c.Out.Raw[i] {
					i++
				}
				t.Errorf("line %d differs at %d of %d\n go %q\n ts %q", n, i, len(c.Out.Raw), clip(got.data, i), clip(c.Out.Raw, i))
			}
			return
		}
		same++
	})
	t.Logf("%d messages identical, %d differ, %d unusual senders", same, bad, refused)
	if bad > 0 {
		t.Fail()
	}
}

func clip(b []byte, at int) []byte { return b[max(0, at-90):min(len(b), at+90)] }
