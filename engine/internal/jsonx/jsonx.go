// Package jsonx encodes JSON with the bytes JavaScript's JSON.stringify produces, so responses and hashed preimages
// match the TypeScript engine. encoding/json differs in three ways: it escapes <, > and &, it escapes U+2028 and
// U+2029, and its Encoder appends a newline.
package jsonx

import (
	"bytes"
	"encoding/json"
)

// Marshal encodes v as JSON.stringify(v) would, given struct fields declared in the JavaScript key order.
func Marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return unescapeLineSeparators(bytes.TrimSuffix(buf.Bytes(), []byte("\n"))), nil
}

// The two escapes, spelled in two parts so no tool that processes this file can turn them into the raw characters.
const (
	escLS = "\\" + "u2028"
	escPS = "\\" + "u2029"
)

// unescapeLineSeparators turns the escapes for U+2028 and U+2029 back into the raw characters, leaving an escaped
// backslash followed by the same text alone.
func unescapeLineSeparators(b []byte) []byte {
	if !bytes.Contains(b, []byte(escLS)) && !bytes.Contains(b, []byte(escPS)) {
		return b
	}
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		if b[i] != '\\' || i+1 >= len(b) {
			out = append(out, b[i])
			continue
		}
		if i+6 <= len(b) && (string(b[i:i+6]) == escLS || string(b[i:i+6]) == escPS) {
			out = append(out, 0xE2, 0x80, 0xA8+(b[i+5]-'8'))
			i += 5
			continue
		}
		out = append(out, b[i], b[i+1]) // any other escape, including an escaped backslash, is copied as a pair
		i++
	}
	return out
}
