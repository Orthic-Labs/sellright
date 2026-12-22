package orders

import (
	"cmp"
	"encoding/json"
	"slices"
)

// InSavedOrder puts the lines of an order in the order they have in its saved prices; lines those do not know, and every
// line of an order without saved prices, follow by id. The table has no order of its own, and a row moves when it is
// written: without this an invoice printed after a shipment could list the lines differently from the one before it.
func InSavedOrder[T any](lines []T, id func(T) string, snapshot json.RawMessage) {
	var saved struct {
		Lines []struct {
			ID string `json:"orderLineId"`
		}
		Capture *struct{ Lines []struct{ ID string } }
	}
	_ = json.Unmarshal(snapshot, &saved)
	at := map[string]int{} // below 0, which is what a line not in the map gets
	if saved.Capture != nil && saved.Capture.Lines != nil {
		for i, l := range saved.Capture.Lines {
			at[l.ID] = i - len(saved.Capture.Lines)
		}
	} else {
		for i, l := range saved.Lines {
			at[l.ID] = i - len(saved.Lines)
		}
	}
	slices.SortFunc(lines, func(a, b T) int { return cmp.Or(cmp.Compare(at[id(a)], at[id(b)]), cmp.Compare(id(a), id(b))) })
}
