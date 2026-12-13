# Contributing

Thanks for your interest in improving go-freebsd-pfsync.

## Ground rules

- **No guessed kernel facts.** Every ioctl, nvlist key, size and rule
  this package relies on cites the kernel source
  (`sys/netpfil/pf/if_pfsync.c`, `pfsync_nv.c`, `sys/net/if_pfsync.h`,
  `sys/contrib/libnv`) for each supported release, and is checked by the
  ABI probe and the live tests (`scripts/vnet-test.sh`).
- **Never send a partial configuration.** The kernel replaces the whole
  configuration on each write and reads `version` without checking that
  it exists; `abi.Encode` always sends every key.
- **Change only what was asked.** No pf rules, states or enablement; no
  implicit destruction of an interface the caller did not create.
- **Bounded parsing.** Every length read from the kernel is checked
  before use; decoders are fuzzed.
- **No cgo, no shell, no `os/exec`** in library code (`TestNoExecNoCgo`);
  every exported identifier has a doc comment (`TestAllExportedHaveDocs`).

## Running the tests

```sh
make fmt-check vet test-unit test-race    # test-race: Linux/macOS only
make test-fuzz FUZZTIME=30s
make remote T=test-unit TEST_HOST=<host>  # FreeBSD: adds the read-only probe and the ABI probe
doas make test-live                       # FreeBSD as root: a disposable VNET jail
```

`test-live` loads pf(4) and pfsync(4) if needed (and unloads what it
loaded), runs the ABI probe, creates a VNET jail with one end of a new
epair(4) and runs the live tests inside it (every value compared with
ifconfig(8)), then removes the jail and the epair. It configures nothing
outside the jail and never touches a pf that was already loaded. Use test
machines only.

## Pull requests

Keep changes focused. Update `CHANGELOG.md` and, when you change what is
covered, `FEATURES.md`. CI must be green.
