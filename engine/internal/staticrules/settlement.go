package staticrules

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The settlement rule: only the files below may hold SQL that writes a money record or can make an order Paid. Every
// statement starts as text in the source, so the rule reads every string: constants of the package are substituted,
// concatenations joined, and what it cannot know becomes a hole. A write whose table is a hole is refused, not trusted.
//
// Out of its reach: text assembled a character at a time, or read from outside the binary. Tests are not checked; they
// seed rows as the database owner. A test support package (its name ends in "test") counts as tests, and in return nothing
// but tests and other support packages may import it.
var moneyWriters = map[string][]string{
	"payment":                      {"internal/settlement/record.go"},
	"subscription_invoice_payment": {"internal/settlement/record.go"},
	"order":                        {"internal/settlement/record.go"}, // only writes that can set Paid, and deletes
	"settlement_operation":         {"internal/settlement/record.go", "internal/settlement/effects.go"},
	"order_pending_effect":         {"internal/settlement/record.go", "internal/settlement/effects.go"},
	"":                             {}, // a write to a table the rule cannot name
}

const (
	hole       = "\x00"
	modulePath = "github.com/Orthic-Labs/sellright/engine/"
)

var (
	sqlComment = regexp.MustCompile(`(?s)/\*.*?\*/|--[^\n]*`)
	blank      = regexp.MustCompile(`\s+`)
	// A locking clause (FOR UPDATE) and an upsert's DO UPDATE SET are not table writes.
	notWrites  = regexp.MustCompile(`(?i)\bfor (no key )?update\b`)
	upsert     = regexp.MustCompile(`(?i)\bdo update\b`)
	writeVerb  = regexp.MustCompile(`(?i)\b(insert into|update|delete from|merge into|copy|truncate table|truncate|alter table|drop table|table)( only| if exists)* ?((?:"?public"? ?\. ?)?"?([a-z_]+)"?(?: ?, ?"?[a-z_.]+"?)*|\x00|$)`)
	setClause  = regexp.MustCompile(`(?i)^(?: ?\*)?(?: (?:as )?[a-z_]+)? set (.*)$`)
	clauseEnd  = regexp.MustCompile(`(?i)\b(where|returning|from)\b`)
	stateIs    = regexp.MustCompile(`(?i)(?:^|[,(. ])"?state"?(?: ?, ?[^=()]*\)| ?\))? ?= ?('[^']*'|[^, ]+)`)
	columnList = regexp.MustCompile(`(?i)^(?: as [a-z_]+)? ?\(([^)]*)\)(.*)$`)
)

// CheckSettlement walks root, the module directory.
func CheckSettlement(root string) ([]Violation, error) {
	packages := map[string][]string{}
	var out []Violation
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		switch {
		case strings.HasPrefix(rel, "internal/migrations/sql/"): // the schema itself, which only the migrate command applies
		case strings.HasSuffix(rel, ".sql"): // a file the binary could embed
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			out = append(out, inspect(rel, string(b))...)
		case strings.HasSuffix(rel, ".go") && !strings.HasSuffix(rel, "_test.go") && !strings.HasPrefix(rel, "internal/staticrules/"):
			packages[filepath.Dir(path)] = append(packages[filepath.Dir(path)], path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, files := range packages {
		var parsed []*ast.File
		consts := map[string]ast.Expr{}
		for _, path := range files {
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				return nil, err
			}
			parsed = append(parsed, f)
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			for _, spec := range f.Imports {
				if imported, _ := strconv.Unquote(spec.Path.Value); strings.HasPrefix(imported, modulePath) && testSupport(imported) && !testSupport(filepath.ToSlash(filepath.Dir(rel))) {
					out = append(out, Violation{rel, "settlement", "imports the test support package " + imported})
				}
			}
			ast.Inspect(f, func(n ast.Node) bool {
				if g, ok := n.(*ast.GenDecl); ok && g.Tok == token.CONST {
					for _, spec := range g.Specs {
						for i, name := range spec.(*ast.ValueSpec).Names {
							if values := spec.(*ast.ValueSpec).Values; i < len(values) {
								if _, twice := consts[name.Name]; twice {
									consts[name.Name] = nil // two constants of one name in different functions: unknown
								} else {
									consts[name.Name] = values[i]
								}
							}
						}
					}
				}
				return true
			})
		}
		for i, f := range parsed {
			rel, _ := filepath.Rel(root, files[i])
			rel = filepath.ToSlash(rel)
			if testSupport(filepath.ToSlash(filepath.Dir(rel))) {
				continue
			}
			ast.Inspect(f, func(n ast.Node) bool {
				e, ok := n.(ast.Expr)
				if !ok {
					return true
				}
				switch e := e.(type) {
				case *ast.BinaryExpr:
					if e.Op != token.ADD {
						return true
					}
				case *ast.BasicLit:
					if e.Kind != token.STRING {
						return true
					}
				default:
					return true
				}
				out = append(out, inspect(rel, fold(e, consts, 0))...)
				return false // the joined text was inspected; its parts need not be
			})
		}
	}
	slices.SortFunc(out, func(a, b Violation) int { return strings.Compare(a.File+a.Detail, b.File+b.Detail) })
	return slices.Compact(out), nil
}

func testSupport(dir string) bool { return strings.HasSuffix(dir, "test") }

// fold is the text of a string expression with a hole for every part it cannot know.
func fold(e ast.Expr, consts map[string]ast.Expr, depth int) string {
	switch e := e.(type) {
	case *ast.BasicLit:
		if s, err := strconv.Unquote(e.Value); err == nil && e.Kind == token.STRING {
			return s
		}
	case *ast.ParenExpr:
		return fold(e.X, consts, depth)
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			return fold(e.X, consts, depth) + fold(e.Y, consts, depth)
		}
	case *ast.CallExpr: // string("...")
		if id, ok := e.Fun.(*ast.Ident); ok && id.Name == "string" && len(e.Args) == 1 {
			return fold(e.Args[0], consts, depth)
		}
	case *ast.Ident:
		if v := consts[e.Name]; v != nil && depth < 8 {
			return fold(v, consts, depth+1)
		}
	}
	return hole
}

var formatVerb = regexp.MustCompile(`%[-+# 0]*[\d.*\[\]]*[svqdxt]`)

func inspect(file, raw string) []Violation {
	text := blank.ReplaceAllString(sqlComment.ReplaceAllString(raw, " "), " ")
	text = formatVerb.ReplaceAllString(text, hole) // fmt.Sprintf fills these
	text = notWrites.ReplaceAllString(text, " ")
	var out []Violation
	report := func(table, detail string) {
		// The migrator writes the journal it was given, a plugin's too: the name cannot be a literal.
		if file == "internal/migrator/migrator.go" && detail == "insert into with a table name built at run time" {
			return
		}
		if !slices.Contains(moneyWriters[table], file) {
			out = append(out, Violation{file, "settlement", detail})
		}
	}
	for _, clause := range upsertClauses(text) {
		if strings.Contains(strings.ToLower(text), `"order"`) && canBePaid(clause) {
			report("order", `upserts "order" with a state that can be Paid`)
		}
	}
	text = upsert.ReplaceAllString(text, " ")
	for _, m := range writeVerb.FindAllStringSubmatchIndex(text, -1) {
		verb, rest := strings.ToLower(text[m[2]:m[3]]), text[m[1]:]
		if m[8] < 0 { // no table name follows
			tail := strings.TrimSpace(text[m[6]:m[7]])
			if tail == hole && (verb != "table" && verb != "copy" && (verb != "update" || rest == "" || strings.Contains(strings.ToLower(rest), " set "))) {
				report("", verb+" with a table name built at run time")
			} else if tail == "" && statementLike(text, verb) {
				report("", "a loose "+verb+" fragment")
			}
			continue
		}
		for _, name := range strings.Split(text[m[6]:m[7]], ",") {
			name = strings.ToLower(strings.Trim(strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(name), `"`, ""), "public."), " "))
			if _, money := moneyWriters[name]; !money || name == "" {
				continue
			}
			switch {
			case verb == "table": // TABLE x is a read; alter, drop and truncate matched above
			case verb == "copy" && regexp.MustCompile(`(?i)^ ?(\([^)]*\))? ?to\b`).MatchString(rest): // an export
			case verb == "update":
				set := setClause.FindStringSubmatch(rest)
				switch {
				case set == nil && rest != "" && !strings.HasPrefix(rest, hole) && !strings.HasPrefix(rest, " "+hole): // prose
				case set == nil:
					report(name, "updates "+name+" with a clause built at run time")
				case name != "order" || canBePaid(set[1]):
					report(name, "updates "+name)
				}
			case name == "order" && verb == "insert into":
				if !insertsUnpaid(rest) {
					report(name, `inserts into "order" with a state that can be Paid`)
				}
			default:
				report(name, verb+" "+name)
			}
		}
	}
	return out
}

// statementLike tells a fragment such as "DELETE FROM " from prose or a map key such as "update".
func statementLike(text, verb string) bool {
	if verb == "table" || verb == "copy" || verb == "truncate" {
		return false
	}
	if verb == "update" {
		return strings.HasSuffix(text, "UPDATE ") || strings.HasSuffix(text, "update ")
	}
	return true
}

func upsertClauses(text string) []string {
	parts := upsert.Split(text, -1)
	return parts[1:]
}

// canBePaid reads a SET clause: any state other than a plain literal that is not 'Paid' can be.
func canBePaid(set string) bool {
	if loc := clauseEnd.FindStringIndex(set); loc != nil {
		set = set[:loc[0]]
	}
	if strings.HasPrefix(strings.TrimSpace(set), hole) || strings.Contains(set, ","+hole) || strings.Contains(set, ", "+hole) {
		return true // columns chosen at run time
	}
	for _, m := range stateIs.FindAllStringSubmatch(set, -1) {
		if v := m[1]; !strings.HasPrefix(v, "'") || v == "'Paid'" || strings.Contains(v, hole) {
			return true
		}
	}
	return false
}

// insertsUnpaid accepts an order insert that leaves the state to its default or writes a literal that is not 'Paid'.
func insertsUnpaid(rest string) bool {
	m := columnList.FindStringSubmatch(rest)
	if m == nil || strings.Contains(m[1], hole) {
		return false
	}
	at := -1
	for i, c := range strings.Split(m[1], ",") {
		if strings.EqualFold(strings.Trim(strings.TrimSpace(c), `"`), "state") {
			at = i
		}
	}
	if at < 0 {
		return true
	}
	_, values, ok := strings.Cut(strings.ToLower(m[2]), "values")
	if !ok || strings.Contains(values, "), (") || strings.Contains(values, "),(") {
		return false
	}
	depth, field, start := 0, 0, 0
	for i, r := range values {
		switch {
		case r == '(':
			if depth++; depth == 1 {
				start = i + 1
			}
		case r == ',' && depth == 1 || r == ')' && depth == 1:
			if field == at {
				v := strings.TrimSpace(values[start:i])
				return len(v) > 2 && v[0] == '\'' && v[len(v)-1] == '\'' && v != "'paid'" && !strings.Contains(v, hole)
			}
			field, start = field+1, i+1
			if r == ')' {
				return false
			}
		case r == ')':
			depth--
		}
	}
	return false
}
