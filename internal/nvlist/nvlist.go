// Package nvlist encodes and decodes the packed form of FreeBSD's
// name/value lists (libnv, sys/contrib/libnv), the format the kernel
// accepts and returns in nvlist-based ioctls.
//
// The packed form, as nvlist_pack(9) writes it:
//
//	nvlist header (19 bytes, packed):
//	  u8 magic 0x6c, u8 version 0, u8 flags,
//	  u64 descriptors, u64 size (bytes after this header to the end of the buffer)
//	pair header (19 bytes, packed):
//	  u8 type, u16 namesize (incl. NUL), u64 datasize, u64 nitems
//	  then the NUL-terminated name and the data
//
// A nested list follows its pair header as a complete list (header and
// pairs) and ends with a pair of type NVLIST_UP; each element of a list
// array is a complete list followed by a pair of type NVLIST_ARRAY_NEXT.
// Integers are in the byte order the BIG_ENDIAN flag names.
//
// Descriptors are not supported: they cannot cross an ioctl.
package nvlist

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
)

// Type is a pair's type (sys/nv.h).
type Type uint8

// Pair types.
const (
	TypeNull        Type = 1
	TypeBool        Type = 2
	TypeNumber      Type = 3
	TypeString      Type = 4
	TypeNVList      Type = 5
	TypeDescriptor  Type = 6
	TypeBinary      Type = 7
	TypeBoolArray   Type = 8
	TypeNumberArray Type = 9
	TypeStringArray Type = 10
	TypeNVListArray Type = 11
	TypeDescArray   Type = 12

	typeArrayNext Type = 254
	typeUp        Type = 255
)

// String names the type.
func (t Type) String() string {
	switch t {
	case TypeNull:
		return "null"
	case TypeBool:
		return "bool"
	case TypeNumber:
		return "number"
	case TypeString:
		return "string"
	case TypeNVList:
		return "nvlist"
	case TypeDescriptor:
		return "descriptor"
	case TypeBinary:
		return "binary"
	case TypeBoolArray:
		return "bool array"
	case TypeNumberArray:
		return "number array"
	case TypeStringArray:
		return "string array"
	case TypeNVListArray:
		return "nvlist array"
	case TypeDescArray:
		return "descriptor array"
	}
	return fmt.Sprintf("type %d", uint8(t))
}

const (
	headerMagic   = 0x6c
	headerVersion = 0
	flagBigEndian = 0x80
	// flagsKnown are the flags a packed header may carry: the public
	// IGNORE_CASE (0x01) and NO_UNIQUE (0x02), and BIG_ENDIAN.
	flagsKnown = 0x01 | 0x02 | flagBigEndian

	headerSize = 19 // struct nvlist_header, __packed
	pairSize   = 19 // struct nvpair_header, __packed

	// NameMax is NV_NAME_MAX: a name's size including the NUL.
	NameMax = 2048
	// MaxDepth bounds nesting when decoding.
	MaxDepth = 32
	// MaxPairs bounds the number of pairs (and list array elements)
	// when decoding.
	MaxPairs = 1 << 16
)

// ErrMalformed: a packed list is not well formed or exceeds a bound.
var ErrMalformed = errors.New("nvlist: malformed")

// ErrInvalid: a list cannot be packed (an empty or duplicate name, an
// empty binary or array, a NUL inside a string).
var ErrInvalid = errors.New("nvlist: invalid")

// Pair is one name and value.
type Pair struct {
	Name  string
	Type  Type
	value any
}

// Value returns the pair's value: nil, bool, uint64, string, *List,
// []byte, []bool, []uint64, []string or []*List.
func (p Pair) Value() any { return p.value }

// List is an ordered name/value list with unique names.
type List struct {
	pairs []Pair
	err   error
}

// New returns an empty list.
func New() *List { return &List{} }

// Pairs returns the pairs in order. The slice must not be modified.
func (l *List) Pairs() []Pair { return l.pairs }

// Len is the number of pairs.
func (l *List) Len() int { return len(l.pairs) }

func (l *List) add(name string, t Type, v any) *List {
	if l.err != nil {
		return l
	}
	switch {
	case name == "" || len(name)+1 > NameMax || strings.IndexByte(name, 0) >= 0:
		l.err = fmt.Errorf("%w: name %q", ErrInvalid, name)
	case l.find(name) >= 0:
		l.err = fmt.Errorf("%w: duplicate name %q", ErrInvalid, name)
	default:
		l.pairs = append(l.pairs, Pair{Name: name, Type: t, value: v})
	}
	return l
}

// AddNull adds a null pair.
func (l *List) AddNull(name string) *List { return l.add(name, TypeNull, nil) }

// AddBool adds a bool.
func (l *List) AddBool(name string, v bool) *List { return l.add(name, TypeBool, v) }

// AddNumber adds a number.
func (l *List) AddNumber(name string, v uint64) *List { return l.add(name, TypeNumber, v) }

// AddString adds a string; it must not contain NUL.
func (l *List) AddString(name, v string) *List {
	if strings.IndexByte(v, 0) >= 0 && l.err == nil {
		l.err = fmt.Errorf("%w: string %q contains NUL", ErrInvalid, name)
	}
	return l.add(name, TypeString, v)
}

// AddBinary adds a copy of v; it must not be empty.
func (l *List) AddBinary(name string, v []byte) *List {
	if len(v) == 0 && l.err == nil {
		l.err = fmt.Errorf("%w: empty binary %q", ErrInvalid, name)
	}
	return l.add(name, TypeBinary, append([]byte(nil), v...))
}

// AddList adds a nested list.
func (l *List) AddList(name string, v *List) *List {
	if v == nil && l.err == nil {
		l.err = fmt.Errorf("%w: nil list %q", ErrInvalid, name)
	}
	return l.add(name, TypeNVList, v)
}

// AddBoolArray adds a non-empty bool array.
func (l *List) AddBoolArray(name string, v []bool) *List {
	l.checkLen(name, len(v))
	return l.add(name, TypeBoolArray, append([]bool(nil), v...))
}

// AddNumberArray adds a non-empty number array.
func (l *List) AddNumberArray(name string, v []uint64) *List {
	l.checkLen(name, len(v))
	return l.add(name, TypeNumberArray, append([]uint64(nil), v...))
}

// AddStringArray adds a non-empty string array.
func (l *List) AddStringArray(name string, v []string) *List {
	l.checkLen(name, len(v))
	for _, s := range v {
		if strings.IndexByte(s, 0) >= 0 && l.err == nil {
			l.err = fmt.Errorf("%w: string in %q contains NUL", ErrInvalid, name)
		}
	}
	return l.add(name, TypeStringArray, append([]string(nil), v...))
}

// AddListArray adds a non-empty array of lists.
func (l *List) AddListArray(name string, v []*List) *List {
	l.checkLen(name, len(v))
	for _, e := range v {
		if e == nil && l.err == nil {
			l.err = fmt.Errorf("%w: nil list in %q", ErrInvalid, name)
		}
	}
	return l.add(name, TypeNVListArray, append([]*List(nil), v...))
}

func (l *List) checkLen(name string, n int) {
	if n == 0 && l.err == nil {
		l.err = fmt.Errorf("%w: empty array %q", ErrInvalid, name)
	}
}

// Err returns the first error an Add method recorded.
func (l *List) Err() error { return l.err }

func (l *List) find(name string) int {
	for i := range l.pairs {
		if l.pairs[i].Name == name {
			return i
		}
	}
	return -1
}

// Has reports whether a pair with the name exists, of any type.
func (l *List) Has(name string) bool { return l.find(name) >= 0 }

// TypeOf returns the type of the named pair, or 0.
func (l *List) TypeOf(name string) Type {
	if i := l.find(name); i >= 0 {
		return l.pairs[i].Type
	}
	return 0
}

func get[T any](l *List, name string, t Type) (T, bool) {
	var zero T
	i := l.find(name)
	if i < 0 || l.pairs[i].Type != t {
		return zero, false
	}
	return l.pairs[i].value.(T), true
}

// Bool returns the named bool; ok is false when absent or another type.
func (l *List) Bool(name string) (v, ok bool) { return get[bool](l, name, TypeBool) }

// Number returns the named number.
func (l *List) Number(name string) (uint64, bool) { return get[uint64](l, name, TypeNumber) }

// String returns the named string.
func (l *List) String(name string) (string, bool) { return get[string](l, name, TypeString) }

// Binary returns the named binary value. The slice must not be modified.
func (l *List) Binary(name string) ([]byte, bool) { return get[[]byte](l, name, TypeBinary) }

// List returns the named nested list.
func (l *List) List(name string) (*List, bool) { return get[*List](l, name, TypeNVList) }

// NumberArray returns the named number array.
func (l *List) NumberArray(name string) ([]uint64, bool) {
	return get[[]uint64](l, name, TypeNumberArray)
}

// StringArray returns the named string array.
func (l *List) StringArray(name string) ([]string, bool) {
	return get[[]string](l, name, TypeStringArray)
}

// BoolArray returns the named bool array.
func (l *List) BoolArray(name string) ([]bool, bool) { return get[[]bool](l, name, TypeBoolArray) }

// ListArray returns the named list array.
func (l *List) ListArray(name string) ([]*List, bool) {
	return get[[]*List](l, name, TypeNVListArray)
}

// size is nvl_datasize: the list's header and pairs, without the marker
// that closes it inside its parent.
func (l *List) size() int {
	n := headerSize
	for _, p := range l.pairs {
		n += pairSize + len(p.Name) + 1 + p.dataSize()
		switch v := p.value.(type) {
		case *List:
			n += v.size() + pairSize + 1 // the list, then NVLIST_UP
		case []*List:
			for _, e := range v {
				n += e.size() + pairSize + 1 // each element, then NVLIST_ARRAY_NEXT
			}
		}
	}
	return n
}

// dataSize is the pair header's datasize. For a nested list it is the
// list's size (its bytes follow as a list, not as data); for a list
// array it is 0.
func (p Pair) dataSize() int {
	switch v := p.value.(type) {
	case bool:
		return 1
	case uint64:
		return 8
	case string:
		return len(v) + 1
	case []byte:
		return len(v)
	case []bool:
		return len(v)
	case []uint64:
		return 8 * len(v)
	case []string:
		n := 0
		for _, s := range v {
			n += len(s) + 1
		}
		return n
	}
	return 0
}

func (l *List) check(depth int) error {
	if depth > MaxDepth {
		return fmt.Errorf("%w: nested deeper than %d", ErrInvalid, MaxDepth)
	}
	if l.err != nil {
		return l.err
	}
	for _, p := range l.pairs {
		switch v := p.value.(type) {
		case *List:
			if err := v.check(depth + 1); err != nil {
				return err
			}
		case []*List:
			for _, e := range v {
				if err := e.check(depth + 1); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// Marshal packs the list in little-endian order, as nvlist_pack does on
// amd64 and arm64.
func (l *List) Marshal() ([]byte, error) {
	if err := l.check(0); err != nil {
		return nil, err
	}
	w := writer{buf: make([]byte, l.size())}
	w.list(l)
	if w.off != len(w.buf) {
		return nil, fmt.Errorf("nvlist: internal size mismatch %d != %d", w.off, len(w.buf))
	}
	return w.buf, nil
}

type writer struct {
	buf []byte
	off int
}

var le = binary.LittleEndian

func (w *writer) header() {
	b := w.buf[w.off:]
	b[0], b[1], b[2] = headerMagic, headerVersion, 0
	le.PutUint64(b[3:], 0)
	le.PutUint64(b[11:], uint64(len(b)-headerSize))
	w.off += headerSize
}

func (w *writer) pair(t Type, name string, datasize, nitems int) {
	b := w.buf[w.off:]
	b[0] = byte(t)
	le.PutUint16(b[1:], uint16(len(name)+1))
	le.PutUint64(b[3:], uint64(datasize))
	le.PutUint64(b[11:], uint64(nitems))
	copy(b[pairSize:], name)
	b[pairSize+len(name)] = 0
	w.off += pairSize + len(name) + 1
}

func (w *writer) bytes(p []byte) { w.off += copy(w.buf[w.off:], p) }

func (w *writer) cstring(s string) {
	w.off += copy(w.buf[w.off:], s)
	w.buf[w.off] = 0
	w.off++
}

func (w *writer) list(l *List) {
	w.header()
	for _, p := range l.pairs {
		switch v := p.value.(type) {
		case nil:
			w.pair(p.Type, p.Name, 0, 0)
		case bool:
			w.pair(p.Type, p.Name, 1, 0)
			if v {
				w.buf[w.off] = 1
			}
			w.off++
		case uint64:
			w.pair(p.Type, p.Name, 8, 0)
			le.PutUint64(w.buf[w.off:], v)
			w.off += 8
		case string:
			w.pair(p.Type, p.Name, len(v)+1, 0)
			w.cstring(v)
		case []byte:
			w.pair(p.Type, p.Name, len(v), 0)
			w.bytes(v)
		case *List:
			w.pair(p.Type, p.Name, v.size(), 0)
			w.list(v)
			w.pair(typeUp, "", 0, 0)
		case []bool:
			w.pair(p.Type, p.Name, len(v), len(v))
			for _, b := range v {
				if b {
					w.buf[w.off] = 1
				}
				w.off++
			}
		case []uint64:
			w.pair(p.Type, p.Name, 8*len(v), len(v))
			for _, n := range v {
				le.PutUint64(w.buf[w.off:], n)
				w.off += 8
			}
		case []string:
			w.pair(p.Type, p.Name, p.dataSize(), len(v))
			for _, s := range v {
				w.cstring(s)
			}
		case []*List:
			w.pair(p.Type, p.Name, 0, len(v))
			for _, e := range v {
				w.list(e)
				w.pair(typeArrayNext, "", 0, 0)
			}
		}
	}
}

// Unmarshal decodes a packed list. It accepts what nvlist_unpack(9)
// with flags 0 accepts, minus descriptors, and is stricter where libnv
// is lenient: every nested list must be closed, a marker carries no
// data, and every header uses the same byte order.
func Unmarshal(b []byte) (*List, error) {
	r := reader{buf: b}
	l, err := r.decode()
	if err != nil {
		return nil, fmt.Errorf("%w: at offset %d: %v", ErrMalformed, r.off, err)
	}
	return l, nil
}

type reader struct {
	buf   []byte
	off   int
	be    bool
	order binary.ByteOrder
	pairs int
}

type frame struct {
	list *List
	arr  []*List // set while decoding a list array's elements
	idx  int
}

func (r *reader) left() int { return len(r.buf) - r.off }

func (r *reader) header(first bool) error {
	if r.left() < headerSize {
		return errors.New("short list header")
	}
	b := r.buf[r.off:]
	if b[0] != headerMagic {
		return fmt.Errorf("bad magic %#x", b[0])
	}
	// libnv ignores the version byte; so does this decoder.
	flags := b[2]
	if flags&^flagsKnown != 0 {
		return fmt.Errorf("unknown flags %#x", flags)
	}
	if flags&^flagBigEndian != 0 {
		// nvlist_unpack(..., 0) refuses IGNORE_CASE and NO_UNIQUE.
		return fmt.Errorf("unsupported flags %#x", flags)
	}
	be := flags&flagBigEndian != 0
	if first {
		r.be = be
		r.order = binary.ByteOrder(binary.LittleEndian)
		if be {
			r.order = binary.BigEndian
		}
	} else if be != r.be {
		return errors.New("mixed byte order")
	}
	if d := r.order.Uint64(b[3:]); d != 0 {
		return fmt.Errorf("%d descriptors", d)
	}
	if size := r.order.Uint64(b[11:]); size != uint64(r.left()-headerSize) {
		return fmt.Errorf("list size %d, %d bytes follow", size, r.left()-headerSize)
	}
	r.off += headerSize
	return nil
}

func (r *reader) decode() (*List, error) {
	root := New()
	if err := r.header(true); err != nil {
		return nil, err
	}
	stack := []frame{{list: root}}
	for r.left() > 0 {
		cur := &stack[len(stack)-1]
		if r.left() < pairSize {
			return nil, errors.New("short pair header")
		}
		h := r.buf[r.off:]
		t := Type(h[0])
		namesize := int(r.order.Uint16(h[1:]))
		datasize64 := r.order.Uint64(h[3:])
		nitems64 := r.order.Uint64(h[11:])
		r.off += pairSize
		if namesize < 1 || namesize > NameMax || namesize > r.left() {
			return nil, fmt.Errorf("bad name size %d", namesize)
		}
		nb := r.buf[r.off : r.off+namesize]
		if i := indexNUL(nb); i != namesize-1 {
			return nil, errors.New("name is not NUL-terminated at its size")
		}
		name := string(nb[:namesize-1])
		r.off += namesize
		if datasize64 > uint64(r.left()) {
			return nil, fmt.Errorf("data size %d exceeds the %d bytes left", datasize64, r.left())
		}
		datasize := int(datasize64)
		if nitems64 > MaxPairs {
			return nil, fmt.Errorf("%d items", nitems64)
		}
		nitems := int(nitems64)
		r.pairs++
		if r.pairs > MaxPairs {
			return nil, errors.New("too many pairs")
		}

		switch t {
		case typeUp, typeArrayNext:
			if name != "" || datasize != 0 || nitems != 0 {
				return nil, errors.New("marker with name or data")
			}
			if len(stack) == 1 {
				return nil, errors.New("marker in the top-level list")
			}
			inArray := cur.arr != nil
			if t == typeUp {
				if inArray {
					return nil, errors.New("NVLIST_UP inside a list array")
				}
				stack = stack[:len(stack)-1]
				continue
			}
			if !inArray {
				return nil, errors.New("NVLIST_ARRAY_NEXT outside a list array")
			}
			if cur.idx+1 < len(cur.arr) {
				if err := r.header(false); err != nil {
					return nil, err
				}
				cur.idx++
				cur.list = cur.arr[cur.idx]
				continue
			}
			stack = stack[:len(stack)-1]
			continue
		}

		if cur.list.Has(name) {
			return nil, fmt.Errorf("duplicate name %q", name)
		}
		if name == "" {
			return nil, errors.New("empty name")
		}
		var v any
		data := r.buf[r.off : r.off+datasize]
		switch t {
		case TypeNull:
			if datasize != 0 {
				return nil, errors.New("null with data")
			}
		case TypeBool:
			if datasize != 1 || data[0] > 1 {
				return nil, errors.New("bad bool")
			}
			v = data[0] == 1
		case TypeNumber:
			if datasize != 8 {
				return nil, errors.New("bad number size")
			}
			v = r.order.Uint64(data)
		case TypeString:
			if datasize == 0 || indexNUL(data) != datasize-1 {
				return nil, errors.New("bad string")
			}
			v = string(data[:datasize-1])
		case TypeBinary:
			if datasize == 0 {
				return nil, errors.New("empty binary")
			}
			v = append([]byte(nil), data...)
		case TypeBoolArray:
			if nitems == 0 || datasize != nitems {
				return nil, errors.New("bad bool array")
			}
			a := make([]bool, nitems)
			for i := range a {
				a[i] = data[i] != 0 // libnv keeps any byte
			}
			v = a
		case TypeNumberArray:
			if nitems == 0 || uint64(datasize) != 8*nitems64 {
				return nil, errors.New("bad number array")
			}
			a := make([]uint64, nitems)
			for i := range a {
				a[i] = r.order.Uint64(data[8*i:])
			}
			v = a
		case TypeStringArray:
			if nitems == 0 || datasize == 0 {
				return nil, errors.New("bad string array")
			}
			a := make([]string, 0, nitems)
			rest := data
			for range nitems {
				i := indexNUL(rest)
				if i < 0 {
					return nil, errors.New("bad string array")
				}
				a = append(a, string(rest[:i]))
				rest = rest[i+1:]
			}
			if len(rest) != 0 {
				return nil, errors.New("string array with trailing data")
			}
			v = a
		case TypeNVList:
			if datasize == 0 {
				return nil, errors.New("empty nested list")
			}
			if len(stack) > MaxDepth {
				return nil, errors.New("nested too deep")
			}
			child := New()
			cur.list.pairs = append(cur.list.pairs, Pair{Name: name, Type: t, value: child})
			if err := r.header(false); err != nil {
				return nil, err
			}
			stack = append(stack, frame{list: child})
			continue
		case TypeNVListArray:
			if nitems == 0 || nitems64 > math.MaxInt/pairSize || nitems*pairSize > r.left() {
				return nil, errors.New("bad list array")
			}
			if len(stack) > MaxDepth {
				return nil, errors.New("nested too deep")
			}
			r.pairs += nitems
			if r.pairs > MaxPairs {
				return nil, errors.New("too many pairs")
			}
			arr := make([]*List, nitems)
			for i := range arr {
				arr[i] = New()
			}
			cur.list.pairs = append(cur.list.pairs, Pair{Name: name, Type: t, value: arr})
			// The elements follow as lists: datasize is not skipped.
			if err := r.header(false); err != nil {
				return nil, err
			}
			stack = append(stack, frame{list: arr[0], arr: arr})
			continue
		case TypeDescriptor, TypeDescArray:
			return nil, errors.New("descriptors are not supported")
		default:
			return nil, fmt.Errorf("unknown pair type %d", uint8(t))
		}
		r.off += datasize
		cur.list.pairs = append(cur.list.pairs, Pair{Name: name, Type: t, value: v})
	}
	if len(stack) != 1 {
		return nil, errors.New("unterminated nested list")
	}
	return root, nil
}

func indexNUL(b []byte) int {
	for i, c := range b {
		if c == 0 {
			return i
		}
	}
	return -1
}

// Equal reports whether two lists have the same pairs in the same order.
func Equal(a, b *List) bool {
	if len(a.pairs) != len(b.pairs) {
		return false
	}
	for i := range a.pairs {
		p, q := a.pairs[i], b.pairs[i]
		if p.Name != q.Name || p.Type != q.Type || !equalValue(p.value, q.value) {
			return false
		}
	}
	return true
}

func equalValue(x, y any) bool {
	switch a := x.(type) {
	case nil:
		return y == nil
	case bool, uint64, string:
		return x == y
	case []byte:
		b, ok := y.([]byte)
		return ok && string(a) == string(b)
	case *List:
		b, ok := y.(*List)
		return ok && Equal(a, b)
	case []bool:
		b, ok := y.([]bool)
		return ok && slicesEqual(a, b)
	case []uint64:
		b, ok := y.([]uint64)
		return ok && slicesEqual(a, b)
	case []string:
		b, ok := y.([]string)
		return ok && slicesEqual(a, b)
	case []*List:
		b, ok := y.([]*List)
		if !ok || len(a) != len(b) {
			return false
		}
		for i := range a {
			if !Equal(a[i], b[i]) {
				return false
			}
		}
		return true
	}
	return false
}

func slicesEqual[T comparable](a, b []T) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
