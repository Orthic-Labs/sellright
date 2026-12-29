package releases

import "testing"

func TestAReleaseNamesOnlyItsStoresFiles(t *testing.T) {
	const own, other = "11111111-0000-4000-8000-000000000001", "22222222-0000-4000-8000-00000000000A"
	for path, want := range map[string]string{"a.dmg": "a.dmg", "apps/a.dmg": "apps/a.dmg", own + "/a.dmg": "a.dmg", "a/../b.dmg": "b.dmg", "https://cdn.example.com/a.exe": "web", "HTTP://cdn.example.com/a": "web",
		"": "", "/etc/hostname": "", "../a.dmg": "", other + "/a.dmg": "", "22222222-0000-4000-8000-00000000000a/a.dmg": "", other: "", "x/../" + other + "/a.dmg": "", own + "/" + other + "/a.dmg": "", own + "/../a.dmg": "a.dmg", `..\a.dmg`: "", "a\x00": ""} {
		if want != "web" {
			if got, ok := LocalPath(own, path); ok != (want != "") || ok && got != want {
				t.Errorf("%q: %q %v, want %q", path, got, ok, want)
			}
		}
		if err := checkPaths(own, []Artifact{{Path: "fine.zip"}, {Path: path}}); (err == nil) != (want != "") {
			t.Errorf("a release with %q: %v", path, err)
		}
	}
}
