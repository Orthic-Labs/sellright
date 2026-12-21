package jsonx

import "testing"

func TestMarshalMatchesJSONStringify(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want string
	}{
		{"html is not escaped", map[string]string{"a": "<b>&</b>"}, `{"a":"<b>&</b>"}`},
		{"line separators stay raw", "a" + string(rune(0x2028)) + "b" + string(rune(0x2029)) + "c", `"a` + string(rune(0x2028)) + "b" + string(rune(0x2029)) + `c"`},
		{"escaped backslash before the same text", "x" + escLS, `"x\\` + "u2028" + `"`},
		{"control characters", "\b\f\n\r\t\x01", `"\b\f\n\r\t\u0001"`},
		{"no trailing newline", 1, `1`},
		{"null", nil, `null`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Marshal(c.in)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != c.want {
				t.Fatalf("got %s, want %s", got, c.want)
			}
		})
	}
}
