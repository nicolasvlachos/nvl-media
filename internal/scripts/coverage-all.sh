#!/usr/bin/env bash
# Requires the same isolated PostgreSQL instance as make integration.
set -euo pipefail
cd "$(dirname "$0")/../.."
: "${NVL_TEST_POSTGRES_DSN:?Set NVL_TEST_POSTGRES_DSN to an isolated test database}"
root="$PWD"
mkdir -p .coverage
for entry in ".:core" "adapters/s3:s3" "adapters/laravel:laravel" "test/integration/postgres:postgres"; do
  dir="${entry%:*}"; name="${entry#*:}"
  echo "== $name =="
  if [[ "$dir" == "." ]]; then pattern="./..."; else pattern="github.com/nicolasvlachos/nvl-media/..."; fi
  (cd "$dir"; go test -count=1 -covermode=set -coverpkg="$pattern" -coverprofile="$root/.coverage/$name.out" ./...)
done
# Same source blocks may appear in multiple package/module profiles, especially
# when the real repository and framework integrations exercise core methods.
# Count each source location once and OR its covered state.
awk '
  FNR==1 { if ($0!="mode: set") { print "incompatible coverage profile" > "/dev/stderr"; exit 1 }; next }
  { if ($1 in stmts && stmts[$1]!=$2) { print "source mismatch: " $1 > "/dev/stderr"; exit 1 }
    stmts[$1]=$2; if ($3>0) hit[$1]=1 }
  END {
    for (loc in stmts) {
      pkg=loc; sub(/:[^:]*$/, "",pkg);sub(/\/[^\/]*$/, "",pkg)
      total[pkg]+=stmts[loc]; all+=stmts[loc]
      if(hit[loc]) {covered[pkg]+=stmts[loc]; yes+=stmts[loc]}
    }
    for (pkg in total) printf "%-70s %6.1f%% (%d/%d)\n",pkg,100*covered[pkg]/total[pkg],covered[pkg],total[pkg]
    if(all) printf "Combined cross-module coverage: %.1f%% (%d/%d statements)\n",100*yes/all,yes,all
    else exit 1
  }' .coverage/core.out .coverage/s3.out .coverage/laravel.out .coverage/postgres.out
