# Compatibility

| Release | Interface | Message versions | Verified |
|---|---|---|---|
| 14.5 | `SIOCGETPFSYNCNV`/`SIOCSETPFSYNCNV` (nvlist) | 1301, 1400 (default 1400) | CI: ABI probe, live tests in a VNET jail and two pf peers, 14.5-RELEASE amd64 ([abi](../tests/results/14.5/amd64/abi.json), [live](../tests/results/14.5/amd64/live.json), [m2](../tests/results/14.5/amd64/m2.json), [two nodes](../tests/results/14.5/amd64/twonode.json)) |
| 15.1 | same | 1301, 1400, 1500 (default 1500) | CI: ABI probe, live tests in a VNET jail and two pf peers, 15.1-RELEASE-p6 amd64 ([abi](../tests/results/15.1/amd64/abi.json), [live](../tests/results/15.1/amd64/live.json), [m2](../tests/results/15.1/amd64/m2.json), [two nodes](../tests/results/15.1/amd64/twonode.json)) |

The handlers, keys and nvlist format are identical in releng/14.5 and
releng/15.1 (`sys/netpfil/pf/if_pfsync.c`, `pfsync_nv.c`,
`sys/contrib/libnv`); 15.x adds message version 1500 and makes it the
default. `PFSYNC_ACT_MAX`, and so the size of `net.pfsync.stats`, differs
(15 and 17 actions).

- Releases before 14.0 are not supported.
- 64-bit platforms only (amd64, arm64): the ioctl structure is built for
  a 32-byte `struct ifreq` with 8-byte pointers.
- Scope: the calling process's VNET; each VNET has its own `pfsync0`,
  created by the kernel and not destroyable.
- ifconfig(8) on 15.1 can print a random `syncpeer` for an interface
  that has none: `pfsync_status` does not initialize its sockaddr when
  the kernel sends no peer. The library reports no peer.
- The legacy `SIOCSETPFSYNC`/`SIOCGETPFSYNC` (IPv4 only, no version) are
  not used.
