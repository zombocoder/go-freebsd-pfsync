# go-freebsd-pfsync

[![CI](https://github.com/zombocoder/go-freebsd-pfsync/actions/workflows/ci.yml/badge.svg)](https://github.com/zombocoder/go-freebsd-pfsync/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/zombocoder/go-freebsd-pfsync.svg)](https://pkg.go.dev/github.com/zombocoder/go-freebsd-pfsync)
[![License](https://img.shields.io/badge/license-BSD--2--Clause-green.svg)](LICENSE)
[![Go Version](https://img.shields.io/badge/Go-%3E%3D1.25-00ADD8.svg)](https://golang.org/)

Read and configure FreeBSD [pfsync(4)](https://man.freebsd.org/pfsync/4),
pf's state table replication, from Go: the sync device, the peer
(unicast IPv4/IPv6 or multicast), update merging, deferral and the
message version; its counters, local readiness with evidence, a
compatibility report against the peer, and change events. Pure Go, no cgo, no ifconfig(8): the kernel's nvlist
ioctls (`SIOCGETPFSYNCNV`/`SIOCSETPFSYNCNV`) through a pure-Go codec for
libnv's packed format.

- **Desired state.** `Ensure` merges the fields you set into what the
  kernel has, writes once when something differs, and reads it back.
  Running it again writes nothing.
- **No silent failover.** Any configuration write while a sync device is
  set makes the kernel request a full state table from the peer and add
  `net.pfsync.carp_demotion_factor` (240 by default) to the CARP demotion
  until it arrives. Such writes, removing the sync device and taking a
  configured interface down are refused without `AllowDisruption`.
- **Every field sent.** The kernel replaces its whole configuration on
  each write, applies a zeroed one when a key is missing, and silently
  drops a peer it cannot convert; the library always writes the complete
  configuration and reports whatever the read-back shows was not applied.
- **No create or destroy.** pfsync(4) creates `pfsync0` in every VNET
  when it loads and refuses to destroy it or create another unit; the
  library configures that interface and nothing else.
- **Evidence, not guesses.** `Readiness` says why (pf running, sync
  device and link, bulk update pending) and keeps the peer `unknown`: an
  idle link proves nothing. Counter deltas reset their baseline when the
  counters restart.
- **Never touches pf.** No rule, state, table or pf enable/disable.

> **Status:** milestones 1 and 2 of the [plan](FEATURES.md):
> configuration, statistics, readiness, compatibility, events, CLI; ABI
> evidence (libnv byte-identical) and live tests on 14.5 and 15.1,
> including two pf peers in VNET jails.

## Requirements

- FreeBSD 14.5 or 15.1 (amd64, arm64) with pf(4) and pfsync(4) loaded
  (`kldload pfsync`, or `pfsync_load="YES"`). The library never loads them.
- Reading works for any user; changes need root (`PRIV_NETINET_PF`, and
  `PRIV_NET_SETIFFLAGS` to bring the interface up or down).
- Go 1.25 or later.

## Quick start

```go
c, err := pfsync.New()
if err != nil {
	log.Fatal(err)
}
defer c.Close()

dev := "vlan100"
peer := netip.MustParseAddr("172.16.100.2")
up := true
res, err := c.Ensure(ctx, pfsync.Config{
	SyncDevice: &dev,
	SyncPeer:   &peer, // or &pfsync.MulticastGroup
	Enabled:    &up,
}, pfsync.EnsureOptions{AllowDisruption: true})
```

Run it with `DryRun: true` first: `Result.Steps` lists the changes and
`Result.Disruptive` says whether they start a bulk update.

## Observing

```go
r, _ := c.Readiness(ctx, "")       // r.Local, r.Bulk, r.Evidence; r.Peer is unknown
a, _ := c.Statistics(ctx)          // VNET-wide counters, by name
// ...
b, _ := c.Statistics(ctx)
d := pfsync.Diff(a, b)             // d.Reset when the counters restarted
for _, p := range d.Problems() {   // badif, badttl, badact, badstate, oerrors, ...
	log.Print(p.Counter, p.Increase, p.Meaning)
}
w, _ := c.Watch(ctx, pfsync.WatchOptions{})
for e := range w.Events() { /* snapshot, config, link, bulk, problem, reset, error */ }
```

`pf` running and the ruleset checksum come from `/dev/pf`, which needs
root; without it they are reported unknown, not guessed.

## pfsyncctl

```sh
pfsyncctl probe
pfsyncctl status pfsync0
pfsyncctl configure --sync-device vlan100 --sync-peer 172.16.100.2 --up        # plan
pfsyncctl configure --sync-device vlan100 --sync-peer 172.16.100.2 --up \
    --allow-disruption --apply
pfsyncctl validate --sync-device vlan100 --sync-peer fe80::2%vlan100
pfsyncctl configure --no-sync-device --down --allow-disruption --apply        # stop
pfsyncctl health                      # local readiness with evidence
pfsyncctl stats                       # net.pfsync.stats, named
pfsyncctl compat --peer-version 1400 --peer-versions 1301,1400 \
    --peer-pf-checksum 0x...          # facts about the peer from orchestration
pfsyncctl monitor --json              # config, link, bulk, error-counter events
```

Every change is planned and printed unless `--apply` is given. Exit
codes: 0 success, 1 error, 2 usage, 3 partially applied or indeterminate,
4 not ready (`health`) or not proven compatible (`compat`).

## What the kernel allows

- One pfsync interface per VNET, `pfsync0`, created by the kernel (down,
  no sync device, maxupd 128) when pfsync(4) loads; it cannot be
  destroyed (`if_clone_simple` with one required unit) and no other unit
  can be created.
- Message versions: 1301 and 1400 on 14.x (default 1400), plus 1500 on
  15.x (default 1500). The version is the format a node sends; a kernel
  decodes every version it supports, so a 15.x node sending 1500 is
  unreadable to a 14.x peer (counted there as `badact`). The library
  never changes the version unless asked.
- The default peer is the multicast group 224.0.0.240 (ff12::f0 for
  IPv6). A link-local IPv6 peer needs the sync device as zone.

See [docs/architecture.md](docs/architecture.md),
[docs/compatibility.md](docs/compatibility.md) and
[docs/security.md](docs/security.md).

## License

BSD 2-Clause; see [LICENSE](LICENSE).
