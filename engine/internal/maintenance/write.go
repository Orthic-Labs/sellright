package maintenance

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

// On reports whether the flag file exists.
func On(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Set writes or removes the flag. The reason is only shown to shoppers' banner code.
func Set(path string, on bool, reason string, now time.Time) error {
	if !on {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	body, err := jsonx.Marshal(struct {
		Since  string `json:"since"`
		Reason string `json:"reason"`
	}{now.UTC().Format("2006-01-02T15:04:05.000Z"), reason})
	if err != nil {
		return err
	}
	return os.WriteFile(path, body, 0o666)
}

// Status is the line `maintenance status` prints: since and reason are passed on as the file has them.
func Status(path string) string {
	if !On(path) {
		return `{"maintenance":false}`
	}
	var f map[string]json.RawMessage
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &f) != nil {
		return `{"maintenance":true}`
	}
	out := bytes.NewBufferString(`{"maintenance":true`)
	for _, name := range []string{"since", "reason"} {
		if v, ok := f[name]; ok {
			out.WriteString(`,"` + name + `":`)
			_ = json.Compact(out, v) // parsed above
		}
	}
	out.WriteString("}")
	return out.String()
}
