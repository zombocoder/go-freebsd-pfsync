# Changelog

All notable changes to this project are documented here. The format
follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the
project uses [Semantic Versioning](https://semver.org/).

## [Unreleased]

### Added

- Pure-Go codec for libnv's packed nvlist format: every type but
  descriptors, both byte orders, bounded decoding, fuzzed, byte-identical
  with `nvlist_pack(3)` (checked by the ABI probe).
- pfsync configuration over `SIOCGETPFSYNCNV`/`SIOCSETPFSYNCNV`:
  `Available`, `List`, `Get`, `Validate`, `Ensure` (read-merge-write,
  read-back, `AllowDisruption` for writes that start a bulk update).
- `pfsyncctl`: probe, list, status, configure, validate.
- `Statistics` (net.pfsync.stats by name, VNET scope, epoch), `Diff`
  with reset detection and `Problems`, `Settings`.
- `Readiness`: local verdict with evidence (pf running, interface, sync
  device and link, bulk update); the peer is always unknown.
- `Compatibility`: message versions each side can decode and pf ruleset
  checksums, against peer facts supplied by orchestration.
- `Watch`: polling events (config, link, bulk, problem, reset, error).
- `pfsyncctl`: stats, settings, health, compat, monitor.
- ABI probe (`tests/abi/probe.c`) and live tests in disposable VNET
  jails (`scripts/vnet-test.sh`): one node compared with ifconfig(8) and
  sysctl(8); two pf peers for replication, no-sync, bulk update after a
  restart, CARP demotion while it is pending, and mixed versions.
