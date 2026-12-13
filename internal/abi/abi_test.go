package abi

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"testing"

	"github.com/zombocoder/go-freebsd-pfsync/internal/nvlist"
)

// kernelGet builds the list pfsyncioctl(SIOCGETPFSYNCNV) returns.
func kernelGet(syncdev string, peer []byte, af uint64) *nvlist.List {
	l := nvlist.New()
	if syncdev != "" {
		l.AddString(KeySyncDev, syncdev)
	}
	l.AddNumber(KeyMaxUpdates, 128).AddNumber(KeyFlags, FlagOK|FlagDefer).AddNumber(KeyVersion, 1500)
	if peer != nil {
		l.AddList(KeySyncPeer, nvlist.New().AddNumber(KeyAF, af).AddBinary(KeyAddress, peer))
	}
	return l
}

func sin(a [4]byte) []byte {
	b := make([]byte, SizeofSin)
	b[0], b[1] = SizeofSin, AFInet
	copy(b[4:], a[:])
	return b
}

func TestDecode(t *testing.T) {
	c, err := Decode(kernelGet("epair0a", sin([4]byte{10, 0, 0, 2}), AFInet))
	if err != nil {
		t.Fatal(err)
	}
	want := Config{SyncDev: "epair0a", Peer: Peer{Addr: netip.MustParseAddr("10.0.0.2")}, MaxUpdates: 128, Flags: FlagOK | FlagDefer, Version: 1500}
	if c != want {
		t.Fatalf("got %+v\nwant %+v", c, want)
	}
	// A new interface: no syncdev, no peer.
	c, err = Decode(kernelGet("", nil, 0))
	if err != nil || c.SyncDev != "" || c.Peer.Addr.IsValid() {
		t.Fatalf("new interface: %+v %v", c, err)
	}
}

func TestDecodeMalformed(t *testing.T) {
	cases := map[string]*nvlist.List{
		"no maxupdates": nvlist.New().AddNumber(KeyFlags, 0).AddNumber(KeyVersion, 1400),
		"no flags":      nvlist.New().AddNumber(KeyMaxUpdates, 1).AddNumber(KeyVersion, 1400),
		"no version":    nvlist.New().AddNumber(KeyMaxUpdates, 1).AddNumber(KeyFlags, 0),
		"maxupd 256":    nvlist.New().AddNumber(KeyMaxUpdates, 256).AddNumber(KeyFlags, 0).AddNumber(KeyVersion, 1400),
		"syncdev type":  kernelGet("", nil, 0).AddNumber(KeySyncDev, 1),
		"long syncdev":  kernelGet("abcdefghijklmnop", nil, 0),
		"peer type":     kernelGet("", nil, 0).AddNumber(KeySyncPeer, 1),
		"peer no af":    kernelGet("", nil, 0).AddList(KeySyncPeer, nvlist.New().AddBinary(KeyAddress, sin([4]byte{1, 2, 3, 4}))),
		"peer no addr":  kernelGet("", nil, 0).AddList(KeySyncPeer, nvlist.New().AddNumber(KeyAF, AFInet)),
		"peer af 7":     kernelGet("", sin([4]byte{1, 2, 3, 4}), 7),
		"short sin":     kernelGet("", sin([4]byte{1, 2, 3, 4})[:8], AFInet),
		"sin6 as inet":  kernelGet("", make([]byte, SizeofSin6), AFInet6),
	}
	for name, l := range cases {
		if _, err := Decode(l); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestEncode(t *testing.T) {
	// Every field is always sent; flags carry only DEFER.
	l, err := Encode(Config{MaxUpdates: 0, Flags: FlagOK, Version: 0})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{KeySyncDev, KeyMaxUpdates, KeyFlags, KeyVersion} {
		if !l.Has(k) {
			t.Errorf("%s not sent", k)
		}
	}
	if f, _ := l.Number(KeyFlags); f != 0 {
		t.Errorf("flags = %#x: PFSYNCF_OK must not be written", f)
	}
	if l.Has(KeySyncPeer) {
		t.Error("peer sent without an address")
	}
	if _, err := Encode(Config{SyncDev: "abcdefghijklmnop"}); err == nil {
		t.Error("long syncdev accepted")
	}
}

func TestPeerRoundTrip(t *testing.T) {
	cases := []struct {
		in, sent Peer
	}{
		{Peer{Addr: netip.MustParseAddr("192.0.2.1")}, Peer{Addr: netip.MustParseAddr("192.0.2.1")}},
		{Peer{Addr: netip.MustParseAddr("::ffff:192.0.2.1")}, Peer{Addr: netip.MustParseAddr("192.0.2.1")}},
		{Peer{Addr: GroupInet}, Peer{Addr: netip.IPv4Unspecified()}},
		{Peer{Addr: netip.MustParseAddr("2001:db8::1")}, Peer{Addr: netip.MustParseAddr("2001:db8::1")}},
		{Peer{Addr: netip.MustParseAddr("fe80::1"), ScopeID: 3}, Peer{Addr: netip.MustParseAddr("fe80::1"), ScopeID: 3}},
		{Peer{Addr: GroupInet6, ScopeID: 3}, Peer{Addr: netip.IPv6Unspecified()}},
	}
	for _, tc := range cases {
		l, err := Encode(Config{SyncDev: "em1", Peer: tc.in, MaxUpdates: 1, Version: 1400})
		if err != nil {
			t.Fatal(err)
		}
		b, err := l.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		back, err := nvlist.Unmarshal(b)
		if err != nil {
			t.Fatal(err)
		}
		// Decode the sent list as if the kernel had echoed it (GET adds
		// nothing the encoder does not send, apart from FlagOK).
		c, err := Decode(back)
		if err != nil {
			t.Fatal(err)
		}
		if c.Peer != tc.sent {
			t.Errorf("%v: sent %+v, want %+v", tc.in, c.Peer, tc.sent)
		}
	}
	if _, err := Encode(Config{Peer: Peer{Addr: netip.MustParseAddr("1.2.3.4").WithZone("x")}}); err != nil {
		t.Errorf("v4 with zone: %v", err) // a zone on v4 is ignored by Unmap/AsSlice
	}
}

func TestSupportedVersions(t *testing.T) {
	if v, d := SupportedVersions(1501000); len(v) != 3 || d != Version1500 {
		t.Errorf("15.1: %v %d", v, d)
	}
	if v, d := SupportedVersions(1405000); len(v) != 2 || d != Version1400 {
		t.Errorf("14.5: %v %d", v, d)
	}
	if v, _ := SupportedVersions(1305000); v != nil {
		t.Errorf("13.5: %v", v)
	}
}

func FuzzDecode(f *testing.F) {
	for _, l := range []*nvlist.List{
		kernelGet("epair0a", sin([4]byte{10, 0, 0, 2}), AFInet),
		kernelGet("", nil, 0),
		kernelGet("em0", make([]byte, SizeofSin6), AFInet6),
	} {
		b, _ := l.Marshal()
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		l, err := nvlist.Unmarshal(b)
		if err != nil {
			return
		}
		c, err := Decode(l)
		if err != nil {
			if !errors.Is(err, ErrMalformed) {
				t.Fatalf("unwrapped error %v", err)
			}
			return
		}
		if _, err := Encode(c); err != nil && c.Peer.Addr.IsValid() {
			t.Fatalf("decoded config does not encode: %v", err)
		}
	})
}

func TestDecodeStats(t *testing.T) {
	for _, acts := range []int{15, 17, 18} {
		n := len(StatNames) + 2*acts
		b := make([]byte, 8*n)
		for i := range n {
			binary.NativeEndian.PutUint64(b[8*i:], uint64(i+1))
		}
		s, err := DecodeStats(b)
		if err != nil || s.Actions != acts || len(s.Counters) != n {
			t.Fatalf("%d actions: %+v %v", acts, s, err)
		}
		if c := s.Counters[0]; c.Name != "ipackets" || c.Value != 1 {
			t.Errorf("first: %+v", c)
		}
		if c := s.Counters[len(StatNames)+10]; c.Name != "in.bus" || c.Value != uint64(len(StatNames)+11) {
			t.Errorf("in.bus: %+v", c)
		}
		if c := s.Counters[n-1]; c.Value != uint64(n) || (acts == 17 && c.Name != "out.upd_1500") || (acts == 18 && c.Name != "out.act17") {
			t.Errorf("last: %+v", c)
		}
	}
	for _, size := range []int{0, 7, 8 * 16, 8 * 17, 8 * (16 + 2*65)} {
		if _, err := DecodeStats(make([]byte, size)); !errors.Is(err, ErrMalformed) {
			t.Errorf("%d bytes: %v", size, err)
		}
	}
}

func TestDecodePFStatus(t *testing.T) {
	s, err := DecodePFStatus(nvlist.New().AddBool("running", true).AddNumber("states", 7).AddNumber("hostid", 9))
	if err != nil || !s.Running || s.States != 7 || s.HostID != 9 {
		t.Fatalf("%+v %v", s, err)
	}
	sum := []byte("0123456789abcdef")
	if s, err := DecodePFStatus(nvlist.New().AddBool("running", false).AddNumber("states", 0).AddBinary("chksum", sum)); err != nil || string(s.Checksum) != string(sum) {
		t.Errorf("checksum: %+v %v", s, err)
	}
	if _, err := DecodePFStatus(nvlist.New().AddBool("running", false).AddNumber("states", 0).AddBinary("chksum", sum[:3])); !errors.Is(err, ErrMalformed) {
		t.Errorf("short checksum: %v", err)
	}
	if _, err := DecodePFStatus(nvlist.New().AddNumber("running", 1).AddNumber("states", 1)); !errors.Is(err, ErrMalformed) {
		t.Error(err)
	}
}
