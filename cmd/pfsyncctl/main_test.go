package main

import (
	"bytes"
	"context"
	"flag"
	"io"
	"net/netip"
	"strings"
	"testing"

	pfsync "github.com/zombocoder/go-freebsd-pfsync"
)

func TestUsage(t *testing.T) {
	var out, errb bytes.Buffer
	if run(context.Background(), nil, &out, &errb) != 2 || !strings.Contains(errb.String(), "usage") {
		t.Error("no usage")
	}
	if run(context.Background(), []string{"frobnicate"}, &out, &errb) != 2 {
		t.Error("unknown command accepted")
	}
	if run(context.Background(), []string{"help"}, &out, &errb) != 0 {
		t.Error("help failed")
	}
	if run(context.Background(), []string{"configure", "--maxupd", "256"}, &out, &errb) != 2 {
		t.Error("maxupd 256 accepted")
	}
	if run(context.Background(), []string{"configure", "--defer", "yes"}, &out, &errb) != 2 {
		t.Error("defer yes accepted")
	}
	if run(context.Background(), []string{"compat", "--peer-versions", "1400,x"}, &out, &errb) != 2 {
		t.Error("bad peer version accepted")
	}
	if run(context.Background(), []string{"stats", "extra"}, &out, &errb) == 0 {
		t.Error("stats with an argument accepted")
	}
}

func parse(t *testing.T, args ...string) pfsync.Config {
	t.Helper()
	var s settings
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	s.register(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return s.cfg
}

func TestSettings(t *testing.T) {
	c := parse(t)
	if c.Interface != "pfsync0" || c.SyncDevice != nil || c.SyncPeer != nil || c.MaxUpdates != nil || c.Defer != nil || c.Version != nil || c.Enabled != nil {
		t.Fatalf("defaults set fields: %+v", c)
	}
	c = parse(t, "--sync-device", "vlan100", "--sync-peer", "172.16.100.2", "--maxupd", "0", "--defer", "on", "--version", "1400", "--up")
	if *c.SyncDevice != "vlan100" || *c.SyncPeer != netip.MustParseAddr("172.16.100.2") || *c.MaxUpdates != 0 || !*c.Defer || *c.Version != 1400 || !*c.Enabled {
		t.Fatalf("%+v", c)
	}
	c = parse(t, "--no-sync-device", "--multicast=6", "--down")
	if *c.SyncDevice != "" || *c.SyncPeer != pfsync.MulticastGroup6 || *c.Enabled {
		t.Fatalf("%+v", c)
	}
	if c = parse(t, "--multicast"); *c.SyncPeer != pfsync.MulticastGroup {
		t.Fatalf("%+v", c)
	}
}
