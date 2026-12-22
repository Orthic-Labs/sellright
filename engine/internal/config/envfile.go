package config

import (
	"fmt"
	"os"
	"regexp"
	"strings"
)

// The grammar is dotenv 18's, which the TypeScript engine loads its file with; JavaScript's \s is wider than RE2's. One thing
// differs: U+2028 and U+2029 do not end a line here.
const jsSpace = `[\s\v\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]`

var (
	envLine = regexp.MustCompile(strings.ReplaceAll(`(?m)^\s*(?:export\s+)?([\w.-]+)(?:\s*=\s*?|:\s+?)(\s*'(?:\\'|[^'])*'|\s*"(?:\\"|[^"])*"|\s*`+"`(?:\\\\`|[^`])*`"+`|[^#\r\n]+)?\s*(?:#.*)?$`, `\s`, jsSpace))
	envTrim = regexp.MustCompile(`^` + jsSpace + `+|` + jsSpace + `+$`)
	envBare = regexp.MustCompile("(?ms)^(?:'(.*)'|\"(.*)\"|`(.*)`)$")
	newline = strings.NewReplacer("\r\n", "\n", "\r", "\n")
)

// ParseEnvFile reads the text of an env file as dotenv does: a later line replaces an earlier one of the same name.
func ParseEnvFile(text string) map[string]string {
	out := map[string]string{}
	for _, m := range envLine.FindAllStringSubmatch(newline.Replace(text), -1) {
		v := envTrim.ReplaceAllString(m[2], "")
		double := strings.HasPrefix(v, `"`)
		v = envBare.ReplaceAllString(v, "$1$2$3")
		if double {
			v = strings.ReplaceAll(strings.ReplaceAll(v, `\n`, "\n"), `\r`, "\r")
		}
		out[m[1]] = v
	}
	return out
}

// LoadEnvFile puts the settings of the file that DOTENV_CONFIG_PATH names into this process's environment. A name that is
// already set keeps its value. Unlike the TypeScript engine it refuses a file it cannot read, and it never looks for a
// .env by itself.
func LoadEnvFile() error {
	path := os.Getenv("DOTENV_CONFIG_PATH")
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("DOTENV_CONFIG_PATH: %w", err)
	}
	for name, value := range ParseEnvFile(string(raw)) {
		if _, set := os.LookupEnv(name); set {
			continue
		}
		if err := os.Setenv(name, value); err != nil {
			return fmt.Errorf("DOTENV_CONFIG_PATH: %s: %w", name, err)
		}
	}
	return nil
}
