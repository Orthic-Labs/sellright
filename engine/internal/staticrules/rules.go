// Package staticrules checks source-level rules the compiler cannot express. The tests run them on the engine and also
// on deliberately broken copies, so a rule that stops catching anything fails too.
package staticrules

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
)

type Violation struct{ File, Rule, Detail string }

// poolOwners are the only packages allowed to import a Postgres driver package.
// migrator holds its own owner connections for DDL; only the operator commands may import it (see migratorUsers). container
// makes the roles and the database, with the administrator's connection, before anything serves.
var poolOwners = map[string]bool{"internal/tenancy": true, "internal/testdb": true, "internal/migrator": true, "internal/container": true}

// migratorUsers may reach the migrator. Nothing that serves requests or runs jobs applies a migration.
var migratorUsers = map[string]bool{"internal/operator": true}

// Check walks root, the module directory.
func Check(root string) ([]Violation, error) {
	var out []Violation
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		dir := filepath.ToSlash(filepath.Dir(rel))
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, im := range f.Imports {
			p, _ := strconv.Unquote(im.Path.Value)
			if (strings.HasPrefix(p, "github.com/jackc/") || p == "database/sql") && !poolOwners[dir] {
				out = append(out, Violation{rel, "pool-ownership", "imports " + p + "; store SQL goes through tenancy.WithStore"})
			}
			if p == "github.com/Orthic-Labs/sellright/engine/internal/migrator" && !migratorUsers[dir] && !strings.HasSuffix(path, "_test.go") {
				out = append(out, Violation{rel, "migrate-only-by-command", "imports the migrator"})
			}
			if p == "github.com/Orthic-Labs/sellright/engine/internal/testdb" && !strings.HasSuffix(path, "_test.go") {
				out = append(out, Violation{rel, "test-only", "imports the test database helper"})
			}
		}
		if dir == "internal/tenancy" && !strings.HasSuffix(path, "_test.go") {
			out = append(out, exportedPools(rel, f)...)
		}
		return nil
	})
	return out, err
}

// exportedPools reports an exported field, function or method of tenancy whose type names pgxpool.
func exportedPools(file string, f *ast.File) []Violation {
	var out []Violation
	leaks := func(n ast.Node) (found bool) {
		if n == nil {
			return false
		}
		ast.Inspect(n, func(n ast.Node) bool {
			if s, ok := n.(*ast.SelectorExpr); ok {
				if x, ok := s.X.(*ast.Ident); ok && x.Name == "pgxpool" {
					found = true
				}
			}
			return !found
		})
		return
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Name.IsExported() && d.Type.Results != nil && leaks(d.Type.Results) {
				out = append(out, Violation{file, "pool-ownership", "exported " + d.Name.Name + " returns a pool"})
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					if st, ok := spec.Type.(*ast.StructType); ok {
						for _, fd := range st.Fields.List {
							for _, n := range fd.Names {
								if n.IsExported() && leaks(fd.Type) {
									out = append(out, Violation{file, "pool-ownership", spec.Name.Name + "." + n.Name + " exposes a pool"})
								}
							}
							if len(fd.Names) == 0 && leaks(fd.Type) {
								out = append(out, Violation{file, "pool-ownership", spec.Name.Name + " embeds a pool"})
							}
						}
					}
				case *ast.ValueSpec:
					for _, n := range spec.Names {
						if n.IsExported() && leaks(spec.Type) {
							out = append(out, Violation{file, "pool-ownership", n.Name + " exposes a pool"})
						}
					}
				}
			}
		}
	}
	return out
}
