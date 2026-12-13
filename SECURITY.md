# Security Policy

## Supported versions

Security fixes are made on the `main` branch and released as a new version
of the latest release (currently 0.x).

## Reporting a vulnerability

Please **do not open a public issue** for security problems. Report them
privately through GitHub:
[Report a vulnerability](https://github.com/zombocoder/go-freebsd-pfsync/security/advisories/new).

Please include what you can of the following:

- the affected function and the commit you tested;
- the FreeBSD version (`freebsd-version -ku`) and the architecture;
- a minimal program or the steps that reproduce the problem;
- the expected impact, for example a change made without being asked
  for (a pf rule, state or enablement, an interface destroyed, a bulk
  update started without `AllowDisruption`), or a kernel reply that
  crashes or exhausts the decoder.

You should get a first response within a week. When a fix is available,
the advisory is published with credit to the reporter unless you prefer
otherwise.

## Scope

The library, its ioctl transport and nvlist codecs, and `pfsyncctl`. See
[docs/security.md](docs/security.md) for the threat model.
