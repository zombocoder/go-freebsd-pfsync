# Architecture

```
pfsync (public API: Client, Config, Status, Ensure, ...)
  ├── validate.go   read the system, merge, validate, plan
  ├── ensure.go     write once, read back, report
  ├── backend       interface: the kernel as the client sees it
  │     ├── native_freebsd.go   ioctls + sysctl presence probes
  │     └── fake (tests)        pfsync(4) semantics in memory
internal/nvlist   libnv's packed format, pure Go
internal/abi      pfsync's nvlist keys <-> Go; peers as sockaddrs
internal/native   SIOC*PFSYNCNV, SIOC[GS]IFFLAGS
```

## The kernel interface

pfsync has no netlink family. ifconfig(8) and this library use interface
ioctls on a datagram socket, with `struct ifreq`'s `ifr_cap_nv`
(`buf_length`, `length`, `buffer`) carrying a packed nvlist:

| Key | Type | GET | SET |
|---|---|---|---|
| `syncdev` | string | when set | always (`""` removes) |
| `syncpeer` | nvlist `{af, address}` (`sockaddr_in`/`sockaddr_in6`) | once a peer exists | when a peer is given |
| `maxupdates` | number 0..255 | always | always (required) |
| `flags` | number: `PFSYNCF_OK` 0x1, `PFSYNCF_DEFER` 0x2 | always | always (required; only DEFER is used) |
| `version` | number 1301/1400/1500 | always | always (read without an existence check) |

Kernel behaviour the design follows (`pfsync_nvstatus_to_kstatus`,
`pfsync_kstatus_to_softc`, identical in 14.5 and 15.1):

- A write replaces the whole configuration. A missing `syncdev` clears
  the sync device. A missing `maxupdates` or `flags` makes the conversion
  fail, but its error is ignored and an all-zero configuration is
  applied. A missing `version` aborts in libnv. So the library always
  reads, merges and writes every key.
- A peer the kernel cannot convert (an IPv6 scope it rejects) is dropped
  silently: the rest is applied and the peer falls back to multicast. The
  read-back catches it and `Ensure` reports the step as partial.
- Every write with a sync device clears `PFSYNCF_OK`, requests a bulk
  update and, if `PFSYNCF_OK` was set, adds `net.pfsync.carp_demotion_factor`
  to the CARP demotion. The flag returns, and the demotion is withdrawn,
  when the bulk update completes or after 12 failed tries (about a
  minute). Hence `AllowDisruption`, and no write when nothing differs.
- The multicast group is selected by sending the unspecified address
  (or no peer with a sync device); the library maps `MulticastGroup` and
  `MulticastGroup6` to it.
- One interface per VNET, made by the kernel: `vnet_pfsync_init` calls
  `if_clone_simple(..., minifs = 1)`, which creates `pfsync0` when the
  VNET (or the module) starts and refuses to destroy a unit below
  `minifs` (`EINVAL`); `pfsync_clone_create` refuses unit != 0. The
  library has no create or destroy.
- `IFF_UP` turns processing on and off (`pfsync_pointers_init`).

## The nvlist codec

`internal/nvlist` writes exactly what `nvlist_pack(3)` writes on a
little-endian host (a 19-byte packed header per list, a 19-byte packed
header per pair, nested lists inline and closed by `NVLIST_UP`, list
array elements each followed by `NVLIST_ARRAY_NEXT`, every list header's
size counting to the end of the buffer). The decoder accepts both byte
orders, refuses descriptors, duplicate names, unclosed lists and
markers in the wrong place, and bounds nesting (32) and pair count
(65536). The ABI probe compares its output with libnv's byte for byte.

## Observation

- `net.pfsync.stats` is one VNET-wide `struct pfsyncstats`: 16 counters,
  then packets per action in and out, `PFSYNC_ACT_MAX` each (15 on 14.x,
  17 on 15.x); the decoder derives the action count from the size and
  the ABI probe checks it. There are no per-interface counters.
- The epoch is `kern.boottime`; a new VNET starts from zero too, but a
  process cannot change VNET. `netstat -s -p pfsync -z` zeroes the
  counters: `Diff` sees a counter go down and resets its baseline.
- pf's state comes from `DIOCGETSTATUSNV` on `/dev/pf` (`running`,
  `states`, `chksum`), read-only.
- The message version is what a node sends; `pfsync_input` dispatches on
  each message's action, so a kernel decodes every version it has and
  counts unknown actions as `badact`. `badver` is the packet header's
  protocol version, which has not changed.
- `PFSYNCF_OK` returns both when a bulk update completes and when the
  kernel gives up after 12 tries; only the peer's bulk status messages
  (`in.bus`) tell them apart.
- There is no change notification: `Watch` polls, and after a failed
  read it sends a snapshot, because whatever happened between is lost.

## Ensure

1. Probe: pf and pfsync loaded (`net.pf`, `net.pfsync`), versions from
   `kern.osreldate`.
2. Read the interface, merge the set fields, validate, diff.
3. Refuse a disruptive plan without `AllowDisruption`.
4. Configure (one write, read back) → up/down.
5. On failure: leave a written configuration (restoring it would start
   another bulk update) and say how to recover.

Changes through one Client are serialized; other writers (ifconfig, rc
scripts) can change the interface at any time, and the read-back reports
what the kernel actually holds.
