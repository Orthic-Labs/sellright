package host

import (
	"bytes"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// The second half of scripts/release/rehearse-older-store.sh, which makes the store and names it here. The store's database
// goes through a backup, the loss of the server, and a restore on another one, by the code that `sellright` runs. systemd,
// the settings folder and the service itself are stand-ins: rehearse-host.sh has the real ones.
func TestOlderStoreRestores(t *testing.T) {
	db, data, engine := os.Getenv("OLDER_STORE_DATABASE"), os.Getenv("OLDER_STORE_DATA"), os.Getenv("OLDER_STORE_ENGINE")
	if db == "" {
		t.Skip("NOT RUN: scripts/release/rehearse-older-store.sh runs this")
	}
	c := newCluster(t)
	c.h.err = os.Stderr
	script, err := os.ReadFile("testdata/older-store/facts.sql")
	must(t, err)
	about := func(name string) string { return c.sql(t, name, string(script)) }
	before := about(db)
	if want, err := os.ReadFile(os.Getenv("OLDER_STORE_FACTS")); err != nil || strings.TrimSpace(string(want)) != before {
		t.Fatalf("%v\nthe migration changed the facts:\n%s\nwere\n%s", err, before, want)
	}
	files, err := treeOf(data)
	must(t, err)

	old, other := kit{ID: "older-kit", MasterKey: os.Getenv("OLDER_STORE_KEY")}, kit{ID: "new-kit", MasterKey: strings.Repeat("5e", 32)}
	// A payment credential, sealed as the admin page does it.
	const store = "00000000-0000-4000-8000-0000000000a1"
	sealer, err := secrets.ParseKey(old.MasterKey)
	must(t, err)
	e, err := sealer.Seal("made-up-credential", "store:"+store+":stripe:live:secretKey")
	must(t, err)
	c.sql(t, db, fmt.Sprintf("INSERT INTO store_secret (store_id, provider, mode, field, key_version, iv, ciphertext, auth_tag) VALUES ('%s', 'stripe', 'live', 'secretKey', %d, '%s', '%s', '%s');", store, e.V, e.IV, e.CT, e.Tag))

	dir := t.TempDir()
	set, err := c.h.makeSet(dir, "manual", c.port, db, data, old)
	must(t, err)

	// The other server: a new installation with its own database, files and key.
	app, owner := testdb.Env(t)
	at := func(address, name string) string {
		u, err := url.Parse(address)
		must(t, err)
		u.Path = "/" + name
		return u.String()
	}
	template, err := url.Parse(owner)
	must(t, err)
	id := fmt.Sprintf("%08x", rand.Uint32())
	r := record{Version: "0.1.2", Live: "host_" + id + "_live_test", Next: "host_" + id + "_next_test", Previous: "host_" + id + "_previous_test", Work: filepath.Join(dir, "work")}
	c.database(t, r.Live, strings.TrimPrefix(template.Path, "/"))
	must(t, os.MkdirAll(r.Work, 0o700))
	for _, name := range []string{"data/assets/theirs", "data/downloads/theirs"} {
		must(t, os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o700))
		must(t, os.WriteFile(filepath.Join(dir, name), []byte("new installation"), 0o600))
	}
	settings := "SELLRIGHT_MASTER_KEY=" + other.MasterKey + "\nRECOVERY_KIT_ID=" + other.ID + "\n"
	must(t, os.WriteFile(filepath.Join(dir, "sellright.env"), []byte(settings), 0o600))
	must(t, os.WriteFile(filepath.Join(dir, "kit.json"), []byte("the new installation's kit"), 0o600))

	if _, err := c.h.examine(t.TempDir(), set, filepath.Join(dir, "data"), "0.1.2", other); err == nil {
		t.Fatal("the new installation's own kit was taken for the old store's")
	}
	found, err := c.h.examine(r.Work, set, filepath.Join(dir, "data"), "9.0.0", old)
	must(t, err)
	if found.unbound || len(found.missing) > 0 {
		t.Fatalf("%+v", found)
	}
	run := func(database, key string, args ...string) (string, error) {
		var out bytes.Buffer
		err := c.h.run(step{name: engine, args: args, stdout: &out, env: []string{"NODE_ENV=test", "DATABASE_URL=" + database, "SELLRIGHT_MASTER_KEY=" + key, "FUNCTIONAL_CHECK_STORE_SLUG=older"}})
		return out.String(), err
	}
	must(t, c.h.createDatabase(c.port, r.Next))
	t.Cleanup(func() { must(t, c.h.dropDatabase(c.port, r.Next)) })
	must(t, c.h.load(c.port, r.Next, filepath.Join(r.Work, dumpPart)))
	// As in a real restore, the database's owner does this, whom row-level security binds.
	template.User = url.User("sellright")
	owner = template.String()
	_, err = run(at(owner, r.Next), old.MasterKey, "migrate")
	must(t, err)
	sealed, err := run(at(owner, r.Next), old.MasterKey, "data-check")
	must(t, err)
	if !strings.Contains(sealed, "PASS sealed — 2 stored secret(s)") {
		t.Fatalf("not every stored secret was looked at: %s", sealed)
	}
	if out, err := run(at(owner, r.Next), other.MasterKey, "data-check", "sealed"); err == nil {
		t.Fatalf("another key opens the stored secrets: %s", out)
	}

	s := &stand{t: t, c: c, running: true, enabled: true, closed: true, fail: map[string]int{}, after: map[string]int{}}
	s.p = s.promotion(r, dir)
	s.p.say = c.h.say
	checked := ""
	s.p.open = func() (err error) {
		s.running = true
		checked, err = run(at(app, r.Live), old.MasterKey, "functional-check")
		return err
	}
	must(t, s.p.begin(time.Now()))
	newSettings, newKit, err := c.h.taken(s.p, old)
	must(t, err)
	must(t, s.p.run(newSettings, newKit))
	t.Cleanup(func() { must(t, c.h.dropDatabase(c.port, r.Live)) })

	if after := about(r.Live); after != before {
		t.Fatalf("the restored store differs:\n%s\nwas\n%s", after, before)
	}
	restored, err := treeOf(filepath.Join(dir, "data"))
	must(t, err)
	if !maps.Equal(files, restored) {
		t.Fatalf("the files differ: %v, want %v", restored, files)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "sellright.env")); err != nil || !strings.Contains(string(raw), "SELLRIGHT_MASTER_KEY="+old.MasterKey) || !s.running || exists(s.p.at) {
		t.Fatal("the key was not taken over", err)
	}
	for _, want := range []string{"PASS catalog — 6 product(s) visible", "PASS cart — created, priced"} {
		if !strings.Contains(checked, want) {
			t.Fatalf("the engine on the restored store: %s", checked)
		}
	}
	names := slices.DeleteFunc(slices.Sorted(maps.Keys(files)), func(name string) bool { return files[name] == "folder" })
	fmt.Printf("FACTS (old schema = migrated = restored)\n%s\nFILES %d, the same bytes\n%s%s", before, len(names), sealed, checked)
}
