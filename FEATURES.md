# go-freebsd-pfsync Features

Requirements from the P0 specification (PFS-xx), what covers them, and
the milestone.

| Requirement | Covered by | Status |
|---|---|---|
| PFS-01 detect pf and pfsync separately, probe config | `Client.Available`, `pfsyncctl probe` | M1 done |
| PFS-02 list interfaces; create/destroy clones, no unlimited clones assumed | `List`, `Get`, `Capabilities.MaxInterfaces` | M1 done: the kernel creates `pfsync0` in each VNET and allows neither destroying it nor another unit (checked live), so there is nothing to create or destroy |
| PFS-03 syncdev, unicast/multicast peer, maxupd, defer, version | `Config`, `Ensure` | M1 done (IPv4, IPv6, link-local with zone) |
| PFS-04 validation: device, family, subnet, MTU, self-peer | `Validate`, plan checks | M1 done (problems are errors, likely mistakes are warnings) |
| PFS-05 enable/disable, effective config, idempotent ensure preserving unspecified fields | `Ensure`, `Config.Enabled`, `Status` | M1 done (read-merge-write, read-back) |
| PFS-06 statistics with scope and reset handling | | M2 |
| PFS-07 local readiness with evidence; peer unknown | `Status.SyncOK` (raw flag) | M2 |
| PFS-08 monitoring: link, config, counters, bulk state | | M2 |
| PFS-09 version compatibility report | `Capabilities.Versions` | M2 (report) |
| PFS-10 reconcile managed interfaces; no implicit destruction or flush | `Ensure` (partial results reported, nothing destroyed or flushed) | M1 done (two-node bulk test in M2) |

## Milestones

- **M1 (done):** pure-Go nvlist codec (`internal/nvlist`, byte-identical with
  libnv), pfsync configuration codec (`internal/abi`), ioctl transport
  (`internal/native`), probe, list/get, ensure with read-back,
  validation, `pfsyncctl`, ABI probe and live
  tests in a VNET jail compared with ifconfig(8) on 14.5 and 15.1.
- **M2:** statistics (`net.pfsync.stats`), readiness with evidence,
  events (polling), compatibility report, two-node tests in VNET jails
  with pf enabled (replicated states, `no-sync` rules, bulk update after a
  restart, CARP demotion during it).
