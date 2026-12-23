#!/usr/bin/env bash
# Runs go test -v with the given arguments and exits on the first failed test.
# -failfast alone does not stop parallel tests that have already been registered, they all still run to the end
set -euo pipefail

# process substitution, so the script does not wait for the tests still running after a failure
exec 3< <(exec go test -v -failfast "$@" 2>&1)
go_test_pid=$!

# not awk, mawk (Ubuntu's default) buffers its input and sees the failure too late
sed -u '/^ *--- FAIL: /q1' <&3

# failures without a failed test: build errors, panics, TestMain
wait "$go_test_pid"
