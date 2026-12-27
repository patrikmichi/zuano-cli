#!/usr/bin/env bash
# The denylist scan must fail, not pass, when it has nothing to compare with.
set -uo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
dir="$(mktemp -d)"
trap 'rm -rf "$dir"' EXIT
printf 'nothing here\n' > "$dir/clean.txt"
printf 'see Internal.Example.Test\n' > "$dir/hit.txt"
fail=0

expect() {
  local want="$1" name="$2"
  shift 2
  "$@" >/dev/null 2>&1
  local got=$?
  if [ "$got" != "$want" ]; then
    echo "FAIL $name: exit $got, want $want"
    fail=1
  fi
}

expect 1 "empty list is refused where it is required" env HOSTNAME_DENYLIST= REQUIRE_HOSTNAME_DENYLIST=1 bash "$here/scan-denylist.sh" "$dir/clean.txt"
expect 1 "blank entries are an empty list" env "HOSTNAME_DENYLIST= , " REQUIRE_HOSTNAME_DENYLIST=1 bash "$here/scan-denylist.sh" "$dir/clean.txt"
expect 0 "empty list is skipped only where allowed" env HOSTNAME_DENYLIST= REQUIRE_HOSTNAME_DENYLIST=0 bash "$here/scan-denylist.sh" "$dir/clean.txt"
expect 0 "a clean file passes" env HOSTNAME_DENYLIST=internal.example.test REQUIRE_HOSTNAME_DENYLIST=1 bash "$here/scan-denylist.sh" "$dir/clean.txt"
expect 1 "a hit fails, whatever the case" env HOSTNAME_DENYLIST=other.test,internal.example.test REQUIRE_HOSTNAME_DENYLIST=1 bash "$here/scan-denylist.sh" "$dir/clean.txt" "$dir/hit.txt"
expect 1 "a missing file fails" env HOSTNAME_DENYLIST=internal.example.test REQUIRE_HOSTNAME_DENYLIST=1 bash "$here/scan-denylist.sh" "$dir/none.txt"

[ "$fail" = 0 ] && echo ok
exit "$fail"
