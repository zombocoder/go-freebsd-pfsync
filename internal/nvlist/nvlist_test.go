package nvlist

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"testing"
)

func sample() *List {
	inner := New().AddNumber("af", 2).AddBinary("address", []byte{16, 2, 0, 0, 10, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0})
	deeper := New().AddList("deeper", New().AddString("s", "x"))
	return New().
		AddNull("null").
		AddBool("t", true).
		AddBool("f", false).
		AddNumber("n", 0x0102030405060708).
		AddString("syncdev", "epair0a").
		AddString("empty", "").
		AddList("syncpeer", inner).
		AddList("nest", deeper).
		AddList("nothing", New()).
		AddBinary("bin", []byte{0, 1, 2}).
		AddBoolArray("ba", []bool{true, false, true}).
		AddNumberArray("na", []uint64{1, 2, 3}).
		AddStringArray("sa", []string{"a", "", "bc"}).
		AddListArray("la", []*List{New().AddNumber("i", 1), New(), New().AddList("x", New().AddNumber("y", 2))})
}

func TestRoundTrip(t *testing.T) {
	l := sample()
	b, err := l.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := Unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if !Equal(l, got) {
		t.Fatal("round trip changed the list")
	}
	b2, err := got.Marshal()
	if err != nil || !bytes.Equal(b, b2) {
		t.Fatalf("re-marshal differs: %v", err)
	}
	if v, ok := got.Number("n"); !ok || v != 0x0102030405060708 {
		t.Errorf("Number = %x %v", v, ok)
	}
	if _, ok := got.Number("syncdev"); ok {
		t.Error("Number of a string pair reported ok")
	}
	p, ok := got.List("syncpeer")
	if !ok {
		t.Fatal("no syncpeer")
	}
	if af, _ := p.Number("af"); af != 2 {
		t.Errorf("af = %d", af)
	}
	la, _ := got.ListArray("la")
	if len(la) != 3 || la[1].Len() != 0 {
		t.Fatalf("list array = %v", la)
	}
	x, _ := la[2].List("x")
	if y, _ := x.Number("y"); y != 2 {
		t.Error("nested in array lost")
	}
}

// TestGolden: the exact bytes nvlist_pack writes on amd64 for
// {"maxupdates": 128, "syncpeer": {"af": 2}}, worked out from
// sys/contrib/libnv (nvlist_xpack, nvlist_update_size).
func TestGolden(t *testing.T) {
	l := New().AddNumber("maxupdates", 128).AddList("syncpeer", New().AddNumber("af", 2))
	b, err := l.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	var w bytes.Buffer
	hdr := func(size int) {
		w.Write([]byte{0x6c, 0, 0})
		binary.Write(&w, binary.LittleEndian, uint64(0))
		binary.Write(&w, binary.LittleEndian, uint64(size))
	}
	pair := func(t Type, name string, ds, n uint64) {
		w.WriteByte(byte(t))
		binary.Write(&w, binary.LittleEndian, uint16(len(name)+1))
		binary.Write(&w, binary.LittleEndian, ds)
		binary.Write(&w, binary.LittleEndian, n)
		w.WriteString(name)
		w.WriteByte(0)
	}
	// Child size: header 19 + pair 19 + "af\0" 3 + 8 = 49.
	total := 19 + (19 + 11 + 8) + (19 + 9 + 49 + 20)
	hdr(total - 19)
	pair(TypeNumber, "maxupdates", 8, 0)
	binary.Write(&w, binary.LittleEndian, uint64(128))
	pair(TypeNVList, "syncpeer", 49, 0)
	hdr(total - w.Len() - 19)
	pair(TypeNumber, "af", 8, 0)
	binary.Write(&w, binary.LittleEndian, uint64(2))
	pair(typeUp, "", 0, 0)
	if !bytes.Equal(b, w.Bytes()) {
		t.Fatalf("got\n%s\nwant\n%s", hex.Dump(b), hex.Dump(w.Bytes()))
	}
}

// toBigEndian rewrites a little-endian packing as a big-endian host's
// nvlist_pack would write it. It handles the types TestBigEndian uses
// (no list arrays).
func toBigEndian(t *testing.T, b []byte) []byte {
	t.Helper()
	out := append([]byte(nil), b...)
	off := 0
	swap := func(n int) {
		for i, j := off, off+n-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
		off += n
	}
	hdr := func() {
		out[off+2] |= flagBigEndian
		off += 3
		swap(8)
		swap(8)
	}
	hdr()
	for off < len(out) {
		typ := Type(out[off])
		off++
		nsz := int(binary.LittleEndian.Uint16(out[off:]))
		swap(2)
		ds := int(binary.LittleEndian.Uint64(out[off:]))
		swap(8)
		ni := int(binary.LittleEndian.Uint64(out[off:]))
		swap(8)
		off += nsz
		switch typ {
		case TypeNumber:
			swap(8)
		case TypeNumberArray:
			for range ni {
				swap(8)
			}
		case TypeNVList:
			hdr()
		case TypeNVListArray:
			t.Fatal("list arrays not handled")
		default:
			off += ds
		}
	}
	return out
}

func TestBigEndian(t *testing.T) {
	l := New().AddNumber("n", 7).AddList("c", New().AddNumberArray("a", []uint64{1, 2})).AddString("s", "v")
	b, _ := l.Marshal()
	got, err := Unmarshal(toBigEndian(t, b))
	if err != nil {
		t.Fatal(err)
	}
	if !Equal(l, got) {
		t.Fatal("big-endian decode differs")
	}
}

func TestAddErrors(t *testing.T) {
	cases := map[string]*List{
		"empty name":   New().AddNumber("", 1),
		"duplicate":    New().AddNumber("a", 1).AddString("a", "x"),
		"nul in name":  New().AddNumber("a\x00b", 1),
		"nul in value": New().AddString("a", "x\x00"),
		"empty binary": New().AddBinary("b", nil),
		"empty array":  New().AddNumberArray("a", nil),
		"nil list":     New().AddList("l", nil),
		"long name":    New().AddNumber(string(bytes.Repeat([]byte("a"), NameMax)), 1),
		"bad child":    New().AddList("c", New().AddBinary("b", nil)),
	}
	for name, l := range cases {
		if _, err := l.Marshal(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	deep := New()
	cur := deep
	for range MaxDepth + 2 {
		n := New()
		cur.AddList("d", n)
		cur = n
	}
	if _, err := deep.Marshal(); !errors.Is(err, ErrInvalid) {
		t.Errorf("deep: err = %v", err)
	}
}

func mutate(b []byte, off int, v ...byte) []byte {
	out := append([]byte(nil), b...)
	copy(out[off:], v)
	return out
}

func TestMalformed(t *testing.T) {
	good, _ := New().AddNumber("n", 1).AddList("c", New().AddString("s", "v")).Marshal()
	p0 := headerSize // first pair header
	cases := map[string][]byte{
		"empty":           nil,
		"short header":    good[:10],
		"bad magic":       mutate(good, 0, 0x6d),
		"unknown flags":   mutate(good, 2, 0x40),
		"no-unique flag":  mutate(good, 2, 0x02),
		"descriptors":     mutate(good, 3, 1),
		"size mismatch":   mutate(good, 11, 0xff),
		"truncated":       good[:len(good)-1],
		"bad type":        mutate(good, p0, 0x00),
		"type 13":         mutate(good, p0, 13),
		"descriptor":      mutate(good, p0, byte(TypeDescriptor)),
		"zero name size":  mutate(good, p0+1, 0, 0),
		"huge name size":  mutate(good, p0+1, 0xff, 0xff),
		"unterminated nm": mutate(good, p0+1, 1, 0),
		"number size":     mutate(good, p0+3, 4),
		"huge data":       mutate(good, p0+3, 0, 0, 0, 0, 0, 0, 0, 0x80),
		"trailing":        append(append([]byte(nil), good...), 0),
		"up at top":       mustPack(t, New().AddNumber("n", 1))[:headerSize],
	}
	// An NVLIST_UP in the top-level list.
	up := mustPack(t, New().AddNull("x"))
	up[p0] = byte(typeUp)
	up[p0+pairSize] = 0 // name "x" -> ""; namesize stays 2, so the name is short
	cases["up marker at top"] = up
	// Unclosed nested list: drop the trailing NVLIST_UP and fix sizes.
	cases["unclosed"] = func() []byte {
		b := mustPack(t, New().AddList("c", New().AddNumber("n", 1)))
		b = b[:len(b)-(pairSize+1)]
		binary.LittleEndian.PutUint64(b[11:], uint64(len(b)-headerSize))
		ch := headerSize + pairSize + 2
		binary.LittleEndian.PutUint64(b[ch+11:], uint64(len(b)-ch-headerSize))
		return b
	}()
	// Duplicate names.
	cases["duplicate"] = func() []byte {
		b := mustPack(t, New().AddNumber("a", 1).AddNumber("b", 2))
		i := bytes.Index(b, []byte("b\x00"))
		b[i] = 'a'
		return b
	}()
	cases["bool 2"] = func() []byte {
		b := mustPack(t, New().AddBool("b", true))
		b[len(b)-1] = 2
		return b
	}()
	cases["string nul inside"] = func() []byte {
		b := mustPack(t, New().AddString("s", "ab"))
		b[len(b)-3] = 0
		return b
	}()
	for name, b := range cases {
		if l, err := Unmarshal(b); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: got %v, %v", name, l, err)
		}
	}
	if _, err := Unmarshal(good); err != nil {
		t.Fatalf("good: %v", err)
	}
}

func TestLimits(t *testing.T) {
	// Deep nesting is refused when decoding as well.
	var w bytes.Buffer
	depth := MaxDepth + 3
	// Build by hand: header, then depth nested pairs, then depth UPs.
	size := headerSize + depth*(pairSize+2+headerSize) + depth*(pairSize+1)
	put := func(v any) { binary.Write(&w, binary.LittleEndian, v) }
	hdr := func() {
		w.Write([]byte{0x6c, 0, 0})
		put(uint64(0))
		put(uint64(size - w.Len() - 8))
	}
	hdr()
	for range depth {
		w.WriteByte(byte(TypeNVList))
		put(uint16(2))
		put(uint64(headerSize))
		put(uint64(0))
		w.WriteString("d\x00")
		hdr()
	}
	for range depth {
		w.WriteByte(byte(typeUp))
		put(uint16(1))
		put(uint64(0))
		put(uint64(0))
		w.WriteByte(0)
	}
	if w.Len() != size {
		t.Fatalf("built %d, want %d", w.Len(), size)
	}
	if _, err := Unmarshal(w.Bytes()); !errors.Is(err, ErrMalformed) {
		t.Fatalf("deep: err = %v", err)
	}
}

func mustPack(t *testing.T, l *List) []byte {
	t.Helper()
	b, err := l.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func FuzzUnmarshal(f *testing.F) {
	f.Add(mustPack(&testing.T{}, sample()))
	f.Add(mustPack(&testing.T{}, New()))
	f.Add(mustPack(&testing.T{}, New().AddNumber("maxupdates", 128).AddNumber("flags", 1).AddNumber("version", 1500).AddString("syncdev", "em0")))
	f.Fuzz(func(t *testing.T, b []byte) {
		l, err := Unmarshal(b)
		if err != nil {
			if !errors.Is(err, ErrMalformed) {
				t.Fatalf("error does not wrap ErrMalformed: %v", err)
			}
			return
		}
		out, err := l.Marshal()
		if err != nil {
			t.Fatalf("decoded list does not marshal: %v", err)
		}
		again, err := Unmarshal(out)
		if err != nil || !Equal(l, again) {
			t.Fatalf("re-decode: %v", err)
		}
	})
}
