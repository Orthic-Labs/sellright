package config

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"testing"
)

// testdata/envfile.json holds texts and what dotenv 18.0.9 reads from them (scripts/oracle/envfile.mjs).
func TestEnvFileIsReadAsDotenvReadsIt(t *testing.T) {
	raw, err := os.ReadFile("testdata/envfile.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Text string
		Want map[string]string
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) < 1000 {
		t.Fatal(len(cases), err)
	}
	for _, c := range cases {
		if got := ParseEnvFile(c.Text); !maps.Equal(got, c.Want) {
			t.Fatalf("%q\n got %q\nwant %q", c.Text, got, c.Want)
		}
	}
}

func TestEnvFileNeverReplacesAndNeverStartsWithoutItsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(path, []byte("ENVFILE_A=file\nENVFILE_B=file\nENVFILE_C='x y'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOTENV_CONFIG_PATH", path)
	t.Setenv("ENVFILE_A", "process")
	t.Setenv("ENVFILE_B", "")
	t.Setenv("ENVFILE_C", "")
	os.Unsetenv("ENVFILE_C")
	if err := LoadEnvFile(); err != nil {
		t.Fatal(err)
	}
	if a, b, c := os.Getenv("ENVFILE_A"), os.Getenv("ENVFILE_B"), os.Getenv("ENVFILE_C"); a != "process" || b != "" || c != "x y" {
		t.Fatal(a, b, c)
	}
	t.Setenv("DOTENV_CONFIG_PATH", path+".missing")
	if LoadEnvFile() == nil {
		t.Fatal("started without its settings")
	}
}
