package imagecodec

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"io"
	"image/png"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/kolesa-team/go-webp/v2/encoder"
	"github.com/kolesa-team/go-webp/v2/webp"
)

var red, green, blue = color.NRGBA{200, 30, 30, 255}, color.NRGBA{30, 160, 60, 255}, color.NRGBA{40, 60, 200, 255}

// flag is w by h: red above, and below green on the left and blue on the right, so every turn shows.
func flag(w, h int) *image.NRGBA {
	m := image.NewNRGBA(image.Rect(0, 0, w, h))
	fill := func(r image.Rectangle, c color.Color) { draw.Draw(m, r, image.NewUniform(c), image.Point{}, draw.Src) }
	fill(image.Rect(0, 0, w, h/2), red)
	fill(image.Rect(0, h/2, w/2, h), green)
	fill(image.Rect(w/2, h/2, w, h), blue)
	return m
}

func encoded(t *testing.T, write func(*bytes.Buffer) error) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := write(&b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func jpegOf(t *testing.T, m image.Image) []byte {
	return encoded(t, func(b *bytes.Buffer) error { return jpeg.Encode(b, m, &jpeg.Options{Quality: 95}) })
}

func webpOf(t *testing.T, m image.Image) []byte {
	return encoded(t, func(b *bytes.Buffer) error {
		o, err := encoder.NewLossyEncoderOptions(encoder.PresetDefault, 95)
		if err != nil {
			return err
		}
		return webp.Encode(b, m, o)
	})
}

// exifWith is camera data that says nothing but how the camera was held.
func exifWith(orientation byte) []byte {
	return append([]byte("Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00"), orientation, 0, 0, 0, 0, 0, 0)
}

func held(jpg []byte, orientation byte) []byte {
	info := exifWith(orientation)
	app1 := binary.BigEndian.AppendUint16([]byte{0xff, 0xe1}, uint16(len(info)+2))
	return bytes.Join([][]byte{jpg[:2], app1, info, jpg[2:]}, nil)
}

// check converts data and compares three points with what they must show.
func check(t *testing.T, name string, data []byte, size image.Point, want map[image.Point]color.NRGBA) {
	t.Helper()
	out, got, err := Convert(data)
	if err != nil || got != size {
		t.Errorf("%s: %v, %v", name, got, err)
		return
	}
	m, err := webp.Decode(bytes.NewReader(out), nil)
	if err != nil || m.Bounds().Size() != size {
		t.Errorf("%s: what was stored: %v", name, err)
		return
	}
	for p, c := range want {
		g := color.NRGBAModel.Convert(m.At(p.X, p.Y)).(color.NRGBA)
		for _, d := range []float64{float64(g.R) - float64(c.R), float64(g.G) - float64(c.G), float64(g.B) - float64(c.B), float64(g.A) - float64(c.A)} {
			if math.Abs(d) > 8 {
				t.Errorf("%s: %v is %v, want %v", name, p, g, c)
				break
			}
		}
	}
}

func TestEveryFormatKeepsItsColours(t *testing.T) {
	m := flag(160, 120)
	upright := map[image.Point]color.NRGBA{{80, 20}: red, {20, 100}: green, {140, 100}: blue}
	palette := image.NewPaletted(m.Rect, color.Palette{red, green, blue})
	draw.Draw(palette, m.Rect, m, image.Point{}, draw.Src)
	other := image.NewPaletted(m.Rect, color.Palette{blue})
	for name, data := range map[string][]byte{
		"jpeg": jpegOf(t, m), "webp": webpOf(t, m), "png": encoded(t, func(b *bytes.Buffer) error { return png.Encode(b, m) }),
		"palette": encoded(t, func(b *bytes.Buffer) error { return png.Encode(b, palette) }),
		"animated gif": encoded(t, func(b *bytes.Buffer) error {
			return gif.EncodeAll(b, &gif.GIF{Image: []*image.Paletted{palette, other}, Delay: []int{5, 5}})
		}),
	} {
		check(t, name, data, image.Pt(160, 120), upright)
	}
	clear := image.NewNRGBA(image.Rect(0, 0, 40, 40))
	draw.Draw(clear, clear.Rect, image.NewUniform(color.NRGBA{200, 30, 30, 128}), image.Point{}, draw.Src)
	check(t, "half transparent", encoded(t, func(b *bytes.Buffer) error { return png.Encode(b, clear) }), image.Pt(40, 40), map[image.Point]color.NRGBA{{20, 20}: {200, 30, 30, 128}})
	small, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(avif32x24), ""))
	if err != nil {
		t.Fatal(err)
	}
	check(t, "avif", small, image.Pt(32, 24), map[image.Point]color.NRGBA{{16, 4}: red, {4, 20}: green, {28, 20}: blue})
}

// A phone stores the picture as its sensor lay and notes how it was held. Without the note the picture would lie on its side.
func TestPicturesStandUpright(t *testing.T) {
	jpg := jpegOf(t, flag(160, 120))
	check(t, "held 6", held(jpg, 6), image.Pt(120, 160), map[image.Point]color.NRGBA{{100, 80}: red, {20, 20}: green, {20, 140}: blue})
	check(t, "held 3", held(jpg, 3), image.Pt(160, 120), map[image.Point]color.NRGBA{{80, 100}: red, {140, 20}: green, {20, 20}: blue})
	check(t, "held 8", held(jpg, 8), image.Pt(120, 160), map[image.Point]color.NRGBA{{20, 80}: red, {100, 140}: green, {100, 20}: blue})

	// The same note in a WebP file.
	still := webpOf(t, flag(160, 120))
	info := exifWith(6)[6:]
	file := append([]byte("RIFF\x00\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00\x08\x00\x00\x00\x9f\x00\x00\x77\x00\x00"), still[12:]...)
	file = append(binary.LittleEndian.AppendUint32(append(file, "EXIF"...), uint32(len(info))), info...)
	binary.LittleEndian.PutUint32(file[4:], uint32(len(file)-8))
	check(t, "webp held 6", file, image.Pt(120, 160), map[image.Point]color.NRGBA{{100, 80}: red, {20, 20}: green, {20, 140}: blue})
}

// The first frame of an animation is stored, at its place on the canvas.
func TestAnimatedWebP(t *testing.T) {
	still := webpOf(t, flag(80, 60))
	frame := append([]byte{10, 0, 0, 5, 0, 0, 79, 0, 0, 59, 0, 0, 100, 0, 0, 0}, still[12:]...)
	file := append([]byte("RIFF\x00\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00\x12\x00\x00\x00\x77\x00\x00\x63\x00\x00ANIM\x06\x00\x00\x00\x00\x00\x00\x00\x00\x00"), "ANMF"...)
	file = append(binary.LittleEndian.AppendUint32(file, uint32(len(frame))), frame...)
	binary.LittleEndian.PutUint32(file[4:], uint32(len(file)-8))
	check(t, "animated", file, image.Pt(120, 100), map[image.Point]color.NRGBA{{60, 20}: red, {30, 60}: green, {90, 60}: blue, {4, 4}: {}})
	for n := range len(file) {
		if _, _, err := Convert(file[:n]); err == nil && n < len(file)-8 {
			t.Fatalf("%d of %d bytes were taken for a picture", n, len(file))
		}
	}
}

func TestRefusals(t *testing.T) {
	jpg := jpegOf(t, flag(160, 120))
	wide := encoded(t, func(b *bytes.Buffer) error { return png.Encode(b, image.NewGray(image.Rect(0, 0, maxEdge+1, 1))) })
	bomb := encoded(t, func(b *bytes.Buffer) error { return png.Encode(b, image.NewGray(image.Rect(0, 0, 8001, 8000))) })
	for name, x := range map[string]struct {
		data   []byte
		status int
	}{"empty": {nil, 415}, "text": {[]byte("<svg xmlns='http://www.w3.org/2000/svg'/>"), 415}, "cut short": {jpg[:len(jpg)/2], 415}, "header only": {jpg[:20], 415},
		"heic": {[]byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic"), 415}, "too wide": {wide, 413}, "too many pixels": {bomb, 413}} {
		var refused *Refusal
		if _, _, err := Convert(x.data); !errors.As(err, &refused) || refused.Status != x.status {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestMainSpeaksTheProtocol(t *testing.T) {
	var out bytes.Buffer
	if err := Main(bytes.NewReader(jpegOf(t, flag(16, 12))), &out, 0, 0); err != nil || !strings.HasPrefix(out.String(), `{"width":16,"height":12}`+"\nRIFF") {
		t.Errorf("%q, %v", out.String(), err)
	}
	out.Reset()
	if err := Main(strings.NewReader("no picture"), &out, 0, 0); err != nil || out.String() != `{"status":415,"message":"unsupported format — could not decode image"}`+"\n" {
		t.Errorf("%q, %v", out.String(), err)
	}
}

func TestALongestEdge(t *testing.T) {
	for edge, want := range map[int]string{0: `{"width":600,"height":300,`, 200: `{"width":200,"height":100,`, 600: `{"width":600,"height":300,`, 5000: `{"width":600,"height":300,`} {
		var out bytes.Buffer
		if err := Main(bytes.NewReader(jpegOf(t, flag(600, 300))), &out, edge, 0); err != nil || !strings.HasPrefix(out.String(), want) {
			t.Errorf("%d: %.80q, %v", edge, out.String(), err)
		}
	}
}

// The mark is on the picture and its larger versions, at its place, and not on the small ones.
func TestWatermark(t *testing.T) {
	grey, white := image.NewNRGBA(image.Rect(0, 0, 1500, 1000)), image.NewNRGBA(image.Rect(0, 0, 3000, 1000))
	draw.Draw(grey, grey.Rect, image.NewUniform(color.Gray{60}), image.Point{}, draw.Src)
	draw.Draw(white, white.Rect, image.White, image.Point{}, draw.Src)
	mark := jpegOf(t, white)
	var out bytes.Buffer
	if err := Main(io.MultiReader(bytes.NewReader(mark), bytes.NewReader(jpegOf(t, grey))), &out, 1200, len(mark)); err != nil {
		t.Fatal(err)
	}
	line, data, _ := bytes.Cut(out.Bytes(), []byte("\n"))
	var head struct{ Sizes []Version }
	if err := json.Unmarshal(line, &head); err != nil {
		t.Fatal(err)
	}
	light := func(name string, data []byte, x, y float64, want bool) {
		t.Helper()
		m, err := webp.Decode(bytes.NewReader(data), nil)
		if err != nil {
			t.Fatal(name, err)
		}
		size := m.Bounds().Size()
		if r, _, _, _ := m.At(int(x*float64(size.X)), int(y*float64(size.Y))).RGBA(); r > 0x9000 != want {
			t.Errorf("%s at %v, %v: %x", name, x, y, r)
		}
	}
	seen := map[string]bool{}
	for _, s := range slices.Backward(head.Sizes) {
		small := s.Preset != "medium"
		light(s.Preset, data[len(data)-s.Bytes:], .5, .85, !small)
		light(s.Preset, data[len(data)-s.Bytes:], .35, .85, false)
		data, seen[s.Preset] = data[:len(data)-s.Bytes], true
	}
	if !seen["medium"] || !seen["small"] {
		t.Error("versions", seen)
	}
	for _, at := range []struct {
		x, y float64
		on   bool
	}{{.5, .85, true}, {.4, .85, true}, {.6, .85, true}, {.35, .85, false}, {.65, .85, false}, {.5, .97, false}, {.5, .74, false}} {
		light("picture", data, at.x, at.y, at.on)
	}
	if err := Main(strings.NewReader("no mark, no picture"), &out, 0, 7); err == nil {
		t.Error("a broken watermark was left out silently")
	}
}

// avif32x24 is flag(32, 24), written by libavif.
const avif32x24 = `
AAAAHGZ0eXBhdmlmAAAAAG1pZjFhdmlmbWlhZgAAAXBtZXRhAAAAAAAAACFoZGxyAAAAAAAAAABwaWN0AAAAAAAAAAAAAAAAAAAAADRpbG9jAAAAAERAAAIAAQAAAAABlAABAAAAAAAA
ADQAAgAAAAAByAABAAAAAAAAABUAAAA4aWluZgAAAAAAAgAAABVpbmZlAgAAAAABAABhdjAxAAAAABVpbmZlAgAAAAACAABhdjAxAAAAAA5waXRtAAAAAAABAAAAr2lwcnAAAACKaXBj
bwAAAAxhdjFDgSACAAAAABRpc3BlAAAAAAAAACAAAAAYAAAAEHBpeGkAAAAAAwgICAAAAAxhdjFDgQAcAAAAAA5waXhpAAAAAAEIAAAAOGF1eEMAAAAAdXJuOm1wZWc6bXBlZ0I6Y2lj
cDpzeXN0ZW1zOmF1eGlsaWFyeTphbHBoYQAAAAAdaXBtYQAAAAAAAAACAAEDgQIDAAIEhAIFhgAAABppcmVmAAAAAAAAAA5hdXhsAAIAAQABAAAAUW1kYXQSAAoIOBE/dpAQ0GkyJkRA
iNSgADyAAQDO5uSz6PwU292YBGzETSxICcVImth85BFK8SWAEgAKBRgRP3YVMgoQwAABAAA32mzA
`

// A picture gets the versions that are smaller than itself, upright and in its own proportions, behind it in the answer.
func TestSmallerVersions(t *testing.T) {
	ask := func(in []byte) (sizes map[string]image.Point, original image.Point) {
		t.Helper()
		var out bytes.Buffer
		if err := Main(bytes.NewReader(in), &out, 0, 0); err != nil {
			t.Fatal(err)
		}
		line, data, _ := bytes.Cut(out.Bytes(), []byte("\n"))
		var head struct {
			Width, Height int
			Sizes         []struct {
				Preset string
				Bytes  int
			}
		}
		if err := json.Unmarshal(line, &head); err != nil {
			t.Fatal(err)
		}
		sizes = map[string]image.Point{}
		for _, s := range slices.Backward(head.Sizes) {
			m, err := webp.Decode(bytes.NewReader(data[len(data)-s.Bytes:]), nil)
			if err != nil {
				t.Fatal(s.Preset, err)
			}
			sizes[s.Preset], data = m.Bounds().Size(), data[:len(data)-s.Bytes]
			if r, g, _, _ := m.At(m.Bounds().Dx()/2, m.Bounds().Dy()/4).RGBA(); r < 2*g {
				t.Errorf("%s: the top is not red", s.Preset)
			}
		}
		if c, err := webp.DecodeConfig(bytes.NewReader(data), nil); err != nil || c.Width != head.Width || c.Height != head.Height {
			t.Errorf("the picture itself: %v %v", c, err)
		}
		return sizes, image.Pt(head.Width, head.Height)
	}
	got, size := ask(jpegOf(t, flag(3000, 2000)))
	want := map[string]image.Point{"xxl": {2048, 1365}, "xl": {1600, 1066}, "medium": {1024, 683}, "small": {640, 427}, "card": {400, 267}, "thumb": {160, 107}}
	if size != image.Pt(3000, 2000) || len(got) != len(want) {
		t.Errorf("sizes %v of %v", got, size)
	}
	for preset, p := range want {
		if d := got[preset].Sub(p); got[preset].X != p.X || d.Y < -1 || d.Y > 1 {
			t.Errorf("%s: %v, want %v", preset, got[preset], p)
		}
	}
	if got, _ := ask(jpegOf(t, flag(300, 640))); len(got) != 2 || got["card"].Y != 400 || got["thumb"].Y != 160 {
		t.Errorf("a small upright picture: %v", got)
	}
	if got, _ := ask(jpegOf(t, flag(100, 80))); len(got) != 0 {
		t.Errorf("a tiny picture: %v", got)
	}
}
