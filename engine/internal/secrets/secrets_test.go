package secrets

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
)

func testKey(t *testing.T) Key {
	t.Helper()
	k, err := ParseKey(strings.Repeat("5a", 32)) // synthetic; the oracle uses the same one
	if err != nil {
		t.Fatal(err)
	}
	return k
}

type row struct {
	Kind string
	In   struct {
		Master, Purpose string
		Env             Envelope
	}
	Out   json.RawMessage
	Error string
	OK    bool
	Same  bool
}

// Envelopes and keys come from the TypeScript module: every envelope it opens opens here to the same text, every one it
// refuses is refused, and every master key it accepts or rejects is treated the same.
func TestMatchesTypeScriptCorpus(t *testing.T) {
	dir := os.Getenv("ENGINE_GATEWAY_CORPUS")
	if dir == "" {
		dir = "testdata"
	}
	f, err := os.Open(dir + "/secrets.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	key := testKey(t)
	n, bad := map[string]int{}, 0
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var r row
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		n[r.Kind]++
		fail := func(format string, a ...any) {
			bad++
			t.Errorf("%s %s: %s", r.Kind, sc.Text(), fmt.Sprintf(format, a...))
		}
		var want string
		if r.Kind != "key" {
			_ = json.Unmarshal(r.Out, &want)
		}
		switch r.Kind {
		case "key":
			k, err := ParseKey(r.In.Master)
			if r.Error != "" {
				if err == nil || err.Error() != r.Error {
					fail("got error %v", err)
				}
				continue
			}
			var e Envelope
			_ = json.Unmarshal(r.Out, &e)
			if got, oerr := k.Open(e, "p"); err != nil || oerr != nil || got.Reveal() != "probe" {
				fail("parse %v, open %v", err, oerr)
			}
		case "open":
			got, err := key.Open(r.In.Env, r.In.Purpose)
			if (err == nil) != r.OK || got.Reveal() != want {
				fail("opened %t, error %v", err == nil, err)
			}
		case "last4":
			got, err := key.Open(r.In.Env, r.In.Purpose)
			if err != nil || Last4(got.Reveal()) != want {
				fail("got %q, %v", Last4(got.Reveal()), err)
			}
		case "rotate":
			e, err := key.Rotate(r.In.Env, r.In.Purpose)
			if err != nil || (e == r.In.Env) != r.Same || e.V != CurrentKeyVersion {
				fail("rotated to v%d, %v", e.V, err)
				continue
			}
			if got, err := key.Open(e, r.In.Purpose); err != nil || got.Reveal() != want {
				fail("the rotated envelope does not open: %v", err)
			}
		default:
			t.Fatalf("unknown kind %q", r.Kind)
		}
	}
	for _, k := range []string{"key", "open", "last4", "rotate"} {
		if n[k] == 0 {
			t.Errorf("the corpus holds no %s row", k)
		}
	}
	t.Logf("%v, %d mismatches", n, bad)
}

// With ENGINE_SEAL_OUT set this writes envelopes for the TypeScript side to open (scripts/oracle/gateway-security.vec.ts).
func TestSeal(t *testing.T) {
	key := testKey(t)
	var out strings.Builder
	seen := map[string]bool{}
	for i := range 200 {
		plain, purpose := fmt.Sprintf("sk_test_%d é😀", i)+strings.Repeat("y", i), fmt.Sprintf("store:s%d:stripe:test:secretKey", i%7)
		version := 1 + i%3
		e, err := key.seal(plain, purpose, version)
		if err != nil {
			t.Fatal(err)
		}
		if seen[e.IV] {
			t.Fatal("an IV was reused")
		}
		seen[e.IV] = true
		if got, err := key.Open(e, purpose); err != nil || got.Reveal() != plain {
			t.Fatalf("round trip: %v", err)
		}
		if _, err := key.Open(e, purpose+"x"); !errors.Is(err, ErrOpen) {
			t.Fatalf("opened under another purpose: %v", err)
		}
		b, _ := json.Marshal(map[string]any{"env": e, "purpose": purpose, "plain": plain})
		out.Write(append(b, '\n'))
	}
	if path := os.Getenv("ENGINE_SEAL_OUT"); path != "" {
		if err := os.WriteFile(path, []byte(out.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := key.Seal("", "p"); err == nil {
		t.Error("sealed an empty secret")
	}
}

func TestNoKeyFailsClosed(t *testing.T) {
	var k Key
	if _, err := k.Seal("x", "p"); !errors.Is(err, ErrNoMasterKey) {
		t.Errorf("seal without a key: %v", err)
	}
	if _, err := k.Open(Envelope{V: 1}, "p"); !errors.Is(err, ErrNoMasterKey) {
		t.Errorf("open without a key: %v", err)
	}
}

func TestSecretsDoNotPrint(t *testing.T) {
	var b strings.Builder
	v := struct {
		S Secret
		K Key
	}{"sk_live_visible", testKey(t)}
	slog.New(slog.NewJSONHandler(&b, nil)).Info("x", "s", v.S, "k", v.K, "v", v)
	fmt.Fprintf(&b, "%v %+v %#v %s", v, v, v, v.S)
	j, _ := json.Marshal(v)
	b.Write(j)
	for _, leak := range []string{"visible", "ZZZZ", "90 90", "0x5a"} {
		if strings.Contains(b.String(), leak) {
			t.Errorf("a secret was printed (%q): %s", leak, b.String())
		}
	}
	if !Equal("abc", "abc") || Equal("abc", "abd") || Equal("abc", "ab") {
		t.Error("Equal is wrong")
	}
}
