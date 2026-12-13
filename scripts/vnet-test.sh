#!/bin/sh
# Runs the live tests in a disposable VNET jail, then removes it: the
# jail holds one end of a new epair(4) as sync device and its own
# pfsync0 (which pfsync(4) creates in every VNET). Nothing outside the
# jail is configured. pf(4) and pfsync(4) are loaded if needed and
# unloaded again if this script loaded them; a pf that is already loaded
# (and its rules and states) is not touched.
#
# usage (as root): [PFSYNC_TEST_BIN=pfsync.test] scripts/vnet-test.sh [evidence-dir]
set -eu

[ "$(id -u)" = 0 ] || { echo "vnet-test: run as root" >&2; exit 1; }
[ "$(sysctl -n kern.features.vimage 2>/dev/null)" = 1 ] || { echo "vnet-test: kernel without VIMAGE" >&2; exit 1; }

here=$(cd "$(dirname "$0")/.." && pwd)
evidence=${1:-}
id=$$
work=$(mktemp -d /tmp/gopfsync.XXXXXX)
loaded=
eps=
jails=

cleanup() {
	for j in $jails; do jail -r "$j" >/dev/null 2>&1 || true; done
	for e in $eps; do ifconfig "$e" destroy >/dev/null 2>&1 || true; done
	# Unload in reverse order: pfsync depends on pf.
	for m in $loaded; do kldunload "$m" >/dev/null 2>&1 || echo "vnet-test: could not unload $m" >&2; done
	rm -rf "$work"
}
trap cleanup EXIT INT TERM

for m in pf pfsync; do
	if ! kldstat -q -m "$m"; then
		kldload "$m"
		loaded="$m $loaded"
	fi
done
echo "vnet-test: loaded by this run: ${loaded:-nothing}"

# A prebuilt test binary (PFSYNC_TEST_BIN) avoids building as root.
if [ -n "${PFSYNC_TEST_BIN:-}" ]; then cp "$PFSYNC_TEST_BIN" "$work/pfsync.test"; else (cd "$here" && go test -c -o "$work/pfsync.test" .); fi
chmod 755 "$work" "$work/pfsync.test"

# The ABI probe: headers and libnv against the Go constants and codec.
(cd "$here" && PFSYNC_EVIDENCE_DIR="$work" "$work/pfsync.test" -test.run '^TestABIProbe$' -test.v -test.count=1)

newjail() { # name
	jail -c name="$1" vnet persist path=/ host.hostname="$1"
	jails="$jails $1"
	jexec "$1" ifconfig lo0 up
}

ep=$(ifconfig epair create); eps="$eps $ep"
j=gopfsync$id
newjail $j
ifconfig "$ep" vnet $j
jexec $j ifconfig "$ep" inet 192.0.2.1/24 up
jexec $j ifconfig "$ep" inet6 -ifdisabled auto_linklocal
jexec $j ifconfig "$ep" inet6 2001:db8::1/64
sleep 1 # DAD on the link-local address
vars="PFSYNC_LIVE=1 PFSYNC_SYNCDEV=$ep PFSYNC_LOCAL4=192.0.2.1 PFSYNC_PEER4=192.0.2.2 PFSYNC_PEER6=2001:db8::2"
jexec $j env $vars PFSYNC_EVIDENCE_DIR="$work" \
	"$work/pfsync.test" -test.run '^TestNative' -test.v -test.count=1

# Unprivileged: reads work, writes are refused.
jexec $j ifconfig pfsync0 syncdev "$ep"
jexec -U nobody $j env PFSYNC_UNPRIV=1 \
	"$work/pfsync.test" -test.run '^TestNativeUnprivileged$' -test.v -test.count=1
jexec $j ifconfig pfsync0 -syncdev

if [ -n "$evidence" ]; then
	mkdir -p "$evidence"
	cp "$work/abi.json" "$work/live.json" "$evidence/"
fi
echo "vnet-test: PASS"
