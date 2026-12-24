package host

import (
	"archive/tar"
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// A release is a set of files on GitHub: one archive per processor for the engine and one for the storefront, SHA256SUMS over
// all of them, and the signature of SHA256SUMS. The signature is made by the release workflow under its own GitHub identity,
// and that identity names the version's tag: files of another repository, workflow, branch or version do not pass.
const (
	releasesURL   = "https://github.com/Orthic-Labs/sellright/releases"
	checksums     = "SHA256SUMS"
	signature     = "SHA256SUMS.sigstore.json"
	cosignVersion = "3.1.7"
	maxDownload   = 1 << 30
)

// trust is what cosign must find in the signature; {version} is the release's. The build that tests the installer sets its own.
var trust = "--certificate-identity https://github.com/Orthic-Labs/sellright/.github/workflows/release.yml@refs/tags/v{version} " +
	"--certificate-oidc-issuer https://token.actions.githubusercontent.com"

// cosignSum is the SHA-256 of the pinned cosign program per processor; install.sh holds the same.
var cosignSum = map[string]string{
	"amd64": "51c91de4d1a42872db0067b48518175e8cb08f6c1d53c21bdc8cb1c552f53afe",
	"arm64": "c84ae4e7cf6e53144927a255cc74f160d737d916332d2e78eec681ec33b90977",
}

func engineArchive(version string) string {
	return "sellright_" + version + "_linux_" + runtime.GOARCH + ".tar.gz"
}

func storefrontArchive(version string) string {
	return "sellright-storefront_" + version + "_linux_" + runtime.GOARCH + ".tar.gz"
}

var versionShape = regexp.MustCompile(`^(0|[1-9]\d{0,5})\.(0|[1-9]\d{0,5})\.(0|[1-9]\d{0,5})(?:-([0-9A-Za-z.-]{1,40}))?$`)

func parseVersion(v string) (string, error) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if !versionShape.MatchString(v) {
		return "", fmt.Errorf("%q is not a version", v)
	}
	return v, nil
}

// compareVersions orders two versions; a pre-release comes before its release, and pre-releases by their text.
func compareVersions(a, b string) int {
	x, y := versionShape.FindStringSubmatch(a), versionShape.FindStringSubmatch(b)
	if x == nil || y == nil {
		return cmp.Compare(a, b)
	}
	for i := 1; i <= 3; i++ {
		m, _ := strconv.Atoi(x[i])
		n, _ := strconv.Atoi(y[i])
		if m != n {
			return cmp.Compare(m, n)
		}
	}
	switch {
	case x[4] == y[4]:
		return 0
	case x[4] == "":
		return 1
	case y[4] == "":
		return -1
	}
	return cmp.Compare(x[4], y[4])
}

func (h *Host) base() string {
	return strings.TrimRight(cmp.Or(os.Getenv("SELLRIGHT_RELEASES_URL"), releasesURL), "/")
}

// latest is the newest published version. The answer is not signed; the release it names is, and update never goes back by it.
func (h *Host) latest() (string, error) {
	var body bytes.Buffer
	if err := h.download(h.base()+"/latest/download/VERSION", &body, 100); err != nil {
		return "", fmt.Errorf("cannot find out the newest version: %w", err)
	}
	return parseVersion(body.String())
}

func (h *Host) download(address string, into io.Writer, limit int64) error {
	req, err := http.NewRequestWithContext(h.ctx, http.MethodGet, address, nil)
	if err != nil {
		return errors.New("the address to download from cannot be read") // it may hold a password
	}
	shown := req.URL.Scheme + "://" + req.URL.Host + req.URL.Path
	client := http.Client{Timeout: 30 * time.Minute}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", shown, plainTLS(err))
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", shown, res.Status)
	}
	n, err := io.Copy(into, io.LimitReader(res.Body, limit+1))
	if err == nil && n > limit {
		err = fmt.Errorf("%s: larger than expected", shown)
	}
	return err
}

// obtain puts one file into dir: from the folder given with --files when it is there, otherwise from url.
func (h *Host) obtain(dir, name, url string) error {
	to, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer to.Close()
	if h.files != "" {
		from, err := os.Open(filepath.Join(h.files, name))
		if err == nil {
			defer from.Close()
			_, err = io.Copy(to, from)
			return errors.Join(err, to.Close())
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := h.download(url, to, maxDownload); err != nil {
		return err
	}
	return to.Close()
}

// cosign returns the path of the signature checker, and fetches it the first time.
func (h *Host) cosign() (string, error) {
	path, want := filepath.Join(homeDir, "cosign-"+cosignVersion), cosignSum[runtime.GOARCH]
	if sum, err := sumOf(path); err == nil && sum == want {
		return path, nil
	}
	dir, err := os.MkdirTemp(homeDir, ".cosign-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	name := "cosign-linux-" + runtime.GOARCH
	if err := h.obtain(dir, name, "https://github.com/sigstore/cosign/releases/download/v"+cosignVersion+"/"+name); err != nil {
		return "", err
	}
	got := filepath.Join(dir, name)
	if sum, err := sumOf(got); err != nil || sum != want {
		return "", errors.Join(err, errors.New("the signature checker (cosign) is not the expected file; nothing was installed"))
	}
	return path, errors.Join(os.Chmod(got, 0o755), os.Rename(got, path))
}

// fetch puts a release under releases/<version> once its signature and checksums are proven, and returns its folder. A folder
// that is there already was proven when it was made.
func (h *Host) fetch(version string, storefront bool) (string, error) {
	final := filepath.Join(releasesDir, version)
	if exists(programIn(final)) && (!storefront || exists(filepath.Join(final, "storefront"))) {
		return final, nil
	}
	cosign, err := h.cosign()
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(releasesDir, ".incoming-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	archives := []string{engineArchive(version)}
	if storefront {
		archives = append(archives, storefrontArchive(version))
	}
	h.say("Fetching SellRight %s...", version)
	for _, name := range append([]string{checksums, signature}, archives...) {
		if err := h.obtain(dir, name, h.base()+"/download/v"+version+"/"+name); err != nil {
			return "", err
		}
	}
	args := append([]string{"verify-blob", "--bundle", filepath.Join(dir, signature)}, strings.Fields(strings.ReplaceAll(trust, "{version}", version))...)
	if err := h.run(step{name: cosign, args: append(args, filepath.Join(dir, checksums))}); err != nil {
		return "", fmt.Errorf("the signature of SellRight %s does not check out; nothing was installed: %w", version, err)
	}
	sums, err := os.ReadFile(filepath.Join(dir, checksums))
	if err != nil {
		return "", err
	}
	tree := filepath.Join(dir, "tree")
	if err := os.Mkdir(tree, 0o755); err != nil {
		return "", err
	}
	for _, name := range archives {
		want, err := listed(sums, name)
		if err != nil {
			return "", err
		}
		if got, err := sumOf(filepath.Join(dir, name)); err != nil || got != want {
			return "", errors.Join(err, errors.New(name+" is damaged; nothing was installed"))
		}
		if err := unpack(filepath.Join(dir, name), tree); err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
	}
	// Readable by the services, which run it; written by root alone.
	if err := openFolders(tree); err != nil {
		return "", err
	}
	if err := os.RemoveAll(final); err != nil {
		return "", err
	}
	return final, os.Rename(tree, final)
}

func sumOf(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum := sha256.New()
	_, err = io.Copy(sum, f)
	return hex.EncodeToString(sum.Sum(nil)), err
}

// listed finds a file's digest in sha256sum's own format.
func listed(sums []byte, name string) (string, error) {
	lines := bufio.NewScanner(bytes.NewReader(sums))
	for lines.Scan() {
		sum, file, ok := strings.Cut(lines.Text(), "  ")
		if ok && file == name && len(sum) == 64 {
			return sum, nil
		}
	}
	return "", errors.New(checksums + " does not list " + name)
}

// unpack writes an archive of folders, files and links below dir. os.Root keeps every path and link target inside it.
func unpack(archive, dir string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	zipped, err := gzip.NewReader(bufio.NewReader(f))
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	entries := tar.NewReader(zipped)
	for {
		e, err := entries.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.Clean(e.Name)
		if name == "." {
			continue
		}
		if !filepath.IsLocal(name) {
			return fmt.Errorf("unsafe path %q", e.Name)
		}
		if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		switch e.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o755)
		case tar.TypeReg:
			err = place(root, name, entries, e.FileInfo().Mode().Perm()&0o111 != 0)
		case tar.TypeSymlink:
			if filepath.IsAbs(e.Linkname) || !filepath.IsLocal(filepath.Join(filepath.Dir(name), e.Linkname)) {
				return fmt.Errorf("unsafe link %q", e.Name)
			}
			err = root.Symlink(e.Linkname, name)
		default:
			return fmt.Errorf("unexpected entry %q", e.Name)
		}
		if err != nil {
			return err
		}
	}
}

// openFolders undoes this process's narrow umask on the folders of a release.
func openFolders(tree string) error {
	return filepath.WalkDir(tree, func(path string, e fs.DirEntry, err error) error {
		if err != nil || !e.IsDir() {
			return err
		}
		return os.Chmod(path, 0o755)
	})
}

func place(root *os.Root, name string, from io.Reader, runs bool) error {
	mode := fs.FileMode(0o644)
	if runs {
		mode = 0o755
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, from)
	return errors.Join(err, f.Chmod(mode), f.Close())
}

// installed is the version in use, "" when there is none.
func installed() string {
	target, err := os.Readlink(currentLink)
	if err != nil {
		return ""
	}
	return filepath.Base(target)
}

// use points /opt/sellright/current at a version in one move.
func use(version string) error {
	next := currentLink + ".next"
	if err := os.Remove(next); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return errors.Join(os.Symlink("releases/"+version, next), os.Rename(next, currentLink))
}

// prune removes every release but those in keep.
func prune(keep ...string) error {
	entries, err := os.ReadDir(releasesDir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		kept := false
		for _, v := range keep {
			kept = kept || e.Name() == v
		}
		if !kept {
			errs = append(errs, os.RemoveAll(filepath.Join(releasesDir, e.Name())))
		}
	}
	return errors.Join(errs...)
}
