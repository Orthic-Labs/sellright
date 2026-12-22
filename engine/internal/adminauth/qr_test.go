package adminauth

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"os"
	"testing"
)

// testdata/qr.jsonl.gz: the SVG that uqr 0.1.3 made of each text (node, seed 7, 158 rows; see testdata/README.md).
func TestQRMatchesUqr(t *testing.T) {
	f, err := os.Open("testdata/qr.jsonl.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(z)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	n, bad := 0, 0
	for sc.Scan() {
		var row struct{ In, Svg string }
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		n++
		got, err := qrSVG(row.In)
		if err != nil || got != row.Svg {
			if bad++; bad < 4 {
				t.Errorf("row %d (%.40q): err %v, equal %v", n, row.In, err, got == row.Svg)
			}
		}
	}
	if n < 150 {
		t.Fatalf("only %d rows", n)
	}
	t.Logf("%d texts, %d differences", n, bad)
}
