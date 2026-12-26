package adminreq

import (
	"encoding/json"
	"net/http"
	"reflect"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
)

// CodeChanged is the code of a refused save over somebody else's.
const CodeChanged = "CHANGED_SINCE_OPENED"

// Unchanged refuses a save when somebody else changed one of its values after the editor loaded them (#647). expected is the
// body's field of that name: what the editor loaded, under the names and in the form the route's GET gives. A client that sends
// none is not checked. Call it with the row locked.
func Unchanged(expected any, current Obj) error {
	loaded, ok := expected.(*reqin.Object)
	if !ok {
		return nil
	}
	for _, k := range loaded.Keys() {
		i := index(current, k)
		if i < 0 {
			return Coded(http.StatusBadRequest, "INVALID_INPUT", "expected", "expected."+k+" is not a value this save can check")
		}
		same, err := equal(current[i].Value, loaded.Value(k))
		if err != nil {
			return err
		}
		if !same {
			return Coded(http.StatusConflict, CodeChanged, k, "Someone else changed this after you opened it. Your changes were not saved. Reload the page to see theirs.")
		}
	}
	return nil
}

// Unchanged is Unchanged for the body of a route with Input.Raw.
func (c *Call) Unchanged(current Obj) error {
	if c.Raw == nil {
		return nil
	}
	return Unchanged(c.Raw.Value("expected"), current)
}

// equal compares two values by the JSON they become; the order of an object's fields does not count.
func equal(a, b any) (bool, error) {
	var got [2]any
	for i, v := range []any{a, b} {
		text, err := Encoded(v)
		if err != nil {
			return false, err
		}
		if err := json.Unmarshal([]byte(text), &got[i]); err != nil {
			return false, err
		}
	}
	return reflect.DeepEqual(got[0], got[1]), nil
}
