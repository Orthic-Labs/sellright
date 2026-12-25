// Package pictures names the smaller versions of an uploaded picture. The storefront asks for one with ?preset=; the engine makes
// them at the upload and the web server hands them out. The names are those that nginx rules of existing shops look for:
// _derived/<picture>.__<preset>.webp below ASSET_DIR.
package pictures

import "slices"

// Size is a version whose longer edge is Edge pixels.
type Size struct {
	Preset string
	Edge   int
}

// Made are the versions an upload gets, largest first, as far as the picture is larger. The presets between them are answered
// with the next larger one.
var Made = []Size{{"xxl", 2048}, {"xl", 1600}, {"medium", 1024}, {"small", 640}, {"card", 400}, {"thumb", 160}}

// presets is every name the storefront may ask for, smallest first.
var presets = []string{"tiny", "thumb", "card", "small", "medium", "large", "xl", "xxl", "ultra"}

func File(picture, preset string) string { return "_derived/" + picture + ".__" + preset + ".webp" }

// Choose is the file to send for a picture and a preset: the smallest version that is large enough, or the picture itself.
func Choose(picture, preset string, exists func(file string) bool) string {
	if at := slices.Index(presets, preset); at >= 0 {
		for _, p := range presets[at:] {
			if file := File(picture, p); exists(file) {
				return file
			}
		}
	}
	return picture
}

// All is every file that may have been made of a picture, also by the job that some shops run beside the engine.
func All(picture string) (files []string) {
	for _, p := range presets {
		for _, format := range []string{"webp", "avif", "jpg"} {
			files = append(files, "_derived/"+picture+".__"+p+"."+format)
		}
	}
	return files
}
