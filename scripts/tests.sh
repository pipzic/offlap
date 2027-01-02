#!/bin/sh
# Runs all tests, or only the named ones, and then each of them has to pass: one that is not there
# any more or was skipped is a failure. For example: scripts/tests.sh TestLaptopGone TestClean
set -u
cd "$(dirname "$0")/.."
[ $# -gt 0 ] || exec go test -count=1 ./...
code=0
out=$(go test -count=1 -v ./... -run "^($(echo "$*" | tr ' ' '|'))\$" 2>&1) || code=$?
printf '%s\n' "$out" | grep -v 'no test'
for name; do
	printf '%s\n' "$out" | grep -q "^--- PASS: $name " || { echo "$name did not pass"; code=1; }
done
exit $code
