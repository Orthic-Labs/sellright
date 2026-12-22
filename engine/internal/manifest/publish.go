package manifest

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

// The layout is shared with the TypeScript engine, and either engine can build on a generation the other one wrote:
//
//	owner.json                       the store this directory belongs to
//	current -> generations/<uuid>    replaced by rename, so a reader sees one whole generation or the other
//	generations/<uuid>/shop-catalog.json, shop-catalog.v2.json, products/<slug>.json, products-v2/<slug>.json, marker.json
//
// Files never change once published. A generation for one product hard-links the files of all the others.

var (
	generationShape = regexp.MustCompile(`^[0-9a-f-]{36}$`)
	pointerShape    = regexp.MustCompile(`^generations/[0-9a-f-]{36}$`)
	slugShape       = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	digestShape     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	digits          = regexp.MustCompile(`^[0-9]+$`)

	errUntrusted = errors.New("Catalog file is not a trusted regular file")
	errForeign   = errors.New("Refusing foreign catalog destination")
	errSlug      = errors.New("Invalid or duplicate product slug")
	// errReuse discards a staged generation: a file it wanted to reuse changed. The caller rebuilds from the database once.
	errReuse = errors.New("Catalog reuse changed during publication")
)

const (
	keepFor      = 10 * time.Minute // a reader that resolved "current" may still be reading an older generation
	fsyncAtATime = 16
	dirMode      = 0o755
	fileMode     = 0o644
)

// identity pins a file's exact inode state. Numbers are text because they exceed what the other engine can hold.
type identity struct {
	Dev     string `json:"dev"`
	Ino     string `json:"ino"`
	Mode    string `json:"mode"`
	UID     string `json:"uid"`
	GID     string `json:"gid"`
	Size    string `json:"size"`
	MtimeNs string `json:"mtimeNs"`
	CtimeNs string `json:"ctimeNs"`
	Nlink   string `json:"nlink"`
}

func (i identity) valid() bool {
	for _, s := range []string{i.Dev, i.Ino, i.Mode, i.UID, i.GID, i.Size, i.MtimeNs, i.CtimeNs, i.Nlink} {
		if !digits.MatchString(s) {
			return false
		}
	}
	return true
}

// sameContent ignores what making or removing a hard link changes.
func (i identity) sameContent(o identity) bool {
	i.CtimeNs, i.Nlink, o.CtimeNs, o.Nlink = "", "", "", ""
	return i == o
}

func identityOf(f *os.File) (identity, error) {
	info, err := f.Stat()
	if err != nil {
		return identity{}, err
	}
	s, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || !trusted(s) {
		return identity{}, errUntrusted
	}
	u := func(n uint64) string { return strconv.FormatUint(n, 10) }
	return identity{u(uint64(s.Dev)), u(s.Ino), u(uint64(s.Mode)), u(uint64(s.Uid)), u(uint64(s.Gid)), strconv.FormatInt(s.Size, 10),
		strconv.FormatInt(s.Mtim.Nano(), 10), strconv.FormatInt(s.Ctim.Nano(), 10), u(uint64(s.Nlink))}, nil
}

// trusted: owned by this process's user or root, and writable by nobody else.
func trusted(s *syscall.Stat_t) bool {
	return (int(s.Uid) == os.Geteuid() || s.Uid == 0) && s.Mode&0o022 == 0
}

func trustedDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if s, ok := info.Sys().(*syscall.Stat_t); !ok || !info.IsDir() || !trusted(s) {
		return errors.New("Untrusted catalog directory")
	}
	return nil
}

// openTrusted never follows a link and never blocks on a pipe.
func openTrusted(path string) (*os.File, identity, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, identity{}, err
	}
	id, err := identityOf(f)
	if err != nil {
		_ = f.Close()
		return nil, identity{}, err
	}
	return f, id, nil
}

func trustedIdentity(path string) (identity, error) {
	f, id, err := openTrusted(path)
	if err != nil {
		return identity{}, err
	}
	return id, f.Close()
}

func readJSON(path string, into any) error {
	f, _, err := openTrusted(path)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, into)
}

type inventoryFile struct {
	Digest   string   `json:"digest"`
	Identity identity `json:"identity"`
}

type inventory struct {
	Version int                      `json:"version"`
	V1      map[string]inventoryFile `json:"v1"`
	V2      map[string]inventoryFile `json:"v2"`
}

type marker struct {
	Format      int        `json:"format"`
	Source      string     `json:"source"`
	StoreSlug   string     `json:"storeSlug"`
	Generation  string     `json:"generation"`
	GeneratedAt string     `json:"generatedAt"`
	Inventory   *inventory `json:"inventory"`
}

type owner struct {
	Source    string `json:"source"`
	StoreSlug string `json:"storeSlug"`
}

const source = "sellright"

// reusable is a published generation that a scoped publication may take files from.
type reusable struct {
	generation string
	v1, v2     []listed
	files      inventory
}

// readReusable returns the current generation, or nil when there is none that can be trusted in every detail.
func readReusable(dir, storeSlug string) *reusable {
	root, err := filepath.Abs(dir)
	if err != nil || trustedDir(root) != nil {
		return nil
	}
	pointer, err := os.Readlink(filepath.Join(root, "current"))
	if err != nil || !pointerShape.MatchString(pointer) {
		return nil
	}
	target := filepath.Join(root, pointer)
	for _, d := range []string{filepath.Join(root, "generations"), target, filepath.Join(target, "products"), filepath.Join(target, "products-v2")} {
		if trustedDir(d) != nil {
			return nil
		}
	}
	r := &reusable{generation: filepath.Base(pointer)}
	var m marker
	if readJSON(filepath.Join(target, "marker.json"), &m) != nil || m.Source != source || m.StoreSlug != storeSlug || m.Generation != r.generation || m.Inventory == nil || m.Inventory.Version != 1 {
		return nil
	}
	r.files = *m.Inventory
	var ok1, ok2 bool
	r.v1, ok1 = readManifest(filepath.Join(target, "shop-catalog.json"), r.files.V1)
	r.v2, ok2 = readManifest(filepath.Join(target, "shop-catalog.v2.json"), r.files.V2)
	if !ok1 || !ok2 || len(r.v1) != len(r.v2) {
		return nil
	}
	slugs := map[string]bool{}
	for _, e := range r.v1 {
		slugs[e.slug] = true
	}
	for _, e := range r.v2 {
		if !slugs[e.slug] {
			return nil
		}
	}
	return r
}

func readManifest(path string, files map[string]inventoryFile) ([]listed, bool) {
	var m envelope
	if readJSON(path, &m) != nil || m.Products == nil || m.TotalItems != len(m.Products) || len(files) != len(m.Products) {
		return nil, false
	}
	compare := comparer()
	seen := map[string]bool{}
	out := make([]listed, len(m.Products))
	for i, raw := range m.Products {
		var p struct{ ID, Slug, Name *string }
		if json.Unmarshal(raw, &p) != nil || p.ID == nil || p.Slug == nil || p.Name == nil || !slugShape.MatchString(*p.Slug) || seen[*p.Slug] {
			return nil, false
		}
		f, listedFile := files[*p.Slug]
		if !listedFile || !digestShape.MatchString(f.Digest) || !f.Identity.valid() || i > 0 && compare(out[i-1].name, *p.Name) > 0 {
			return nil, false
		}
		seen[*p.Slug] = true
		out[i] = listed{*p.ID, *p.Slug, *p.Name, raw}
	}
	return out, true
}

// generation is what publish writes: whole documents, new detail files, and the slugs whose files come from another one.
type generation struct {
	manifest1, manifest2 []byte
	details1, details2   []detail
	from                 *reusable
	reuse                []string
}

func (g *generation) fill(now string, v1, v2 []listed, b *built) (err error) {
	g.details1, g.details2 = b.details1, b.details2
	if g.manifest1, err = document(now, v1); err != nil {
		return err
	}
	g.manifest2, err = document(now, v2)
	return err
}

func checkSlugs(lists ...[]detail) error {
	for _, details := range lists {
		seen := map[string]bool{}
		for _, d := range details {
			if !slugShape.MatchString(d.slug) || seen[d.slug] {
				return errSlug
			}
			seen[d.slug] = true
		}
	}
	return nil
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails: the runtime aborts the process instead
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func digest(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }

// previousPointer returns what "current" names after checking that this store wrote it, or "" when nothing is published.
func previousPointer(root, storeSlug string) (string, error) {
	pointer, err := os.Readlink(filepath.Join(root, "current"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !pointerShape.MatchString(pointer) {
		return "", errors.New("Refusing foreign catalog pointer")
	}
	var m marker
	if err := readJSON(filepath.Join(root, pointer, "marker.json"), &m); errors.Is(err, fs.ErrNotExist) {
		return "", errors.New("Current catalog marker is missing")
	} else if err != nil {
		return "", err
	}
	if m.Source != source || m.StoreSlug != storeSlug {
		return "", errForeign
	}
	return pointer, nil
}

// claim makes the directory this store's, or fails when it is another's. The first of two simultaneous claims wins.
func claim(root, storeSlug string) error {
	path := filepath.Join(root, "owner.json")
	mine, err := jsonx.Marshal(owner{source, storeSlug})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err == nil {
		_, err = f.Write(mine)
		return errors.Join(err, f.Close())
	}
	if !errors.Is(err, fs.ErrExist) {
		return err
	}
	var o owner
	for tries := 0; ; tries++ { // the winner may not have written it yet
		if err = readJSON(path, &o); err == nil || tries == 50 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		return err
	}
	if o.Source != source || o.StoreSlug != storeSlug {
		return errForeign
	}
	return nil
}

func syncPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func syncAll(paths []string) error {
	var wg sync.WaitGroup
	slots, errs := make(chan struct{}, fsyncAtATime), make([]error, len(paths))
	for i, p := range paths {
		slots <- struct{}{}
		wg.Go(func() {
			errs[i] = syncPath(p)
			<-slots
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// stage collects the files of a generation that is not visible yet.
type stage struct {
	root, target string
	written      []string // still to be flushed to disk
}

func (s *stage) write(name string, b []byte) error {
	path := filepath.Join(s.target, name)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return err
	}
	if _, err = f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	s.written = append(s.written, path)
	return f.Close()
}

func (s *stage) details(folder string, details []detail, files map[string]inventoryFile) error {
	for _, d := range details {
		name := filepath.Join(folder, d.slug+".json")
		if err := s.write(name, d.json); err != nil {
			return err
		}
		id, err := trustedIdentity(filepath.Join(s.target, name))
		if err != nil {
			return err
		}
		files[d.slug] = inventoryFile{digest(d.json), id}
	}
	return nil
}

// adopt takes one published file into the new generation: by hard link, or by a verified copy where links are not possible.
func (s *stage) adopt(previous, name string, want inventoryFile) (inventoryFile, error) {
	from, to := filepath.Join(s.root, previous, name), filepath.Join(s.target, name)
	f, before, err := openTrusted(from)
	if err != nil {
		return inventoryFile{}, err
	}
	defer f.Close() // held open so that the name cannot be pointed at another file meanwhile
	if before != want.Identity {
		return inventoryFile{}, errReuse
	}
	if err := os.Link(from, to); err != nil {
		unsupported := false
		for _, e := range []error{syscall.EXDEV, syscall.EPERM, syscall.EOPNOTSUPP, syscall.ENOTSUP, syscall.ENOSYS, syscall.EMLINK} {
			unsupported = unsupported || errors.Is(err, e)
		}
		if !unsupported {
			return inventoryFile{}, err
		}
		b, err := io.ReadAll(f)
		if err != nil {
			return inventoryFile{}, err
		}
		if after, err := identityOf(f); err != nil || after != before || digest(b) != want.Digest {
			return inventoryFile{}, errReuse
		}
		if err := s.write(name, b); err != nil {
			return inventoryFile{}, err
		}
		id, err := trustedIdentity(to)
		return inventoryFile{want.Digest, id}, err
	}
	after, err := identityOf(f)
	if err != nil {
		return inventoryFile{}, err
	}
	linked, err := trustedIdentity(to)
	if err != nil || !after.sameContent(before) || linked != after {
		return inventoryFile{}, errReuse
	}
	return inventoryFile{want.Digest, linked}, nil
}

// clean removes this store's generations that no reader can still be using. Anything it cannot identify stays.
func clean(generations, storeSlug, keep, previous string, now time.Time) {
	entries, err := os.ReadDir(generations)
	if err != nil || trustedDir(generations) != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		dir := filepath.Join(generations, name)
		var m marker
		if !generationShape.MatchString(name) || name == keep || "generations/"+name == previous || trustedDir(dir) != nil || readJSON(filepath.Join(dir, "marker.json"), &m) != nil {
			continue
		}
		at, err := time.Parse(time.RFC3339, m.GeneratedAt)
		if err == nil && m.Source == source && m.StoreSlug == storeSlug && m.Generation == name && now.Sub(at) > keepFor {
			_ = os.RemoveAll(dir)
		}
	}
}

// publish stages g beside the current generation, flushes it to disk and then swaps "current" with one rename. A failure at
// any point leaves the published generation as it was.
func publish(dir, storeSlug string, g *generation, now func() time.Time) (_ Published, err error) {
	if dir == "" || !slugShape.MatchString(storeSlug) {
		return Published{}, errors.New("Invalid catalog destination or store")
	}
	if err := checkSlugs(g.details1, g.details2); err != nil {
		return Published{}, err
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return Published{}, err
	}
	generations := filepath.Join(root, "generations")
	if err := os.MkdirAll(generations, dirMode); err != nil {
		return Published{}, err
	}
	previous, err := previousPointer(root, storeSlug)
	if err != nil {
		return Published{}, err
	}
	if g.from != nil {
		if previous != "generations/"+g.from.generation {
			return Published{}, errReuse // another publisher was faster
		}
		for _, d := range []string{root, generations, filepath.Join(root, previous), filepath.Join(root, previous, "products"), filepath.Join(root, previous, "products-v2")} {
			if trustedDir(d) != nil {
				return Published{}, errReuse
			}
		}
	}
	if err := claim(root, storeSlug); err != nil {
		return Published{}, err
	}
	id := newUUID()
	s := &stage{root: root, target: filepath.Join(generations, id)}
	pointer := filepath.Join(root, ".current-"+id)
	published := false
	if err := os.Mkdir(s.target, dirMode); err != nil {
		return Published{}, err
	}
	defer func() {
		_ = os.Remove(pointer)
		if !published {
			_ = os.RemoveAll(s.target)
		}
	}()
	files := inventory{1, map[string]inventoryFile{}, map[string]inventoryFile{}}
	formats := []struct {
		document string
		body     []byte
		folder   string
		details  []detail
		files    map[string]inventoryFile
		pinned   func(*reusable) map[string]inventoryFile
	}{
		{"shop-catalog.json", g.manifest1, "products", g.details1, files.V1, func(r *reusable) map[string]inventoryFile { return r.files.V1 }},
		{"shop-catalog.v2.json", g.manifest2, "products-v2", g.details2, files.V2, func(r *reusable) map[string]inventoryFile { return r.files.V2 }},
	}
	for _, f := range formats {
		if err := os.Mkdir(filepath.Join(s.target, f.folder), dirMode); err != nil {
			return Published{}, err
		}
		if err := s.write(f.document, f.body); err != nil {
			return Published{}, err
		}
		if err := s.details(f.folder, f.details, f.files); err != nil {
			return Published{}, err
		}
		for _, slug := range g.reuse {
			want, known := f.pinned(g.from)[slug]
			if _, fresh := f.files[slug]; fresh || !known {
				return Published{}, errReuse
			}
			got, err := s.adopt(previous, filepath.Join(f.folder, slug+".json"), want)
			if err != nil {
				return Published{}, errors.Join(errReuse, err)
			}
			f.files[slug] = got
		}
	}
	// Removing an old generation changes the link count of files shared with it, so it comes before the final inventory.
	clean(generations, storeSlug, id, previous, now())
	for _, f := range formats {
		for slug, entry := range f.files {
			last, err := trustedIdentity(filepath.Join(s.target, f.folder, slug+".json"))
			if err != nil || !last.sameContent(entry.Identity) {
				return Published{}, errors.Join(errReuse, err)
			}
			entry.Identity = last
			f.files[slug] = entry
		}
	}
	m, err := jsonx.Marshal(marker{2, source, storeSlug, id, jsval.ISO(now()), &files})
	if err != nil {
		return Published{}, err
	}
	if err := s.write("marker.json", m); err != nil {
		return Published{}, err
	}
	// The bytes and the directory entries must be on disk before "current" names them, or a power loss could leave it
	// pointing at empty files. Linked files were flushed when their own generation was published.
	if err := syncAll(s.written); err != nil {
		return Published{}, err
	}
	if err := syncAll([]string{filepath.Join(s.target, "products"), filepath.Join(s.target, "products-v2"), s.target, generations}); err != nil {
		return Published{}, err
	}
	if err := os.Symlink("generations/"+id, pointer); err != nil {
		return Published{}, err
	}
	if err := os.Rename(pointer, filepath.Join(root, "current")); err != nil {
		return Published{}, err
	}
	published = true
	if err := syncPath(root); err != nil {
		return Published{}, err
	}
	return Published{id, len(g.details1) + len(g.reuse)}, nil
}
