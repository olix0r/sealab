package bsky

import (
	"encoding/binary"
	"errors"
	"math"
	"unicode/utf8"
)

// link is a CID in DAG-CBOR: the bytes of the CID, without the prefix 0.
type link string

// maxNesting is the most levels of lists and maps that decodeCBOR reads.
const maxNesting = 32

var errCBOR = errors.New("not DAG-CBOR")

// decodeCBOR reads one value of DAG-CBOR that fills data. It gives uint64,
// int64, float64, []byte, string, link, []any, map[string]any, bool or nil. It
// takes a length that is not the shortest one, and keys in any order: the CID
// of a block, and not its form, says that it is the block.
func decodeCBOR(data []byte) (any, error) {
	v, rest, err := cborValue(data, 0)
	if err == nil && len(rest) != 0 {
		err = errCBOR
	}
	if err != nil {
		return nil, err
	}
	return v, nil
}

func cborValue(b []byte, depth int) (any, []byte, error) {
	if len(b) == 0 || depth > maxNesting {
		return nil, nil, errCBOR
	}
	major, info := b[0]>>5, b[0]&31
	b = b[1:]
	if major == 7 {
		switch {
		case info == 20:
			return false, b, nil
		case info == 21:
			return true, b, nil
		case info == 22:
			return nil, b, nil
		case info == 27 && len(b) >= 8:
			return math.Float64frombits(binary.BigEndian.Uint64(b)), b[8:], nil
		}
		return nil, nil, errCBOR
	}
	n := uint64(info)
	if info >= 24 {
		size := 1 << (info - 24)
		if info > 27 || len(b) < size {
			return nil, nil, errCBOR
		}
		n = 0
		for _, c := range b[:size] {
			n = n<<8 | uint64(c)
		}
		b = b[size:]
	}
	switch major {
	case 0:
		return n, b, nil
	case 1:
		if n > math.MaxInt64 {
			return nil, nil, errCBOR
		}
		return -1 - int64(n), b, nil
	case 2, 3:
		if n > uint64(len(b)) {
			return nil, nil, errCBOR
		}
		if major == 2 {
			return b[:n], b[n:], nil
		}
		if !utf8.Valid(b[:n]) {
			return nil, nil, errCBOR
		}
		return string(b[:n]), b[n:], nil
	case 4:
		// Each item has at least one byte, so this bounds the list.
		if n > uint64(len(b)) {
			return nil, nil, errCBOR
		}
		out := []any{}
		for range n {
			v, rest, err := cborValue(b, depth+1)
			if err != nil {
				return nil, nil, err
			}
			out, b = append(out, v), rest
		}
		return out, b, nil
	case 5:
		if n > uint64(len(b)) {
			return nil, nil, errCBOR
		}
		out := map[string]any{}
		for range n {
			k, rest, err := cborValue(b, depth+1)
			if err != nil {
				return nil, nil, err
			}
			key, ok := k.(string)
			if _, twice := out[key]; !ok || twice {
				return nil, nil, errCBOR
			}
			v, rest, err := cborValue(rest, depth+1)
			if err != nil {
				return nil, nil, err
			}
			out[key], b = v, rest
		}
		return out, b, nil
	}
	// Major type 6: the tag 42, a CID, is the one tag of DAG-CBOR.
	v, rest, err := cborValue(b, depth+1)
	if err != nil {
		return nil, nil, err
	}
	c, ok := v.([]byte)
	if n != 42 || !ok || len(c) < 2 || c[0] != 0 {
		return nil, nil, errCBOR
	}
	return link(c[1:]), rest, nil
}
