package crdt

import (
	"errors"
	"math"
	"slices"
	"unicode/utf8"
)

// Primitives of the binary formats. This file, codec_binary.go and
// model_codec_binary.go must not depend on reflection, which includes fmt and
// encoding/json, to keep WebAssembly builds small.

// ErrInvalidEncoding is returned when binary data cannot be decoded.
var ErrInvalidEncoding = errors.New("crdt: invalid binary encoding")

// ErrNotEncodable is returned for content that a binary format has no
// representation for: constants of unusual Go types, too deeply nested values,
// or numbers out of range.
var ErrNotEncodable = errors.New("crdt: value cannot be encoded")

const (
	maxSafeInteger = 1<<53 - 1 // in JavaScript
	// maxNesting is for nodes, and the same limit as in encoding/json.
	maxNesting = 10000
	// maxCBORNesting is lower, because WebAssembly has a small stack. Package sync
	// has the same limit.
	maxCBORNesting = 1000
	// maxPrealloc is how many items a decoder allocates before it has seen them.
	maxPrealloc = 64
)

// binWriter and binReader remember the first error, after which they do nothing.
type binWriter struct {
	b   []byte
	err error
}

func (w *binWriter) fail() { w.err = ErrNotEncodable }

// result returns no data after an error, so that nobody stores half of it.
func (w *binWriter) result() ([]byte, error) {
	if w.err != nil {
		return nil, w.err
	}
	return w.b, nil
}

func (w *binWriter) u8(v byte) { w.b = append(w.b, v) }

// vu57 writes 7 bits per byte, lowest first, and 8 in the last one.
func (w *binWriter) vu57(v uint64) {
	if v >= 1<<57 {
		w.fail()
		return
	}
	w.varint(v, 7)
}

// b1vu56 is a vu57 that sacrifices the highest bit of the first byte to a flag.
func (w *binWriter) b1vu56(flag bool, v uint64) {
	if v >= 1<<56 {
		w.fail()
		return
	}
	first := byte(v & 0x3F)
	if flag {
		first |= 0x80
	}
	if v < 0x40 {
		w.u8(first)
		return
	}
	w.u8(first | 0x40)
	w.varint(v>>6, 6)
}

func (w *binWriter) varint(v uint64, bytesBeforeLast int) {
	for ; bytesBeforeLast > 0; bytesBeforeLast-- {
		if v < 0x80 {
			w.u8(byte(v))
			return
		}
		w.u8(byte(v) | 0x80)
		v >>= 7
	}
	w.u8(byte(v))
}

type binReader struct {
	b   []byte // what has not been read yet
	err error
}

func (r *binReader) fail() { r.b, r.err = nil, ErrInvalidEncoding }

func (r *binReader) u8() byte {
	if len(r.b) == 0 {
		r.fail()
		return 0
	}
	v := r.b[0]
	r.b = r.b[1:]
	return v
}

func (r *binReader) bytes(n int) []byte {
	if n < 0 || n > len(r.b) {
		r.fail()
		return nil
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}

func (r *binReader) vu57() uint64 { return r.varint(7) }

func (r *binReader) b1vu56() (flag bool, v uint64) {
	first := r.u8()
	v = uint64(first & 0x3F)
	if first&0x40 != 0 {
		v |= r.varint(6) << 6
	}
	return first&0x80 != 0, v
}

func (r *binReader) varint(bytesBeforeLast int) uint64 {
	var v uint64
	for i := range bytesBeforeLast {
		b := r.u8()
		v |= uint64(b&0x7F) << (7 * i)
		if b&0x80 == 0 {
			return v
		}
	}
	return v | uint64(r.u8())<<(7*bytesBeforeLast)
}

// span reads a length that is not backed by data, like that of a tombstone.
func (r *binReader) span(v uint64) int {
	if v > maxSafeInteger || uint64(int(v)) != v {
		r.fail()
		return 0
	}
	return int(v)
}

// count checks the number of items that follow, each of which takes at least size
// bytes. That alone does not make it safe to allocate memory for all of them:
// nested lists can each claim the same bytes. Loops must stop after an error for
// the same reason. Use list where possible.
func (r *binReader) count(v uint64, size int) int {
	if v > uint64(len(r.b)/size) {
		r.fail()
		return 0
	}
	return int(v)
}

// list reads the given number of items, which count has checked.
func list[T any](r *binReader, size int, item func() T) []T {
	out := make([]T, 0, min(size, maxPrealloc))
	for i := 0; i < size && r.err == nil; i++ {
		out = append(out, item())
	}
	return out
}

// ---------- CBOR (RFC 8949) ----------

const (
	cborUint byte = iota << 5
	cborNegative
	cborBytes
	cborText
	cborArray
	cborMap
	cborTag
	cborSimple

	cborUndefined = cborSimple | 23
)

// MarshalCBOR encodes a constant: nil, Undefined, booleans, numbers, strings,
// []byte, []any and map[string]any. Equal values yield equal bytes.
func MarshalCBOR(v any) ([]byte, error) {
	w := &binWriter{}
	w.cbor(v, 0)
	return w.result()
}

// UnmarshalCBOR decodes a constant. Like in encoding/json, numbers are float64,
// except for integers that a float64 cannot represent.
func UnmarshalCBOR(data []byte) (any, error) {
	r := &binReader{b: data}
	v := r.cbor(0)
	if len(r.b) > 0 {
		r.fail()
	}
	if r.err != nil {
		return nil, r.err
	}
	return v, nil
}

func (w *binWriter) cborHead(major byte, n uint64) {
	switch {
	case n < 24:
		w.u8(major | byte(n))
	case n <= math.MaxUint8:
		w.b = append(w.b, major|24, byte(n))
	case n <= math.MaxUint16:
		w.b = append(w.b, major|25, byte(n>>8), byte(n))
	case n <= math.MaxUint32:
		w.b = append(w.b, major|26, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	default:
		w.u8(major | 27)
		w.u64(n)
	}
}

func (w *binWriter) u64(n uint64) {
	for shift := 56; shift >= 0; shift -= 8 {
		w.u8(byte(n >> shift))
	}
}

func (w *binWriter) cborText(s string) {
	s = toValidUTF8(s)
	w.cborHead(cborText, uint64(len(s)))
	w.b = append(w.b, s...)
}

func (w *binWriter) cborInt(n int64) {
	if n < 0 {
		w.cborHead(cborNegative, uint64(-1-n))
	} else {
		w.cborHead(cborUint, uint64(n))
	}
}

func (w *binWriter) cbor(v any, depth int) {
	if depth > maxCBORNesting {
		w.fail()
	}
	if w.err != nil {
		return
	}
	switch v := v.(type) {
	case nil:
		w.u8(cborSimple | 22)
	case Undefined:
		w.u8(cborUndefined)
	case bool:
		if v {
			w.u8(cborSimple | 21)
		} else {
			w.u8(cborSimple | 20)
		}
	case string:
		w.cborText(v)
	case []byte:
		w.cborHead(cborBytes, uint64(len(v)))
		w.b = append(w.b, v...)
	case []any:
		w.cborHead(cborArray, uint64(len(v)))
		for _, item := range v {
			w.cbor(item, depth+1)
		}
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		w.cborHead(cborMap, uint64(len(v)))
		for _, key := range keys {
			w.cborText(key)
			w.cbor(v[key], depth+1)
		}
	case float64:
		if v == math.Trunc(v) && math.Abs(v) <= maxSafeInteger && !(v == 0 && math.Signbit(v)) {
			w.cborInt(int64(v))
			return
		}
		w.u8(cborSimple | 27)
		w.u64(math.Float64bits(v))
	case float32:
		w.cbor(float64(v), depth)
	case int:
		w.cborInt(int64(v))
	case int8:
		w.cborInt(int64(v))
	case int16:
		w.cborInt(int64(v))
	case int32:
		w.cborInt(int64(v))
	case int64:
		w.cborInt(v)
	case uint:
		w.cborHead(cborUint, uint64(v))
	case uint8:
		w.cborHead(cborUint, uint64(v))
	case uint16:
		w.cborHead(cborUint, uint64(v))
	case uint32:
		w.cborHead(cborUint, uint64(v))
	case uint64:
		w.cborHead(cborUint, v)
	default:
		w.fail()
	}
}

func (r *binReader) cborHead() (major, info byte, n uint64) {
	first := r.u8()
	major, info = first&0xE0, first&0x1F
	switch {
	case info < 24:
		return major, info, uint64(info)
	case info > 27: // reserved, or of indefinite length
		r.fail()
		return major, info, 0
	}
	for range 1 << (info - 24) {
		n = n<<8 | uint64(r.u8())
	}
	return major, info, n
}

func (r *binReader) cborText() string {
	major, _, n := r.cborHead()
	s := string(r.bytes(r.count(n, 1)))
	if major != cborText || !utf8.ValidString(s) {
		r.fail()
	}
	return s
}

func (r *binReader) cbor(depth int) any {
	if depth > maxCBORNesting {
		r.fail()
		return nil
	}
	if len(r.b) > 0 && r.b[0]&0xE0 == cborText {
		return r.cborText()
	}
	major, info, n := r.cborHead()
	switch major {
	case cborUint:
		switch {
		case n <= maxSafeInteger:
			return float64(n)
		case n <= math.MaxInt64:
			return int64(n)
		}
		return n
	case cborNegative:
		switch {
		case n < maxSafeInteger:
			return -1 - float64(n)
		case n <= math.MaxInt64:
			return -1 - int64(n)
		}
	case cborBytes:
		return append([]byte{}, r.bytes(r.count(n, 1))...)
	case cborArray:
		return list(r, r.count(n, 1), func() any { return r.cbor(depth + 1) })
	case cborMap:
		size := r.count(n, 2)
		out := make(map[string]any, min(size, maxPrealloc))
		for range size {
			key := r.cborText()
			out[key] = r.cbor(depth + 1)
			if r.err != nil {
				return nil
			}
		}
		return out
	case cborSimple:
		switch info {
		case 20:
			return false
		case 21:
			return true
		case 22:
			return nil
		case 23:
			return Undefined{}
		case 25:
			return float16(uint16(n))
		case 26:
			return float64(math.Float32frombits(uint32(n)))
		case 27:
			return math.Float64frombits(n)
		}
	}
	r.fail()
	return nil
}

func float16(bits uint16) float64 {
	exponent, fraction := int(bits>>10&0x1F), float64(bits&0x3FF)
	var v float64
	switch exponent {
	case 0:
		v = math.Ldexp(fraction, -24)
	case 31:
		if v = math.Inf(1); fraction != 0 {
			return math.NaN()
		}
	default:
		v = math.Ldexp(1024+fraction, exponent-25)
	}
	if bits>>15 != 0 {
		v = -v
	}
	return v
}

// isWTF8 reports whether s is UTF-8, apart from halves of surrogate pairs.
func isWTF8(s string) bool {
	for i := 0; i < len(s); {
		size, _ := utf16Width(s[i:])
		if size == 1 && s[i] >= utf8.RuneSelf {
			return false
		}
		i += size
	}
	return true
}
