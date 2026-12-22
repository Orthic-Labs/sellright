package webauthn

import (
	"errors"
	"math"
)

var errCBOR = errors.New("malformed CBOR")

// item reads one CBOR value from the start of b and returns what follows it. Integers are int64, maps map[any]any. Only the
// shortest encoding of a length or integer is accepted: the source re-encodes what it read and refuses a different size.
func item(b []byte, depth int) (v any, rest []byte, err error) {
	if len(b) == 0 || depth > 16 {
		return nil, nil, errCBOR
	}
	major, arg := b[0]>>5, b[0]&31
	b = b[1:]
	if major == 7 {
		switch arg {
		case 20, 21:
			return arg == 21, b, nil
		case 22, 23:
			return nil, b, nil
		}
		return nil, nil, errCBOR // no field of an authenticator is a float
	}
	n := uint64(arg)
	if arg >= 24 {
		width := 1 << (arg - 24)
		if arg > 27 || len(b) < width {
			return nil, nil, errCBOR
		}
		n = 0
		for _, c := range b[:width] {
			n = n<<8 | uint64(c)
		}
		if width == 1 && n < 24 || width > 1 && n>>(4*width) == 0 {
			return nil, nil, errCBOR
		}
		b = b[width:]
	}
	if n > math.MaxInt64 {
		return nil, nil, errCBOR
	}
	switch major {
	case 0:
		return int64(n), b, nil
	case 1:
		return -int64(n) - 1, b, nil
	case 2, 3:
		if n > uint64(len(b)) {
			return nil, nil, errCBOR
		}
		if major == 3 {
			return string(b[:n]), b[n:], nil
		}
		return b[:n], b[n:], nil
	case 4:
		out := []any{}
		for range n {
			if v, b, err = item(b, depth+1); err != nil {
				return nil, nil, err
			}
			out = append(out, v)
		}
		return out, b, nil
	case 5:
		out := map[any]any{}
		for range n {
			var k any
			if k, b, err = item(b, depth+1); err != nil {
				return nil, nil, err
			}
			switch k.(type) {
			case int64, string:
			default:
				return nil, nil, errCBOR
			}
			if _, twice := out[k]; twice {
				return nil, nil, errCBOR
			}
			if v, b, err = item(b, depth+1); err != nil {
				return nil, nil, err
			}
			out[k] = v
		}
		return out, b, nil
	}
	return nil, nil, errCBOR
}

func cborMap(b []byte) (map[any]any, []byte, error) {
	v, rest, err := item(b, 0)
	m, ok := v.(map[any]any)
	if err == nil && !ok {
		err = errCBOR
	}
	return m, rest, err
}
