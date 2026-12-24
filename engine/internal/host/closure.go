package host

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// named are the paths that a database's picture and download rows hold.
type named struct {
	Assets    []string `json:"assets"`
	Downloads []string `json:"downloads"`
}

var webLink = regexp.MustCompile(`(?i)^https?://`)

// files are the files those rows stand for, as assets/... and downloads/..., sorted. A row that names no file of ours is left
// out: a link to another site, or a path outside the folder, which the service never serves.
func (n named) files(data string) []string {
	var out []string
	add := func(root string, paths []string) {
		base := filepath.Join(data, root)
		for _, p := range paths {
			if webLink.MatchString(p) {
				continue
			}
			if root == "downloads" && filepath.IsAbs(p) {
				relative, err := filepath.Rel(base, p)
				if err != nil {
					continue
				}
				p = relative
			}
			if p = filepath.Clean(p); p != "." && filepath.IsLocal(p) {
				out = append(out, filepath.ToSlash(filepath.Join(root, p)))
			}
		}
	}
	add("assets", n.Assets)
	add("downloads", n.Downloads)
	slices.Sort(out)
	return slices.Compact(out)
}

// without returns the names that has does not have.
func without(names []string, has func(string) bool) []string {
	return slices.DeleteFunc(slices.Clone(names), has)
}

// isFile reports whether a plain file is there.
func isFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// liveRows reads the rows of a running database.
func (h *Host) liveRows(port, name string) (n named, err error) {
	out, err := h.sql(port, name, `SELECT json_build_object('assets', (SELECT coalesce(json_agg(path), '[]') FROM asset), 'downloads', (SELECT coalesce(json_agg(path), '[]') FROM download_artifact));`)
	if err != nil {
		return n, err
	}
	return n, json.Unmarshal([]byte(out), &n)
}

// dumpedRows reads the rows inside a dump: the very ones a restore brings back, not those of a moment before or after.
func (h *Host) dumpedRows(dump string) (n named, err error) {
	f, err := os.Open(dump)
	if err != nil {
		return n, err
	}
	defer f.Close()
	var out bytes.Buffer
	read := h.tool("pg_restore", "--data-only", "--schema=public", "--table=asset", "--table=download_artifact", "--file=-")
	read.stdin, read.stdout = f, &out
	if err := h.run(read); err != nil {
		return n, fmt.Errorf("the dump cannot be read: %w", err)
	}
	return parseCopy(out.String())
}

var copyHeader = regexp.MustCompile(`^COPY public\.(asset|download_artifact) \((.*)\) FROM stdin;$`)

// parseCopy takes the path column out of the COPY blocks that pg_restore prints.
func parseCopy(out string) (n named, err error) {
	table, column, seen := "", 0, false
	for line := range strings.SplitSeq(out, "\n") {
		if table == "" {
			if m := copyHeader.FindStringSubmatch(line); m != nil {
				table, column = m[1], slices.Index(strings.Split(m[2], ", "), "path")
				if column < 0 {
					return n, errors.New("the dump's table " + table + " has no paths")
				}
				seen = seen || table == "asset"
			}
			continue
		}
		if line == `\.` {
			table = ""
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) <= column {
			return n, errors.New("the dump's table " + table + " cannot be read")
		}
		if fields[column] == `\N` {
			continue
		}
		path := copyEscapes.Replace(fields[column])
		if table == "asset" {
			n.Assets = append(n.Assets, path)
		} else {
			n.Downloads = append(n.Downloads, path)
		}
	}
	if !seen || table != "" {
		return n, errors.New("the dump does not hold a whole list of pictures")
	}
	return n, nil
}

var copyEscapes = strings.NewReplacer(`\\`, `\`, `\t`, "\t", `\n`, "\n", `\r`, "\r", `\b`, "\b", `\f`, "\f", `\v`, "\v")

// some names the first few files of a list.
func some(names []string) string {
	const most = 5
	if len(names) <= most {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:most], ", "), len(names)-most)
}
