package host

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// goods is a shop's database and folders, with two pictures and a download that rows name.
type goods struct {
	t        *testing.T
	c        cluster
	db, data string
	sets     string
	kit      kit
	log      *bytes.Buffer
}

const kept1, goes = "shop/2026-01/kept.webp", "shop/2026-01/goes.webp"

func newGoods(t *testing.T) *goods {
	c := newCluster(t)
	if !exists(pgBin + "pg_dump") {
		t.Skip("NOT RUN: needs the PostgreSQL " + pgMajor + " client programs in " + pgBin)
	}
	_, owner := testdb.Env(t)
	u, err := url.Parse(owner)
	must(t, err)
	g := &goods{t: t, c: c, db: fmt.Sprintf("host_%08x_goods_test", rand.Uint32()), data: filepath.Join(t.TempDir(), "data"), sets: t.TempDir(),
		kit: kit{ID: "kit-a", MasterKey: strings.Repeat("ab", 32)}, log: &bytes.Buffer{}}
	c.h.err = g.log
	c.database(t, g.db, strings.TrimPrefix(u.Path, "/"))
	c.sql(t, g.db, `
INSERT INTO store (id, slug, name, currency) VALUES ('00000000-0000-4000-8000-000000000001', 'goods', 'Goods', 'USD');
INSERT INTO asset (store_id, path) SELECT '00000000-0000-4000-8000-000000000001', p FROM unnest(ARRAY['`+kept1+`', '`+goes+`', 'https://elsewhere.example/x.png', 'odd näme.webp']) p;
INSERT INTO app_release (id, store_id, app_key, version, channel, platform, manifest) VALUES ('00000000-0000-4000-8000-000000000002', '00000000-0000-4000-8000-000000000001', 'app', '1.0.0', 'stable', 'mac', '{}');
INSERT INTO download_artifact (store_id, app_release_id, artifact_key, path) SELECT '00000000-0000-4000-8000-000000000001', '00000000-0000-4000-8000-000000000002', p, p
  FROM unnest(ARRAY['app/file.zip', '`+filepath.Join(g.data, "downloads/absolute.zip")+`', '/srv/elsewhere.zip', '../outside.zip', 'http://elsewhere.example/y.zip']) p;`)
	for _, name := range []string{"assets/" + kept1, "assets/" + goes, "assets/odd näme.webp", "assets/unnamed.txt", "downloads/app/file.zip", "downloads/absolute.zip"} {
		g.put(name, "bytes of "+name)
	}
	return g
}

func (g *goods) put(name, body string) {
	g.t.Helper()
	path := filepath.Join(g.data, name)
	must(g.t, os.MkdirAll(filepath.Dir(path), 0o700))
	must(g.t, os.WriteFile(path, []byte(body), 0o600))
}

func (g *goods) backup() (string, error) {
	return g.c.h.makeSet(g.sets, "manual", g.c.port, g.db, g.data, g.kit)
}

func (g *goods) examine(set string, k kit) (finding, string, error) {
	work := g.t.TempDir()
	found, err := g.c.h.examine(work, set, g.data, "9.0.0", k)
	return found, work, err
}

// during runs a script around the dump: $1 is the engine's own dump command.
func (g *goods) during(script string) {
	own := g.c.h.pg
	path := filepath.Join(g.t.TempDir(), "dump")
	psql := own("psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-p", g.c.port, "-d", g.db)
	must(g.t, os.WriteFile(path, []byte("#!/bin/sh\nset -e\nsql() { "+strings.Join(append([]string{psql.name}, psql.args...), " ")+" -c \"$1\" >&2; }\ndump() { "+own("pg_dump").name+" \"$@\"; }\n"+script+"\n"), 0o700))
	g.c.h.pg = func(name string, args ...string) step {
		s := own(name, args...)
		if name == "pg_dump" {
			s.name = path
		}
		return s
	}
}

func (g *goods) manifest(set string) (m manifestFile) {
	raw, err := os.ReadFile(filepath.Join(set, manifest))
	must(g.t, err)
	must(g.t, json.Unmarshal(raw, &m))
	return m
}

func TestSetBelongsTogether(t *testing.T) {
	g := newGoods(t)
	set, err := g.backup()
	must(t, err)
	if m := g.manifest(set); m.KitID != "kit-a" || len(m.Missing) != 0 {
		t.Fatalf("%+v", m)
	}
	found, work, err := g.examine(set, g.kit)
	must(t, err)
	if found.unbound || len(found.missing) > 0 {
		t.Fatalf("%+v", found)
	}
	for _, root := range []string{"assets", "downloads"} {
		want, err := treeOf(filepath.Join(g.data, root))
		must(t, err)
		have, err := treeOf(filepath.Join(work, "next", root))
		must(t, err)
		if !maps.Equal(want, have) {
			t.Fatalf("%s: %v, want %v", root, have, want)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(set, manifest)); err != nil || strings.Contains(string(raw), g.kit.MasterKey) {
		t.Fatal("the key is in the set", err)
	}
}

// The admin deletes a picture while the backup runs: the row, and then the file. The dump may still have the row.
func TestPictureDeletedDuringBackup(t *testing.T) {
	for name, script := range map[string]string{
		"after the dump":  "dump \"$@\"; sql \"DELETE FROM asset WHERE path = '" + goes + "'\"; rm %s",
		"before the dump": "sql \"DELETE FROM asset WHERE path = '" + goes + "'\"; rm %s; dump \"$@\"",
	} {
		t.Run(name, func(t *testing.T) {
			g := newGoods(t)
			g.during(fmt.Sprintf(script, filepath.Join(g.data, "assets", goes)))
			set, err := g.backup()
			must(t, err)
			if exists(filepath.Join(g.data, "assets", goes)) {
				t.Fatal("the picture was not deleted")
			}
			_, work, err := g.examine(set, g.kit)
			must(t, err)
			if raw, err := os.ReadFile(filepath.Join(work, "next/assets", goes)); err != nil || string(raw) != "bytes of assets/"+goes {
				t.Fatal(string(raw), err)
			}
		})
	}
}

func TestPictureAddedDuringBackup(t *testing.T) {
	g := newGoods(t)
	g.during("echo new > " + filepath.Join(g.data, "assets/new.webp") + "\nsql \"INSERT INTO asset (store_id, path) VALUES ('00000000-0000-4000-8000-000000000001', 'new.webp')\"\ndump \"$@\"")
	set, err := g.backup()
	must(t, err)
	found, work, err := g.examine(set, g.kit)
	must(t, err)
	if len(found.missing) > 0 || !isFile(filepath.Join(work, "next/assets/new.webp")) {
		t.Fatalf("%+v", found)
	}
}

// A row whose file came and went between the two looks: such a set is never given a name.
func TestIncompleteSetIsNotKept(t *testing.T) {
	g := newGoods(t)
	g.during("sql \"INSERT INTO asset (store_id, path) VALUES ('00000000-0000-4000-8000-000000000001', 'brief.webp')\"\ndump \"$@\"")
	if set, err := g.backup(); err == nil || !strings.Contains(err.Error(), "assets/brief.webp") {
		t.Fatal(set, err)
	}
	g.during("dump \"$@\" | head -c 1000; exit 1") // the dump stops half way
	if set, err := g.backup(); err == nil {
		t.Fatal(set)
	}
	left, err := os.ReadDir(g.sets)
	must(t, err)
	if len(left) != 0 {
		t.Fatalf("%v", left)
	}
}

// A file that the shop had lost before is not the backup's fault. The set says so, and restores.
func TestFileGoneBeforeBackup(t *testing.T) {
	g := newGoods(t)
	must(t, os.Remove(filepath.Join(g.data, "assets", goes)))
	set, err := g.backup()
	must(t, err)
	if m := g.manifest(set); len(m.Missing) != 1 || m.Missing[0] != "assets/"+goes || !strings.Contains(g.log.String(), "already gone before this backup: assets/"+goes) {
		t.Fatalf("%+v %s", m, g.log)
	}
	found, _, err := g.examine(set, g.kit)
	must(t, err)
	must(t, g.c.h.accept(found, false, ""))
}

// Damaged, incomplete, changed, or another kit's: refused, and the live files stay as they are.
func TestRefusedSets(t *testing.T) {
	g := newGoods(t)
	set, err := g.backup()
	must(t, err)
	live, err := treeOf(g.data)
	must(t, err)
	other := kit{ID: "kit-b", MasterKey: strings.Repeat("cd", 32)}
	change := func(name string, by func([]byte) []byte) func(string) {
		return func(dir string) {
			raw, err := os.ReadFile(filepath.Join(dir, name))
			must(t, err)
			must(t, os.WriteFile(filepath.Join(dir, name), by(raw), 0o600))
		}
	}
	remove := func(name string) func(string) {
		return func(dir string) { must(t, os.Remove(filepath.Join(dir, name))) }
	}
	last := func(raw []byte) []byte { raw[len(raw)-1] ^= 1; return raw }
	type refusal struct {
		change func(string)
		kit    kit
		want   string
	}
	cases := map[string]refusal{
		"another server's kit":   {nil, other, `the set needs kit "kit-a", and this is kit "kit-b"`},
		"a kit with another key": {nil, kit{ID: "kit-a", MasterKey: other.MasterKey}, "not its recovery kit"},
		"without its check code": {remove(proof), g.kit, "incomplete"},
		"another version written in": {change(manifest, func(raw []byte) []byte {
			return bytes.Replace(raw, []byte(`"appVersion": "`), []byte(`"appVersion": "0`), 1)
		}), g.kit, "manifest was changed"},
		"the kit's name taken out": {change(manifest, func(raw []byte) []byte { return bytes.Replace(raw, []byte("kitId"), []byte("other"), 1) }), g.kit, "not the recovery kit"},
	}
	for _, part := range parts {
		cases["damaged "+part] = refusal{change(part, last), g.kit, "manifest hash mismatch: " + part}
		cases["missing "+part] = refusal{remove(part), g.kit, "incomplete"}
	}
	for name, c := range cases {
		dir := filepath.Join(t.TempDir(), "set")
		must(t, os.CopyFS(dir, os.DirFS(set)))
		if c.change != nil {
			c.change(dir)
		}
		_, work, err := g.examine(dir, c.kit)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if strings.Contains(name, "kit") && exists(filepath.Join(work, dumpPart)) {
			t.Errorf("%s: more than the manifest was read", name)
		}
	}
	if now, err := treeOf(g.data); err != nil || !maps.Equal(live, now) {
		t.Fatal("the live files changed", err)
	}
}

// Sets of 0.1.0 to 0.1.2 name no kit and were not checked against their database. They restore, once the owner says so.
func TestOlderSets(t *testing.T) {
	g := newGoods(t)
	older := func() string {
		set, err := g.backup()
		must(t, err)
		m := g.manifest(set)
		m.KitID, m.Missing, m.AppVersion = "", nil, "0.1.2"
		raw, err := json.Marshal(m)
		must(t, err)
		must(t, os.WriteFile(filepath.Join(set, manifest), raw, 0o600))
		must(t, os.Remove(filepath.Join(set, proof)))
		to := filepath.Join(t.TempDir(), "set")
		must(t, os.Rename(set, to))
		return to
	}
	set := older()
	found, _, err := g.examine(set, g.kit)
	must(t, err)
	if !found.unbound || len(found.missing) != 0 {
		t.Fatalf("%+v", found)
	}
	if err := g.c.h.accept(found, false, "[data-check] PASS sealed"); err == nil || !strings.Contains(err.Error(), "--older-set") || !strings.Contains(g.log.String(), "does not say which recovery kit") {
		t.Fatal(err, g.log)
	}
	must(t, g.c.h.accept(found, true, "[data-check] PASS sealed"))

	// Its off-site copy opens with its kit alone, so the kit is proven.
	sealed := t.TempDir()
	for _, part := range append([]string{manifest}, parts...) {
		must(t, seal(filepath.Join(set, part), filepath.Join(sealed, part+".enc"), g.kit))
	}
	if found, _, err = g.examine(sealed, g.kit); err != nil || found.unbound {
		t.Fatal(found, err)
	}
	must(t, g.c.h.accept(found, false, ""))

	must(t, os.Remove(filepath.Join(g.data, "assets", goes)))
	if found, _, err = g.examine(older(), g.kit); err != nil || len(found.missing) != 1 || g.c.h.accept(found, false, "") == nil {
		t.Fatal(found, err)
	}
	must(t, g.c.h.accept(found, true, ""))
}

func TestParseCopy(t *testing.T) {
	n, err := parseCopy("SET x = 1;\nCOPY public.asset (id, \"type\", path) FROM stdin;\n1\timage\ta\\\\nb\\tc\n2\timage\t\\N\n\\.\n\nCOPY public.download_artifact (path, id) FROM stdin;\nd\t1\n\\.\n")
	must(t, err)
	if len(n.Assets) != 1 || n.Assets[0] != "a\\nb\tc" || len(n.Downloads) != 1 || n.Downloads[0] != "d" {
		t.Fatalf("%q", n)
	}
	for _, bad := range []string{"", "COPY public.asset (id) FROM stdin;\n1\n\\.\n", "COPY public.asset (id, path) FROM stdin;\n1\ta\n"} {
		if _, err := parseCopy(bad); err == nil {
			t.Errorf("%q was read", bad)
		}
	}
}
