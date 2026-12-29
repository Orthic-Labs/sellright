package releases

import (
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
)

var (
	webAddress = regexp.MustCompile(`(?i)^https?://`)
	storeName  = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// LocalPath is the place of a store's file inside the store's own folder of the download directory, <directory>/<store id>.
// The path may name that folder itself. One that is absolute, leads out, or names another store's folder is no place.
func LocalPath(storeID, path string) (string, bool) {
	if path == "" || strings.ContainsAny(path, "\\\x00") || !filepath.IsLocal(path) {
		return "", false
	}
	path = filepath.Clean(path)
	first, rest, below := strings.Cut(path, string(filepath.Separator))
	if below && strings.EqualFold(first, storeID) {
		path = rest
		first, _, _ = strings.Cut(rest, string(filepath.Separator))
	}
	return path, !storeName.MatchString(first)
}

// checkPaths refuses a release that names a file outside its store's folder. The file server checks again.
func checkPaths(storeID string, artifacts []Artifact) error {
	for i, a := range artifacts {
		if webAddress.MatchString(a.Path) {
			continue
		}
		if _, ok := LocalPath(storeID, a.Path); !ok {
			return adminreq.Coded(http.StatusBadRequest, "VALIDATION_ERROR", "artifacts."+strconv.Itoa(i)+".path", "the path must be a web address or a file in the store's download folder")
		}
	}
	return nil
}
