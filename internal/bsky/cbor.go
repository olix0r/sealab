package bsky

import (
	"errors"
	"strings"
)

// The functions of this file read DAG-CBOR where it is. They build no value of
// it: a map of 3 bytes is hundreds of bytes in Go, and a stranger writes the
// blocks. They take a length that is not the shortest one, and keys in any
// order: the CID of a block, and not its form, says that it is the block.

// link is a CID in DAG-CBOR: the bytes of the CID, without the prefix 0.
type link string

// maxNesting is the most levels of lists, maps and tags in a value.
const maxNesting = 32

var errCBOR = errors.New("not DAG-CBOR")

// The major types of CBOR that this file names.
const (
	cborUint  = 0
	cborBytes = 2
	cborText  = 3
	cborList  = 4
	cborMap   = 5
	cborTag   = 6
	cborOther = 7
)

// cborNull is the value null.
const cborNull = "\xf6"

// cborStart reads the start of a value: its major type, and its number, which
// is the length of a text, of bytes, of a list or of a map.
func cborStart(b []byte) (major byte, n uint64, rest []byte, err error) {
	if len(b) == 0 {
		return 0, 0, nil, errCBOR
	}
	major, n, b = b[0]>>5, uint64(b[0]&31), b[1:]
	if major == cborOther {
		// false, true, null and a float of 64 bits are the ones of DAG-CBOR.
		switch {
		case n >= 20 && n <= 22:
			return major, n, b, nil
		case n == 27 && len(b) >= 8:
			return major, n, b[8:], nil
		}
		return 0, 0, nil, errCBOR
	}
	if n < 24 {
		return major, n, b, nil
	}
	if n > 27 || len(b) < 1<<(n-24) {
		return 0, 0, nil, errCBOR
	}
	size := 1 << (n - 24)
	n = 0
	for _, c := range b[:size] {
		n = n<<8 | uint64(c)
	}
	return major, n, b[size:], nil
}

// cborNext splits b after its first value.
func cborNext(b []byte, depth int) (value, rest []byte, err error) {
	if depth > maxNesting {
		return nil, nil, errCBOR
	}
	major, n, rest, err := cborStart(b)
	if err != nil {
		return nil, nil, err
	}
	items := uint64(0)
	switch major {
	case cborBytes, cborText:
		if n > uint64(len(rest)) {
			return nil, nil, errCBOR
		}
		rest = rest[n:]
	case cborList, cborMap:
		// Each item has at least one byte.
		if n > uint64(len(rest)) {
			return nil, nil, errCBOR
		}
		if items = n; major == cborMap {
			items = 2 * n
		}
	case cborTag:
		items = 1
	}
	for range items {
		if _, rest, err = cborNext(rest, depth+1); err != nil {
			return nil, nil, err
		}
	}
	return b[:len(b)-len(rest)], rest, nil
}

// cborMember is a member of a map that a caller of cborMembers asks for, and value
// is nil when the map lacks it.
type cborMember struct {
	name  string
	value []byte
}

// cborMembers reads the map that fills b, and sets the value of each member of
// want. A member of want that the map has twice is an error.
func cborMembers(b []byte, want []cborMember) error {
	major, n, b, err := cborStart(b)
	if err != nil || major != cborMap || n > uint64(len(b)) {
		return errCBOR
	}
	for range n {
		key, rest, err := cborNext(b, 1)
		if err != nil {
			return err
		}
		name, ok := cborString(key, cborText)
		if !ok {
			return errCBOR
		}
		value, rest, err := cborNext(rest, 1)
		if err != nil {
			return err
		}
		for i := range want {
			if want[i].name == string(name) {
				if want[i].value != nil {
					return errCBOR
				}
				want[i].value = value
			}
		}
		b = rest
	}
	if len(b) != 0 {
		return errCBOR
	}
	return nil
}

// cborString gives the content of a value that cborNext gave, when it is of
// the major type: cborText or cborBytes.
func cborString(value []byte, major byte) ([]byte, bool) {
	m, _, rest, err := cborStart(value)
	return rest, err == nil && m == major
}

// cborNumber gives the number of a value that cborNext gave, when it is one
// of 0 or more.
func cborNumber(value []byte) (uint64, bool) {
	m, n, _, err := cborStart(value)
	return n, err == nil && m == cborUint
}

// cborLink gives the CID of a value that cborNext gave, when the value is one
// of the kind that a repository uses. The bytes are those of value.
func cborLink(value []byte) ([]byte, bool) {
	m, n, rest, err := cborStart(value)
	if err != nil || m != cborTag || n != 42 {
		return nil, false
	}
	c, ok := cborString(rest, cborBytes)
	if !ok || len(c) != cidSize+1 || c[0] != 0 || !strings.HasPrefix(string(c[1:1+len(cidHead)]), cidHead) {
		return nil, false
	}
	return c[1:], true
}
