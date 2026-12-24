package host

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/dbroles"
	"github.com/Orthic-Labs/sellright/engine/internal/edge"
	"github.com/Orthic-Labs/sellright/engine/internal/restore"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// The settings the installer writes are settings the engine starts with.
func TestSettingsAreValid(t *testing.T) {
	for _, s := range []site{
		{domain: "admin.shop.io", storefront: "shop.io", tls: true, email: "me@shop.io", port: "5432"},
		{domain: "admin.shop.io", port: "5433"},
	} {
		values := config.ParseEnvFile(s.settings(dbroles.Secret(32)))
		get := func(name string) (string, bool) { v, set := values[name]; return v, set }
		c, err := config.FromLookup(get)
		must(t, err)
		if !c.Production() || !c.JobsEnabled || c.Host != "127.0.0.1" || c.MaintenanceFlagFile != flagFile {
			t.Fatalf("settings %+v", c)
		}
		front, on, err := edge.ConfigFrom(get)
		must(t, err)
		if !on || front.TLS != s.tls || front.Domain != s.domain || (s.storefront != "") != (len(front.Storefronts) == 1) {
			t.Fatalf("edge %+v", front)
		}
		if values["BOOTSTRAP_STORE_NAME"] != "My Store" || len(values["SELLRIGHT_MASTER_KEY"]) != 64 {
			t.Fatal("store name or master key")
		}
		k, err := newKit(values, time.Now())
		must(t, err)
		if !strings.Contains(string(k), values["SELLRIGHT_MASTER_KEY"]) {
			t.Fatal("the kit lacks the master key")
		}
		p, err := dbroles.Password("DATABASE_URL", values["DATABASE_URL"])
		must(t, err)
		if len(p) != 64 {
			t.Fatalf("password %q", p)
		}
	}
	if _, err := dbroles.Password("x", "postgres://a:0123456789abcdef0123456789abcdef'@127.0.0.1/b"); err == nil {
		t.Fatal("a password that is not ours went through")
	}
}

func TestReplaceSetting(t *testing.T) {
	text := "# A=0\nA=1\nAB=2\n"
	if got := replaceSetting(text, "A", "$1"); got != "# A=0\nA=$1\nAB=2\n" {
		t.Fatalf("%q", got)
	}
	if got := replaceSetting(text, "C", "3"); got != text+"C=3\n" {
		t.Fatalf("%q", got)
	}
}

func TestVersions(t *testing.T) {
	order := []string{"0.9.9", "0.10.0-rc.1", "0.10.0-rc.2", "0.10.0", "1.0.0"}
	for i, a := range order {
		for j, b := range order {
			if got := compareVersions(a, b); (got < 0) != (i < j) || (got == 0) != (i == j) {
				t.Errorf("%s and %s: %d", a, b, got)
			}
		}
	}
	for _, bad := range []string{"", "1", "1.2", "1.2.3/../x", "01.2.3", "1.2.3 --help", "1.2.3-"} {
		if v, err := parseVersion(bad); err == nil {
			t.Errorf("%q read as %q", bad, v)
		}
	}
	if v, err := parseVersion(" v1.2.3\n"); err != nil || v != "1.2.3" {
		t.Fatal(v, err)
	}
}

func TestClusters(t *testing.T) {
	out := "16 main 5432 down postgres /a /b\n17 other 5434 online postgres /a /b\n17 main 5433 down,binaries_missing postgres /a /b"
	if port, name, online, found := parseClusters(out); port != "5433" || name != "main" || online || !found {
		t.Fatal(port, name, online, found)
	}
	if _, _, _, found := parseClusters("16 main 5432 online postgres /a /b"); found {
		t.Fatal("another version's cluster was taken")
	}
}

func TestListed(t *testing.T) {
	sum := strings.Repeat("a", 64)
	if got, err := listed([]byte(sum+"  x.tar.gz\n"), "x.tar.gz"); err != nil || got != sum {
		t.Fatal(got, err)
	}
	if _, err := listed([]byte(sum+"  not-x.tar.gz\n"), "x.tar.gz"); err == nil {
		t.Fatal("another file's digest was taken")
	}
}

func archive(t *testing.T, headers ...tar.Header) string {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	w := tar.NewWriter(z)
	for _, h := range headers {
		body := ""
		if h.Typeflag == tar.TypeReg {
			body = "hello"
			h.Size = int64(len(body))
		}
		must(t, w.WriteHeader(&h))
		_, err := w.Write([]byte(body))
		must(t, err)
	}
	must(t, w.Close())
	must(t, z.Close())
	path := filepath.Join(t.TempDir(), "a.tar.gz")
	must(t, os.WriteFile(path, b.Bytes(), 0o600))
	return path
}

func TestUnpack(t *testing.T) {
	dir := t.TempDir()
	must(t, unpack(archive(t,
		tar.Header{Name: "./app/run", Typeflag: tar.TypeReg, Mode: 0o4777},
		tar.Header{Name: "./app/note", Typeflag: tar.TypeReg, Mode: 0o600},
		tar.Header{Name: "./app/deep/link", Typeflag: tar.TypeSymlink, Linkname: "../note"},
	), dir))
	must(t, openFolders(dir))
	for name, want := range map[string]fs.FileMode{"app": fs.ModeDir | 0o755, "app/run": 0o755, "app/note": 0o644} {
		info, err := os.Stat(filepath.Join(dir, name))
		must(t, err)
		if info.Mode() != want {
			t.Errorf("%s: %v", name, info.Mode())
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "app/deep/link")); err != nil || string(raw) != "hello" {
		t.Fatal(string(raw), err)
	}
	for name, h := range map[string][]tar.Header{
		"parent path":   {{Name: "../x", Typeflag: tar.TypeReg}},
		"absolute path": {{Name: "/x", Typeflag: tar.TypeReg}},
		"absolute link": {{Name: "x", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}},
		"parent link":   {{Name: "a/x", Typeflag: tar.TypeSymlink, Linkname: "../../x"}},
		"device":        {{Name: "x", Typeflag: tar.TypeChar}},
		"twice":         {{Name: "x", Typeflag: tar.TypeReg}, {Name: "x", Typeflag: tar.TypeReg}},
	} {
		if err := unpack(archive(t, h...), t.TempDir()); err == nil {
			t.Errorf("%s went through", name)
		}
	}
}

// What the backup writes, the restore reads.
func TestPackThenRestore(t *testing.T) {
	data, work := t.TempDir(), t.TempDir()
	must(t, os.MkdirAll(filepath.Join(data, "assets/a b"), 0o700))
	must(t, os.MkdirAll(filepath.Join(data, "downloads"), 0o700))
	must(t, os.WriteFile(filepath.Join(data, "assets/a b/ü.png"), []byte("picture"), 0o600))
	must(t, os.WriteFile(filepath.Join(data, "assets/empty"), nil, 0o600))
	m := manifestFile{AppVersion: "1.0.0", Parts: map[string]string{}}
	set := t.TempDir()
	must(t, os.WriteFile(filepath.Join(set, dumpPart), []byte("dump"), 0o600))
	for _, name := range []string{"assets", "downloads"} {
		p, err := newPacker(filepath.Join(data, name), name, filepath.Join(set, name+".tar.gz"))
		must(t, err)
		must(t, p.add())
		must(t, p.add()) // a second look adds nothing twice
		must(t, p.close())
	}
	for _, part := range parts {
		sum, err := sumOf(filepath.Join(set, part))
		must(t, err)
		m.Parts[part] = "sha256:" + sum
	}
	raw, err := json.Marshal(m)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(set, manifest), raw, 0o600))

	// Off-site: every part encrypted.
	k, sealed := kit{ID: "id", MasterKey: "key"}, t.TempDir()
	for _, part := range append(slices.Clone(parts), manifest) {
		must(t, seal(filepath.Join(set, part), filepath.Join(sealed, part+".enc"), k))
	}
	files := restore.Dirs{Base: work, Live: data}
	m, bound, err := receive(files, sealed, k)
	must(t, err)
	if !bound {
		t.Fatal("a set that only its kit opens is not taken as that kit's")
	}
	must(t, files.Step("stage", "", nil))
	if got, err := os.ReadFile(filepath.Join(work, "next/assets/a b/ü.png")); err != nil || string(got) != "picture" {
		t.Fatal(string(got), err)
	}
	must(t, madeBy(m, "1.0.0"))
	if madeBy(m, "0.9.0") == nil {
		t.Fatal("a newer version's set went through")
	}
	if _, _, err := receive(restore.Dirs{Base: t.TempDir(), Live: data}, sealed, kit{ID: "id", MasterKey: "other"}); err == nil {
		t.Fatal("another kit opened the set")
	}
	must(t, os.Remove(filepath.Join(set, manifest)))
	if _, _, err := receive(restore.Dirs{Base: t.TempDir(), Live: data}, set, k); err == nil {
		t.Fatal("a set without a manifest went through")
	}
}

func TestSeal(t *testing.T) {
	k, dir := kit{ID: "kit-1", MasterKey: "0123"}, t.TempDir()
	for _, n := range []int{0, 1, 15, 16, 17, 64 << 10, 64<<10 + 5} {
		plain, enc, back := filepath.Join(dir, "p"), filepath.Join(dir, "p.enc"), filepath.Join(dir, "back")
		body := bytes.Repeat([]byte{7}, n)
		must(t, os.WriteFile(plain, body, 0o600))
		must(t, seal(plain, enc, k))
		must(t, unseal(enc, back, k))
		got, err := os.ReadFile(back)
		must(t, err)
		if !bytes.Equal(got, body) {
			t.Fatalf("%d bytes came back as %d", n, len(got))
		}
		// The runbook promises that openssl alone opens a part.
		if _, err := exec.LookPath("openssl"); err == nil {
			out, err := exec.Command("openssl", "enc", "-d", "-aes-256-cbc", "-pbkdf2", "-iter", "200000", "-pass", "pass:"+k.key("enc"), "-in", enc).Output()
			if err != nil || !bytes.Equal(out, body) {
				t.Fatalf("openssl: %v", err)
			}
		}
		raw, err := os.ReadFile(enc)
		must(t, err)
		raw[len(raw)-1] ^= 1
		must(t, os.WriteFile(enc, raw, 0o600))
		must(t, os.Remove(back))
		if unseal(enc, back, k) == nil || exists(back) {
			t.Fatal("a changed file was opened")
		}
		must(t, os.Remove(enc))
	}
}

// An update starts the storefront while the shop is closed: its maintenance page is an answer, a broken page is not.
func TestStorefrontWorks(t *testing.T) {
	for _, c := range []struct {
		status int
		retry  string
		want   bool
	}{{200, "", true}, {404, "", true}, {503, "300", true}, {503, "", false}, {500, "", false}, {502, "300", false}} {
		res := &http.Response{StatusCode: c.status, Header: http.Header{}}
		if c.retry != "" {
			res.Header.Set("Retry-After", c.retry)
		}
		if storefrontWorks(res) != c.want {
			t.Errorf("%d with Retry-After %q", c.status, c.retry)
		}
	}
}

func TestThin(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"20260101T000000Z-nightly", "20260102T000000Z-nightly", "20260103T000000Z-nightly", "20250101T000000Z-manual"} {
		must(t, os.Mkdir(filepath.Join(dir, name), 0o700))
	}
	must(t, thin(dir, "nightly", 2))
	entries, err := os.ReadDir(dir)
	must(t, err)
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if !slices.Equal(left, []string{"20250101T000000Z-manual", "20260102T000000Z-nightly", "20260103T000000Z-nightly"}) {
		t.Fatal(left)
	}
}

// install.sh proves the first download with the same cosign program that updates use.
func TestInstallScriptPinsTheSameCosign(t *testing.T) {
	raw, err := os.ReadFile("../../../deploy/install.sh")
	must(t, err)
	for _, want := range []string{"COSIGN_VERSION=" + cosignVersion + "\n", cosignSum["amd64"], cosignSum["arm64"], releasesURL,
		strings.ReplaceAll(strings.Fields(trust)[1], "{version}", "${VERSION}"), strings.Fields(trust)[3]} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("install.sh lacks %q", want)
		}
	}
}
