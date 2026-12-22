package releases

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/admincatalog/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func hashOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// normalise is the generator's made-up check of the first policy's bodies.
func normalise(ownStore string) func(context.Context, Body, Publisher) (Body, error) {
	return func(_ context.Context, b Body, by Publisher) (Body, error) {
		var sent struct{ Signature *string }
		_ = json.Unmarshal(b.Sent, &sent)
		var manifest struct{ Reject, Rename, Normalise bool }
		_ = json.Unmarshal(b.Manifest, &manifest)
		switch {
		case sent.Signature != nil && *sent.Signature == "bad" || manifest.Reject:
			panic("private reason " + b.AppKey)
		case manifest.Rename:
			b.AppKey = "other"
		case manifest.Normalise:
			kind := "admin"
			if by.Service {
				kind = "service"
			}
			b.Version += "+n"
			var err error
			if b.Manifest, err = json.Marshal(map[string]any{"by": kind, "signature": sent.Signature, "own": by.StoreID == ownStore}); err != nil {
				return b, errors.New("unwritable")
			}
		}
		return b, nil
	}
}

func policiesFor(mode, slugA, slugB, storeA string) []Policy {
	switch mode {
	case "none":
		return nil
	case "any":
		return []Policy{{Name: "every", Credential: &Credential{SHA256: hashOf("release-token-every"), StoreSlug: slugB}}}
	}
	return []Policy{
		{Name: "first", Apps: []string{"alpha", "beta"}, Channels: []string{"stable", "beta"}, RepointArtifacts: true,
			Credential: &Credential{SHA256: strings.ToUpper(hashOf("release-token-a")), StoreSlug: slugA}, Validate: normalise(storeA)},
		{Name: "second", Apps: []string{"gamma"}},
		{Name: "third", Apps: []string{"delta"}, Credential: &Credential{SHA256: hashOf("release-token-d"), StoreSlug: "nowhere-shop"}},
	}
}

func TestMatchesTypeScript(t *testing.T) {
	db := testdb.Open(t, "4")
	own := testdb.Owner(t)
	ctx := context.Background()
	owner := replay.Owner{Exec: func(sql string) error { _, err := own.Exec(ctx, sql); return err }, Texts: func(sql string) (out []string, err error) {
		rows, err := own.Query(ctx, sql)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return out, rows.Err()
	}}
	replay.Run(t, "releases.jsonl.gz", "ENGINE_RELEASES_CORPUS", owner, func(w *replay.World) (http.Handler, func()) {
		note := strings.Split(w.Managed, "|")
		if len(note) != 3 {
			t.Fatalf("scenario note %q", w.Managed)
		}
		var storeA string
		if err := own.QueryRow(ctx, "SELECT id FROM store WHERE slug = $1", note[1]).Scan(&storeA); err != nil {
			t.Fatal(err)
		}
		config, err := auth.ConfigFromLookup(func(string) (string, bool) { return "", false })
		if err != nil {
			t.Fatal(err)
		}
		sessions := auth.New(config, db, slog.New(slog.DiscardHandler))
		s, err := New(Deps{DB: db, Auth: sessions, Stores: stores.NewResolver(db, false, "damned", nil).BySlug, Policies: policiesFor(note[0], note[1], note[2], storeA)})
		if err != nil {
			t.Fatal(err)
		}
		h, err := replay.Stack(s.Routes(), sessions, nil)
		if err != nil {
			t.Fatal(err)
		}
		return h, func() {}
	})
}

func TestPoliciesThatConflictStopTheStart(t *testing.T) {
	good := hashOf("a")
	credential := func(hash, slug string) *Credential { return &Credential{SHA256: hash, StoreSlug: slug} }
	for _, c := range []struct {
		name     string
		policies []Policy
		want     string // "" accepts
	}{
		{"none", nil, ""},
		{"separate", []Policy{{Name: "a", Apps: []string{"x"}, Credential: credential(good, "s")}, {Name: "b", Apps: []string{"y"}}}, ""},
		{"short hash", []Policy{{Name: "a", Credential: credential("abc", "s")}}, `plugin "a": invalid release service credential (needs 64-hex sha256 and storeSlug)`},
		{"no store", []Policy{{Name: "a", Credential: credential(good, "")}}, `plugin "a": invalid release service credential (needs 64-hex sha256 and storeSlug)`},
		{"no apps", []Policy{{Name: "a", Apps: []string{}}}, `plugin "a": release registration claims an empty app list`},
		{"same app", []Policy{{Name: "a", Apps: []string{"x", "y"}}, {Name: "b", Apps: []string{"y"}}}, `release registration conflict: plugins "a" and "b" both claim app y`},
		{"catch-all", []Policy{{Name: "a"}, {Name: "b", Apps: []string{"y"}}}, `release registration conflict: plugins "a" and "b" both claim app (catch-all)`},
		{"shared credential", []Policy{{Name: "a", Apps: []string{"x"}, Credential: credential(good, "s")}, {Name: "b", Apps: []string{"y"}, Credential: credential(strings.ToUpper(good), "t")}},
			`release registration conflict: plugins "a" and "b" share a service credential`},
	} {
		got := ""
		if _, err := New(Deps{Policies: c.policies}); err != nil {
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
