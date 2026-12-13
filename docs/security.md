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
  jail's root) and creating the interface `PRIV_NET_IFCREATE`.
- It never changes pf itself: no rules, states, tables, anchors, or pf
  enable/disable, and it never flushes states.
- It never loads modules or changes global tunables (`pfsync_buckets`,
  `carp_demotion_factor`, `defer_delay`).
- Writes that interrupt replication (bulk update with CARP demotion,
  removing the sync device, taking the interface down, destroying a
  configured interface) need an explicit option.
- It never destroys an interface it did not create, except through an
  explicit `Destroy`.
- The kernel's replies are decoded with bounds on every length, nesting
  and count, and the decoders are fuzzed.

## Diagnostics

The library logs nothing. Errors carry the operation, interface and the
kernel's errno. `pfsyncctl` prints configuration only (devices, peer
addresses, settings), never state contents.
