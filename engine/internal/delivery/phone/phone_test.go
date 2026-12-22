package phone

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"testing"
)

func TestReadsNumbersAsTheSource(t *testing.T) {
	p, err := New()
	if err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("ENGINE_PHONE_CORPUS")
	var r io.Reader
	f, err := os.Open(first(path, "testdata/phone.jsonl.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if r = f; path == "" {
		if r, err = gzip.NewReader(f); err != nil {
			t.Fatal(err)
		}
	}
	n, bad, valid := 0, 0, 0
	for s := bufio.NewScanner(r); s.Scan(); n++ {
		var c struct{ Text, Country, Want string }
		if err := json.Unmarshal(s.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		if c.Want != "" {
			valid++
		}
		if got := p.International(c.Text, c.Country); got != c.Want {
			if bad++; bad < 20 {
				t.Errorf("%q in %s: %q, want %q", c.Text, c.Country, got, c.Want)
			}
		}
	}
	t.Logf("%d numbers, %d valid, %d mismatches", n, valid, bad)
	if n == 0 || valid == 0 || bad > 0 {
		t.Fail()
	}
}

func first(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
