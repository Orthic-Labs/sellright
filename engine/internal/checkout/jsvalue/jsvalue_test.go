package jsvalue_test

import (
	"slices"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/checkout/jsvalue"
)

func TestRoundTrip(t *testing.T) {
	for in, want := range map[string]string{
		`{"b":1.0,"10":-0,"a":[1e21,1e-7,1E400,null],"9":{"z":"é<&> "},"b":2}`: `{"9":{"z":"é<&>` + " " + `"},"10":0,"b":2,"a":[1e+21,1e-7,null,null]}`,
		`"x"`: `"x"`, ` [ ] `: `[]`, `{"01":1,"4294967295":2,"1":3}`: `{"1":3,"01":1,"4294967295":2}`,
	} {
		v, err := jsvalue.Parse([]byte(in))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := jsvalue.Stringify(v); err != nil || string(got) != want {
			t.Errorf("%s\n got: %s %v\nwant: %s", in, got, err, want)
		}
	}
	if _, err := jsvalue.Parse([]byte(`{"a":1}x`)); err == nil {
		t.Error("trailing text is accepted")
	}
}

// want is the order node's localeCompare gives.
func TestCompare(t *testing.T) {
	want := []string{"", "_a", "-a", "😀", "A 1", "a_2", "a-1", "a1", "A1", "a10", "a2", "é", "É", "z"}
	got := slices.Clone(want)
	slices.Reverse(got)
	if slices.SortStableFunc(got, jsvalue.Comparer()); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
