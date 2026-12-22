package adminauth

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
)

// The authenticator QR code: a port of uqr 0.1.3 (itself Nayuki's generator) as the TypeScript engine calls it for
// the setup answer, error correction M, border 4, no boost of the correction level, best mask by penalty. The bytes
// of the SVG are compared with the library's on a corpus (qr_test.go). Nothing is sent to a QR service.

const (
	typeData = iota
	typeFunction
	typePosition
	typeTiming
	typeAlignment
)

var (
	// Level M of uqr's EccMap is [1, 0]: ordinal 1, format bits 0.
	eccPerBlockM = [41]int{-1, 10, 16, 26, 18, 24, 16, 18, 22, 22, 26, 30, 22, 22, 24, 24, 28, 28, 26, 26, 26, 26, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28}
	blocksM      = [41]int{-1, 1, 1, 1, 2, 2, 4, 4, 4, 5, 5, 5, 8, 9, 9, 10, 10, 11, 13, 14, 16, 17, 17, 18, 20, 21, 23, 25, 26, 28, 29, 31, 33, 35, 37, 38, 40, 43, 45, 47, 49}
)

const alphanumericCharset = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ $%*+-./:"

var (
	numericText      = regexp.MustCompile(`^[0-9]*$`)
	alphanumericText = regexp.MustCompile(`^[A-Z0-9 $%*+./:-]*$`)
)

type qrCode struct {
	version, size int
	modules       [][]bool
	types         [][]int
}

func rawDataModules(ver int) int {
	r := (16*ver+128)*ver + 64
	if ver >= 2 {
		n := ver/7 + 2
		r -= (25*n-10)*n - 55
		if ver >= 7 {
			r -= 36
		}
	}
	return r
}

func dataCodewords(ver int) int {
	return rawDataModules(ver)/8 - eccPerBlockM[ver]*blocksM[ver]
}

func bit(x, i int) bool { return uint(x)>>uint(i)&1 != 0 }

func appendBits(val, n int, bb *[]int) {
	for i := n - 1; i >= 0; i-- {
		*bb = append(*bb, int(uint(val)>>uint(i)&1))
	}
}

// qrSVG is renderSVG(text, {ecc: 'M', border: 4, whiteColor: '#ffffff', blackColor: '#000000'}).
func qrSVG(text string) (string, error) {
	var mode, ccBits [4]int
	var bits []int
	chars := 0
	switch {
	case text == "":
		mode = [4]int{}
	case numericText.MatchString(text):
		mode, chars = [4]int{1, 10, 12, 14}, len(text)
		for i := 0; i < len(text); {
			n := min(len(text)-i, 3)
			v, _ := strconv.Atoi(text[i : i+n])
			appendBits(v, n*3+1, &bits)
			i += n
		}
	case alphanumericText.MatchString(text):
		mode, chars = [4]int{2, 9, 11, 13}, len(text)
		i := 0
		for ; i+2 <= len(text); i += 2 {
			appendBits(strings.IndexByte(alphanumericCharset, text[i])*45+strings.IndexByte(alphanumericCharset, text[i+1]), 11, &bits)
		}
		if i < len(text) {
			appendBits(strings.IndexByte(alphanumericCharset, text[i]), 6, &bits)
		}
	default:
		mode, chars = [4]int{4, 8, 16, 16}, len(text)
		for _, b := range []byte(text) {
			appendBits(int(b), 8, &bits)
		}
	}
	_ = ccBits
	segments := text != ""
	version, used := 0, 0
	for v := 1; ; v++ {
		if v > 40 {
			return "", errors.New("adminauth: QR data too long")
		}
		need := 0
		if segments {
			cc := mode[(v+7)/17+1]
			if chars >= 1<<cc {
				need = 1 << 30
			} else {
				need = 4 + cc + len(bits)
			}
		}
		if need <= dataCodewords(v)*8 {
			version, used = v, need
			break
		}
	}
	_ = used
	var bb []int
	if segments {
		appendBits(mode[0], 4, &bb)
		appendBits(chars, mode[(version+7)/17+1], &bb)
		bb = append(bb, bits...)
	}
	capacity := dataCodewords(version) * 8
	appendBits(0, min(4, capacity-len(bb)), &bb)
	appendBits(0, (8-len(bb)%8)%8, &bb)
	for pad := 236; len(bb) < capacity; pad ^= 236 ^ 17 {
		appendBits(pad, 8, &bb)
	}
	words := make([]int, (len(bb)+7)/8)
	for i, b := range bb {
		words[i>>3] |= b << (7 - i&7)
	}
	q := newQR(version, words)
	const border = 4
	size := q.size + 2*border
	var sb strings.Builder
	sb.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ` + strconv.Itoa(size*10) + ` ` + strconv.Itoa(size*10) + `">`)
	sb.WriteString(`<rect fill="#ffffff" width="` + strconv.Itoa(size*10) + `" height="` + strconv.Itoa(size*10) + `"/>`)
	sb.WriteString(`<path fill="#000000" d="`)
	for row := 0; row < size; row++ {
		for col := 0; col < size; col++ {
			r, c := row-border, col-border
			if r >= 0 && c >= 0 && r < q.size && c < q.size && q.modules[r][c] {
				x, y := strconv.Itoa(col*10), strconv.Itoa(row*10)
				sb.WriteString("M" + x + "," + y + "h10v10h-10z")
			}
		}
	}
	sb.WriteString(`"/></svg>`)
	return sb.String(), nil
}

func newQR(version int, data []int) *qrCode {
	q := &qrCode{version: version, size: version*4 + 17}
	for i := 0; i < q.size; i++ {
		q.modules = append(q.modules, make([]bool, q.size))
		q.types = append(q.types, make([]int, q.size))
	}
	q.drawFunctionPatterns()
	q.drawCodewords(q.addECC(data))
	best, min := 0, 1<<30
	for i := 0; i < 8; i++ {
		q.applyMask(i)
		q.drawFormatBits(i)
		if p := q.penalty(); p < min {
			best, min = i, p
		}
		q.applyMask(i)
	}
	q.applyMask(best)
	q.drawFormatBits(best)
	return q
}

func (q *qrCode) set(x, y int, dark bool, kind int) { q.modules[y][x], q.types[y][x] = dark, kind }

func (q *qrCode) drawFunctionPatterns() {
	for i := 0; i < q.size; i++ {
		q.set(6, i, i%2 == 0, typeTiming)
		q.set(i, 6, i%2 == 0, typeTiming)
	}
	q.finder(3, 3)
	q.finder(q.size-4, 3)
	q.finder(3, q.size-4)
	pos := q.alignmentPositions()
	n := len(pos)
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			if !(i == 0 && j == 0 || i == 0 && j == n-1 || i == n-1 && j == 0) {
				q.alignment(pos[i], pos[j])
			}
		}
	}
	q.drawFormatBits(0)
	q.drawVersion()
}

func (q *qrCode) drawFormatBits(mask int) {
	data := 0<<3 | mask // level M: format bits 0
	rem := data
	for i := 0; i < 10; i++ {
		rem = rem<<1 ^ (rem>>9)*1335
	}
	bits := (data<<10 | rem) ^ 21522
	for i := 0; i <= 5; i++ {
		q.set(8, i, bit(bits, i), typeFunction)
	}
	q.set(8, 7, bit(bits, 6), typeFunction)
	q.set(8, 8, bit(bits, 7), typeFunction)
	q.set(7, 8, bit(bits, 8), typeFunction)
	for i := 9; i < 15; i++ {
		q.set(14-i, 8, bit(bits, i), typeFunction)
	}
	for i := 0; i < 8; i++ {
		q.set(q.size-1-i, 8, bit(bits, i), typeFunction)
	}
	for i := 8; i < 15; i++ {
		q.set(8, q.size-15+i, bit(bits, i), typeFunction)
	}
	q.set(8, q.size-8, true, typeFunction)
}

func (q *qrCode) drawVersion() {
	if q.version < 7 {
		return
	}
	rem := q.version
	for i := 0; i < 12; i++ {
		rem = rem<<1 ^ (rem>>11)*7973
	}
	bits := q.version<<12 | rem
	for i := 0; i < 18; i++ {
		c := bit(bits, i)
		a, b := q.size-11+i%3, i/3
		q.set(a, b, c, typeFunction)
		q.set(b, a, c, typeFunction)
	}
}

func abs(a int) int {
	if a < 0 {
		return -a
	}
	return a
}

func (q *qrCode) finder(x, y int) {
	for dy := -4; dy <= 4; dy++ {
		for dx := -4; dx <= 4; dx++ {
			d := max(abs(dx), abs(dy))
			xx, yy := x+dx, y+dy
			if xx >= 0 && xx < q.size && yy >= 0 && yy < q.size {
				q.set(xx, yy, d != 2 && d != 4, typePosition)
			}
		}
	}
}

func (q *qrCode) alignment(x, y int) {
	for dy := -2; dy <= 2; dy++ {
		for dx := -2; dx <= 2; dx++ {
			q.set(x+dx, y+dy, max(abs(dx), abs(dy)) != 1, typeAlignment)
		}
	}
}

func (q *qrCode) alignmentPositions() []int {
	if q.version == 1 {
		return nil
	}
	n := q.version/7 + 2
	step := 26
	if q.version != 32 {
		step = ((q.version*4 + 4 + (n*2 - 2) - 1) / (n*2 - 2)) * 2
	}
	out := make([]int, n)
	out[0] = 6
	for i, pos := n-1, q.size-7; i >= 1; i, pos = i-1, pos-step {
		out[i] = pos
	}
	return out
}

func (q *qrCode) addECC(data []int) []int {
	ver := q.version
	blocksN, eccLen := blocksM[ver], eccPerBlockM[ver]
	raw := rawDataModules(ver) / 8
	short := blocksN - raw%blocksN
	shortLen := raw / blocksN
	div := rsDivisor(eccLen)
	var blocks [][]int
	for i, k := 0, 0; i < blocksN; i++ {
		n := shortLen - eccLen
		if i >= short {
			n++
		}
		dat := append([]int{}, data[k:k+n]...)
		k += n
		ecc := rsRemainder(dat, div)
		if i < short {
			dat = append(dat, 0)
		}
		blocks = append(blocks, append(dat, ecc...))
	}
	var out []int
	for i := 0; i < len(blocks[0]); i++ {
		for j, b := range blocks {
			if i != shortLen-eccLen || j >= short {
				out = append(out, b[i])
			}
		}
	}
	return out
}

func rsMultiply(x, y int) int {
	z := 0
	for i := 7; i >= 0; i-- {
		z = z<<1 ^ (z>>7)*285
		z ^= (y >> uint(i) & 1) * x
	}
	return z
}

func rsDivisor(degree int) []int {
	out := make([]int, degree)
	out[degree-1] = 1
	root := 1
	for i := 0; i < degree; i++ {
		for j := range out {
			out[j] = rsMultiply(out[j], root)
			if j+1 < len(out) {
				out[j] ^= out[j+1]
			}
		}
		root = rsMultiply(root, 2)
	}
	return out
}

func rsRemainder(data, divisor []int) []int {
	out := make([]int, len(divisor))
	for _, b := range data {
		factor := b ^ out[0]
		copy(out, out[1:])
		out[len(out)-1] = 0
		for i, c := range divisor {
			out[i] ^= rsMultiply(c, factor)
		}
	}
	return out
}

func (q *qrCode) drawCodewords(data []int) {
	i := 0
	for right := q.size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for vert := 0; vert < q.size; vert++ {
			for j := 0; j < 2; j++ {
				x := right - j
				upward := (right+1)&2 == 0
				y := vert
				if upward {
					y = q.size - 1 - vert
				}
				if q.types[y][x] == typeData && i < len(data)*8 {
					q.modules[y][x] = bit(data[i>>3], 7-i&7)
					i++
				}
			}
		}
	}
}

func (q *qrCode) applyMask(mask int) {
	for y := 0; y < q.size; y++ {
		for x := 0; x < q.size; x++ {
			var invert bool
			switch mask {
			case 0:
				invert = (x+y)%2 == 0
			case 1:
				invert = y%2 == 0
			case 2:
				invert = x%3 == 0
			case 3:
				invert = (x+y)%3 == 0
			case 4:
				invert = (x/3+y/2)%2 == 0
			case 5:
				invert = x*y%2+x*y%3 == 0
			case 6:
				invert = (x*y%2+x*y%3)%2 == 0
			case 7:
				invert = ((x+y)%2+x*y%3)%2 == 0
			default:
				panic("adminauth: QR mask out of range")
			}
			if q.types[y][x] == typeData && invert {
				q.modules[y][x] = !q.modules[y][x]
			}
		}
	}
}

func (q *qrCode) penalty() int {
	result := 0
	for pass := 0; pass < 2; pass++ {
		for a := 0; a < q.size; a++ {
			run, runLen := false, 0
			hist := [7]int{}
			for b := 0; b < q.size; b++ {
				m := q.modules[a][b]
				if pass == 1 {
					m = q.modules[b][a]
				}
				if m == run {
					runLen++
					if runLen == 5 {
						result += 3
					} else if runLen > 5 {
						result++
					}
				} else {
					q.addHistory(runLen, &hist)
					if !run {
						result += q.countPatterns(hist) * 40
					}
					run, runLen = m, 1
				}
			}
			result += q.terminate(run, runLen, &hist) * 40
		}
	}
	for y := 0; y < q.size-1; y++ {
		for x := 0; x < q.size-1; x++ {
			c := q.modules[y][x]
			if c == q.modules[y][x+1] && c == q.modules[y+1][x] && c == q.modules[y+1][x+1] {
				result += 3
			}
		}
	}
	dark := 0
	for _, row := range q.modules {
		for _, c := range row {
			if c {
				dark++
			}
		}
	}
	total := q.size * q.size
	k := (abs(dark*20-total*10)+total-1)/total - 1
	return result + k*10
}

func (q *qrCode) countPatterns(h [7]int) int {
	n := h[1]
	core := n > 0 && h[2] == n && h[3] == n*3 && h[4] == n && h[5] == n
	out := 0
	if core && h[0] >= n*4 && h[6] >= n {
		out++
	}
	if core && h[6] >= n*4 && h[0] >= n {
		out++
	}
	return out
}

func (q *qrCode) terminate(color bool, length int, h *[7]int) int {
	if color {
		q.addHistory(length, h)
		length = 0
	}
	length += q.size
	q.addHistory(length, h)
	return q.countPatterns(*h)
}

func (q *qrCode) addHistory(length int, h *[7]int) {
	if h[0] == 0 {
		length += q.size
	}
	copy(h[1:], h[:6])
	h[0] = length
}
