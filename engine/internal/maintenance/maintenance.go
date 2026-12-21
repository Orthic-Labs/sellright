// Package maintenance reads the flag file the update tooling sets before it touches the database. A file, not a row:
// the flag must work when the database is the thing being repaired.
package maintenance

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
)

type Info struct {
	Maintenance bool   `json:"maintenance"`
	Since       string `json:"since,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// Read reports maintenance as on whenever the flag exists, even if its contents cannot be read (fail closed).
func Read(path string) Info {
	if path == "" {
		return Info{}
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Info{}
	}
	info := Info{Maintenance: true}
	if err == nil {
		var f struct{ Since, Reason string }
		if json.Unmarshal(raw, &f) == nil {
			info.Since, info.Reason = f.Since, f.Reason
		}
	}
	return info
}
