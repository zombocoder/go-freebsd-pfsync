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
  `Available`, `List`, `Get`, `Create`, `Destroy`, `Validate`, `Ensure`
  (read-merge-write, read-back, compensation of created interfaces,
  `AllowDisruption` for writes that start a bulk update).
- `pfsyncctl`: probe, list, status, create, configure, validate, destroy.
- ABI probe (`tests/abi/probe.c`) and live tests in a disposable VNET
  jail (`scripts/vnet-test.sh`), compared with ifconfig(8).
