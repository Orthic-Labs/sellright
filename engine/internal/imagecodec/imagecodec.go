// Package imagecodec turns a merchant's picture into the WebP the store serves. It runs in a process of its own
// (`sellright-engine image-codec`, started by admincatalog.ExecCodec for every upload): a crash or a decompression bomb ends
// that process and not the engine, and the process holds no secrets.
package imagecodec

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif" // image.DecodeConfig
	_ "image/jpeg"
	_ "image/png"
	"io"
	"iter"
	"os"
	"strconv"

	"github.com/gen2brain/gav1d/avif"
	"github.com/kolesa-team/go-webp/v2/encoder"
	"github.com/kolesa-team/go-webp/v2/webp"
	"github.com/kovidgoyal/imaging"
	"github.com/kovidgoyal/imaging/exif"
	"github.com/kovidgoyal/imaging/prism/meta"
	"github.com/kovidgoyal/imaging/prism/meta/icc"

	"github.com/Orthic-Labs/sellright/engine/internal/pictures"
)

const (
	maxPixels = 64_000_000
	maxEdge   = 16_383 // what WebP can hold
	quality   = 85

	smallQuality = 80

	unmarked = 640 // the longest edge that gets no watermark
)

// Refusal is why a picture is not taken: 413 too large, 415 not one of the formats, or broken.
type Refusal struct {
	Status  int    `json:"status"`
	Message string `json:"message"`
}

func (r *Refusal) Error() string { return r.Message }

var (
	errFormat = &Refusal{415, "unsupported image format"}
	errBroken = &Refusal{415, "unsupported format — could not decode image"}
	errSize   = &Refusal{413, "image must be at most 16383px per edge and 64000000 decoded pixels"}
)

// Convert returns the picture as WebP at quality 85: upright, in sRGB, first frame only, without its metadata. The size is
// judged from the header, before anything is decoded.
func Convert(data []byte) (out []byte, size image.Point, err error) {
	pixels, err := decode(data)
	if err != nil {
		return nil, size, err
	}
	out, err = encode(pixels, quality)
	return out, pixels.Rect.Size(), err
}

// Version is a smaller version of a picture.
type Version struct {
	Preset string `json:"preset"`
	Bytes  int    `json:"bytes"`
	data   []byte
}

// versions makes the smaller ones. All but the largest are made from that one: the large picture is read only once.
func versions(pixels, mark *image.NRGBA) (out []Version, err error) {
	for _, s := range pictures.Made {
		if size := pixels.Rect.Size(); max(size.X, size.Y) <= s.Edge {
			continue
		}
		small := plain(imaging.Fit(pixels, s.Edge, s.Edge, imaging.Lanczos))
		data, err := encode(stamp(small, mark), smallQuality)
		if err != nil {
			return nil, err
		}
		if out = append(out, Version{s.Preset, len(data), data}); len(out) == 1 {
			pixels = small
		}
	}
	return out, nil
}

// stamp puts mark on a copy of a picture: in the middle, a little above the lower edge, a quarter of the picture wide unless mark is smaller.
// A small picture stays as it is; there a mark only spoils the view.
func stamp(pixels, mark *image.NRGBA) *image.NRGBA {
	size := pixels.Rect.Size()
	if mark == nil || max(size.X, size.Y) <= unmarked {
		return pixels
	}
	if m := mark.Rect.Size(); m.X > size.X/4 || m.Y > size.Y*2/5 {
		mark = plain(imaging.Fit(mark, size.X/4, size.Y*2/5, imaging.Lanczos))
	}
	m := mark.Rect.Size()
	at := image.Pt((size.X-m.X)/2, size.Y-m.Y-size.Y*8/100)
	out := image.NewNRGBA(pixels.Rect)
	copy(out.Pix, pixels.Pix)
	draw.Draw(out, image.Rectangle{Min: at, Max: at.Add(m)}, mark, image.Point{}, draw.Over)
	return out
}

func decode(data []byte) (*image.NRGBA, error) {
	config, kind, err := header(data)
	if err != nil {
		return nil, err
	}
	if config.Width < 1 || config.Height < 1 {
		return nil, &Refusal{415, "invalid image dimensions"}
	}
	if config.Width > maxEdge || config.Height > maxEdge || config.Width*config.Height > maxPixels {
		return nil, errSize
	}
	var img image.Image
	switch kind {
	case kindAVIF:
		img, err = avif.Decode(bytes.NewReader(data), avif.Options{AutoRotate: true, FrameSizeLimit: maxPixels})
	case kindWebP:
		img, err = fromWebP(data)
	default:
		img, err = imaging.Decode(bytes.NewReader(data), imaging.Backends(imaging.GO_IMAGE)) // never the ImageMagick one
	}
	if err != nil {
		return nil, errBroken
	}
	return plain(img), nil
}

// plain is the one pixel layout for the encoder: it reads planes as limited-range, and JPEG's are full-range.
func plain(img image.Image) *image.NRGBA {
	pixels, ok := img.(*image.NRGBA)
	if !ok || pixels.Rect.Min != (image.Point{}) {
		pixels = image.NewNRGBA(image.Rectangle{Max: img.Bounds().Size()})
		draw.Draw(pixels, pixels.Rect, img, img.Bounds().Min, draw.Src)
	}
	return pixels
}

func encode(pixels *image.NRGBA, quality float32) ([]byte, error) {
	options, err := encoder.NewLossyEncoderOptions(encoder.PresetDefault, quality)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := webp.Encode(&b, pixels, options); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// fromWebP does for WebP what imaging does for the other formats. Its own decoder returns planes whose range it gets wrong.
func fromWebP(data []byte) (image.Image, error) {
	still, at, canvas := firstFrame(data)
	img, err := webp.Decode(bytes.NewReader(still), nil)
	if err != nil {
		return nil, err
	}
	if canvas != (image.Point{}) {
		whole := image.NewNRGBA(image.Rectangle{Max: canvas})
		draw.Draw(whole, img.Bounds().Sub(img.Bounds().Min).Add(at), img, img.Bounds().Min, draw.Src)
		img = whole
	}
	// The library's own reader of these chunks loses its place after one of odd length.
	var about meta.Data
	for name, chunk := range chunks(data) {
		switch name {
		case "ICCP":
			about.SetICCProfileData(chunk)
		case "EXIF":
			about.SetExifData(chunk)
		}
	}
	if profile, err := about.ICCProfile(); err != nil {
		return nil, err
	} else if profile != nil {
		if img, err = imaging.ConvertToSRGB(profile, icc.PerceptualRenderingIntent, true, img); err != nil {
			return nil, err
		}
	}
	info, err := about.Exif()
	if err != nil || info == nil {
		return img, nil // unreadable camera data is no reason to refuse a picture
	}
	tag, err := info.Get(exif.Orientation)
	if err != nil {
		return img, nil
	}
	turn, _ := tag.Int(0)
	if f := upright[turn]; f != nil {
		img = f(img)
	}
	return img, nil
}

// chunks yields the chunks of a WebP file that are whole.
func chunks(data []byte) iter.Seq2[string, []byte] {
	return func(yield func(string, []byte) bool) {
		for rest := data[12:]; len(rest) >= 8; {
			size := int64(binary.LittleEndian.Uint32(rest[4:]))
			if size > int64(len(rest)-8) || !yield(string(rest[:4]), rest[8:8+size]) {
				return
			}
			rest = rest[min(8+size+size%2, int64(len(rest))):]
		}
	}
}

// firstFrame makes a still picture of an animation's first frame, and says where on which canvas it goes. A still picture is
// returned as it is, with an empty canvas. Whatever is cut short here fails in the decoder.
func firstFrame(data []byte) (still []byte, at, canvas image.Point) {
	number := func(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 }
	if len(data) < 30 || string(data[12:16]) != "VP8X" || data[20]&animated == 0 {
		return data, at, canvas
	}
	canvas = image.Pt(number(data[24:])+1, number(data[27:])+1)
	for name, chunk := range chunks(data) {
		if name != "ANMF" || len(chunk) < 16 {
			continue
		}
		at = image.Pt(2*number(chunk), 2*number(chunk[3:]))
		head := append([]byte("RIFF\x00\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00"), alpha, 0, 0, 0)
		head = append(append(head, chunk[6:12]...), chunk[16:]...) // the frame's size, then its own chunks
		binary.LittleEndian.PutUint32(head[4:], uint32(len(head)-8))
		return head, at, canvas
	}
	return data, at, canvas
}

const animated, alpha = 0x02, 0x10 // flags of VP8X

// upright undoes each EXIF orientation. The library turns counter-clockwise.
var upright = map[int]func(image.Image) image.Image{2: imaging.FlipH, 3: imaging.Rotate180, 4: imaging.FlipV, 5: imaging.Transpose, 6: imaging.Rotate270, 7: imaging.Transverse, 8: imaging.Rotate90}

const (
	kindOther = iota
	kindAVIF
	kindWebP
)

// header tells the format from the bytes, never from a name the client gave.
func header(data []byte) (config image.Config, kind int, err error) {
	switch {
	case len(data) > 12 && string(data[4:8]) == "ftyp":
		if config, err = avif.DecodeConfig(bytes.NewReader(data)); err != nil {
			return config, kind, errFormat // HEIC looks the same up to here
		}
		return config, kindAVIF, nil
	case len(data) > 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		kind = kindWebP
		config, err = webp.DecodeConfig(bytes.NewReader(data), nil)
	case bytes.HasPrefix(data, []byte("\xff\xd8\xff")), bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")), bytes.HasPrefix(data, []byte("GIF8")):
		config, _, err = image.DecodeConfig(bytes.NewReader(data))
	default:
		return config, kind, errBroken
	}
	if err != nil {
		return config, kind, errBroken
	}
	return config, kind, nil
}

// Command is the argument with which the engine starts itself for one picture.
const Command = "image-codec"

// Child is the first thing the main function of an engine calls. In a process started with Command it converts the picture and
// ends the process; otherwise it does nothing.
func Child() {
	if len(os.Args) < 2 || os.Args[1] != Command {
		return
	}
	var numbers [2]int // the longest edge, and the length of the watermark in front of the picture
	for i, arg := range os.Args[2:] {
		n, err := strconv.Atoi(arg)
		if err != nil || n < 0 || i >= len(numbers) {
			fmt.Fprintln(os.Stderr, "usage: image-codec [longest edge [bytes of the watermark]]")
			os.Exit(2)
		}
		numbers[i] = n
	}
	if err := Main(os.Stdin, os.Stdout, numbers[0], numbers[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

// Main reads one picture and writes one line of JSON, {"width":w,"height":h,"sizes":[{"preset":p,"bytes":n}]}, then the WebP bytes
// of the picture and those of each size, or
// {"status":415,"message":"..."}. A picture with a longer edge than edge is made smaller first; 0 keeps every size.
// The first mark bytes of the input are a watermark for it.
func Main(in io.Reader, out io.Writer, edge, mark int) error {
	var over *image.NRGBA
	if mark > 0 {
		data := make([]byte, mark)
		if _, err := io.ReadFull(in, data); err != nil {
			return err
		}
		var err error
		if over, err = decode(data); err != nil {
			return fmt.Errorf("the watermark: %w", err)
		}
	}
	data, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	pixels, err := decode(data)
	var refused *Refusal
	if errors.As(err, &refused) {
		return json.NewEncoder(out).Encode(refused)
	}
	if err != nil {
		return err
	}
	if size := pixels.Rect.Size(); edge > 0 && max(size.X, size.Y) > edge {
		pixels = plain(imaging.Fit(pixels, edge, edge, imaging.Lanczos))
	}
	picture, err := encode(stamp(pixels, over), quality)
	if err != nil {
		return err
	}
	sizes, err := versions(pixels, over)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(out).Encode(struct {
		Width  int       `json:"width"`
		Height int       `json:"height"`
		Sizes  []Version `json:"sizes,omitempty"`
	}{pixels.Rect.Dx(), pixels.Rect.Dy(), sizes}); err != nil {
		return err
	}
	if _, err := out.Write(picture); err != nil {
		return err
	}
	for _, v := range sizes {
		if _, err := out.Write(v.data); err != nil {
			return err
		}
	}
	return nil
}
