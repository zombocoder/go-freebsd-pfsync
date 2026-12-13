# Security

## What pfsync is not

pfsync (IP protocol 240) has no authentication or encryption. Anyone who
can send packets to the sync device can insert or change states in the
peer's state table, and anyone on the path can read them. Use a
dedicated link or VLAN between the two firewalls only, with switch ACLs
and a pf rule passing pfsync only on the sync device from the peer. A VLAN
is isolation, not cryptography. State contents (addresses, ports,
sequence numbers) are sensitive: the library does not read or print them.

## What the library does and does not do

- Reads need no privilege; writes need `PRIV_NETINET_PF` (root, or a VNET
  jail's root) and bringing the interface up or down
  `PRIV_NET_SETIFFLAGS`.
- It never changes pf itself: no rules, states, tables, anchors, or pf
  enable/disable, and it never flushes states.
- Readiness and compatibility read pf's status from `/dev/pf` (read-only,
  root); without access they say "unknown".
- It never loads modules or changes global tunables (`pfsync_buckets`,
  `carp_demotion_factor`, `defer_delay`).
- Writes that interrupt replication (bulk update with CARP demotion,
  removing the sync device, taking the interface down) need an explicit
  option.
- The kernel's replies are decoded with bounds on every length, nesting
  and count, and the decoders are fuzzed.

## Diagnostics

The library logs nothing. Errors carry the operation, interface and the
kernel's errno. `pfsyncctl` prints configuration only (devices, peer
addresses, settings), never state contents.
