//go:build freebsd

package pfsync

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"github.com/zombocoder/go-freebsd-pfsync/internal/abi"
	"github.com/zombocoder/go-freebsd-pfsync/internal/native"
	"github.com/zombocoder/go-freebsd-pfsync/internal/nvlist"
)

// runProbe builds and runs tests/abi/probe.c against the installed
// headers and libnv.
func runProbe(t *testing.T) (map[string]uint64, map[string][]byte) {
	t.Helper()
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("no C compiler: the ABI probe needs cc")
	}
	bin := filepath.Join(t.TempDir(), "probe")
	if out, err := exec.Command(cc, "-o", bin, "tests/abi/probe.c", "-lnv").CombinedOutput(); err != nil {
		t.Fatalf("cc: %v\n%s", err, out)
	}
	out, err := exec.Command(bin).Output()
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	nums, packs := map[string]uint64{}, map[string][]byte{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), " ")
		if name, ok := strings.CutPrefix(k, "nv."); ok {
			b, err := hex.DecodeString(v)
			if err != nil {
				t.Fatal(err)
			}
			packs[name] = b
			continue
		}
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		nums[k] = n
	}
	return nums, packs
}

// TestABIProbe compares every size, offset and constant the Go code
// hard-codes with the C headers, and the nvlist codec with libnv.
func TestABIProbe(t *testing.T) {
	nums, packs := runProbe(t)
	var nv struct {
		Name      [16]byte
		BufLength uint32
		Length    uint32
		Buffer    unsafe.Pointer
	}
	want := map[string]uint64{
		"sizeof.ifreq":                   32,
		"offsetof.ifr_cap_nv.buf_length": uint64(unsafe.Offsetof(nv.BufLength)),
		"offsetof.ifr_cap_nv.length":     uint64(unsafe.Offsetof(nv.Length)),
		"offsetof.ifr_cap_nv.buffer":     uint64(unsafe.Offsetof(nv.Buffer)),
		"offsetof.ifr_flags":             16,
		"offsetof.ifr_flagshigh":         18,
		"sizeof.sockaddr_in":             abi.SizeofSin,
		"sizeof.sockaddr_in6":            abi.SizeofSin6,
		"offsetof.sin_addr":              4,
		"offsetof.sin6_addr":             8,
		"offsetof.sin6_scope_id":         24,
		"AF_INET":                        abi.AFInet,
		"AF_INET6":                       abi.AFInet6,
		"IFNAMSIZ":                       abi.IFNAMSIZ,
		"IFF_UP":                         iffUp,
		"IFR_CAP_NV_MAXBUFSIZE":          abi.MaxNVBuffer,
		"SIOCSETPFSYNCNV":                native.SIOCSETPFSYNCNV,
		"SIOCGETPFSYNCNV":                native.SIOCGETPFSYNCNV,
		"SIOCGIFFLAGS":                   native.SIOCGIFFLAGS,
		"SIOCSIFFLAGS":                   native.SIOCSIFFLAGS,
		"DIOCGETSTATUSNV":                native.DIOCGETSTATUSNV,
		"sizeof.pfioc_nv":                24,
		"PFSYNCF_OK":                     abi.FlagOK,
		"PFSYNCF_DEFER":                  abi.FlagDefer,
		"INADDR_PFSYNC_GROUP":            0xe00000f0,
		"PFSYNC_MSG_VERSION_DEFAULT":     0, // checked below against the release
		"PFSYNC_ACT_MAX":                 0, // recorded only
		"sizeof.pfsyncstats":             0, // recorded only
	}
	for k, w := range want {
		got, ok := nums[k]
		if !ok {
			t.Errorf("probe did not print %s", k)
			continue
		}
		if w != 0 && got != w {
			t.Errorf("%s = %d, Go has %d", k, got, w)
		}
	}
	if want := 8 * (uint64(len(abi.StatNames)) + 2*nums["PFSYNC_ACT_MAX"]); nums["sizeof.pfsyncstats"] != want {
		t.Errorf("sizeof(struct pfsyncstats) = %d, the decoder expects %d", nums["sizeof.pfsyncstats"], want)
	}
	_, def := abi.SupportedVersions(osreldate(t))
	if nums["PFSYNC_MSG_VERSION_DEFAULT"] != uint64(def) {
		t.Errorf("PFSYNC_MSG_VERSION_DEFAULT = %d, Go has %d", nums["PFSYNC_MSG_VERSION_DEFAULT"], def)
	}

	// The configuration ifconfig writes: byte-identical.
	cfg, err := abi.Encode(abi.Config{SyncDev: "vlan100", MaxUpdates: 64, Flags: abi.FlagDefer, Version: 1400,
		Peer: abi.Peer{Addr: netip.MustParseAddr("172.16.100.2")}})
	if err != nil {
		t.Fatal(err)
	}
	// ifconfig adds the keys in a different order; compare decoded
	// values, and the bytes of the same order.
	cfgC, err := nvlist.Unmarshal(packs["config"])
	if err != nil {
		t.Fatalf("decode libnv config: %v", err)
	}
	got, err := abi.Decode(cfgC)
	if err != nil || got.SyncDev != "vlan100" || got.MaxUpdates != 64 || got.Version != 1400 || got.Flags != abi.FlagDefer || got.Peer.Addr != netip.MustParseAddr("172.16.100.2") {
		t.Fatalf("libnv config decodes to %+v %v", got, err)
	}
	reordered := nvlist.New()
	for _, k := range []string{abi.KeySyncDev, abi.KeyMaxUpdates, abi.KeyFlags, abi.KeyVersion, abi.KeySyncPeer} {
		for _, p := range cfg.Pairs() {
			if p.Name != k {
				continue
			}
			switch v := p.Value().(type) {
			case string:
				reordered.AddString(k, v)
			case uint64:
				reordered.AddNumber(k, v)
			case *nvlist.List:
				reordered.AddList(k, v)
			}
		}
	}
	if b, _ := reordered.Marshal(); !bytes.Equal(b, packs["config"]) {
		t.Errorf("config packing differs from libnv\n go: %x\nlibnv: %x", b, packs["config"])
	}

	// Every type.
	types := nvlist.New().
		AddNull("null").AddBool("t", true).AddBool("f", false).
		AddNumber("n", 0x0102030405060708).AddString("empty", "").
		AddBinary("bin", []byte{0, 1, 2}).
		AddBoolArray("ba", []bool{true, false, true}).
		AddNumberArray("na", []uint64{1, 2, 3}).
		AddStringArray("sa", []string{"a", "", "bc"}).
		AddListArray("la", []*nvlist.List{
			nvlist.New().AddNumber("i", 1),
			nvlist.New().AddString("j", "x"),
			nvlist.New().AddList("x", nvlist.New().AddNumber("y", 2)),
		}).
		AddNumber("after", 9)
	b, err := types.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, packs["types"]) {
		t.Errorf("types packing differs from libnv\n go: %x\nlibnv: %x", b, packs["types"])
	}
	back, err := nvlist.Unmarshal(packs["types"])
	if err != nil || !nvlist.Equal(back, types) {
		t.Errorf("libnv types decode: %v", err)
	}
	writeEvidence(t, "abi.json", map[string]any{"constants": nums, "nvlist_golden": map[string]bool{
		"config": bytes.Equal(mustMarshal(t, reordered), packs["config"]),
		"types":  bytes.Equal(b, packs["types"]),
	}})
}

func mustMarshal(t *testing.T, l *nvlist.List) []byte {
	b, err := l.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func osreldate(t *testing.T) int {
	out, err := exec.Command("sysctl", "-n", "kern.osreldate").Output()
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// writeEvidence stores sanitized JSON evidence in PFSYNC_EVIDENCE_DIR.
func writeEvidence(t *testing.T, name string, v map[string]any) {
	dir := os.Getenv("PFSYNC_EVIDENCE_DIR")
	if dir == "" {
		return
	}
	for _, k := range []string{"kern.osrelease", "kern.osreldate", "hw.machine_arch"} {
		if out, err := exec.Command("sysctl", "-n", k).Output(); err == nil {
			v[k] = strings.TrimSpace(string(out))
		}
	}
	if out, err := exec.Command("freebsd-version", "-ku").Output(); err == nil {
		v["freebsd-version"] = strings.Fields(string(out))
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}
