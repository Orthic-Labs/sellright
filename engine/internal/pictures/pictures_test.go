package pictures

import (
	"slices"
	"testing"
)

func TestChoose(t *testing.T) {
	made := []string{File("s/a.webp", "card"), File("s/a.webp", "medium"), File("s/a.webp", "xl")}
	for preset, want := range map[string]string{"thumb": made[0], "card": made[0], "small": made[1], "medium": made[1], "large": made[2], "xxl": "s/a.webp", "ultra": "s/a.webp",
		"": "s/a.webp", "../../x": "s/a.webp"} {
		if got := Choose("s/a.webp", preset, func(f string) bool { return slices.Contains(made, f) }); got != want {
			t.Errorf("%q: %s, want %s", preset, got, want)
		}
	}
	for _, s := range Made {
		if !slices.Contains(presets, s.Preset) || !slices.Contains(All("a"), File("a", s.Preset)) {
			t.Errorf("%s is made and never found or removed", s.Preset)
		}
	}
}
