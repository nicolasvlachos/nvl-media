#!/usr/bin/env bash
# Test only. Never connect to a caller-supplied server.
set -euo pipefail
umask 077
export LC_ALL=C # PostgreSQL does not start on macOS without a locale.
cd "$(dirname "$0")/../../test/integration/postgres"
for program in initdb pg_ctl pg_dump pg_restore createdb go; do
    command -v "$program" >/dev/null || { echo "Missing $program" >&2; exit 1; }
done
unset PGHOSTADDR PGDATABASE PGSERVICE PGSERVICEFILE PGOPTIONS PGPASSWORD PGPASSFILE PGSSLMODE
root="$(mktemp -d /tmp/nvl-restore.XXXXXXXX)"
cleanup() {
    if [[ -f "$root/data/postmaster.pid" ]]; then
        pg_ctl -D "$root/data" -m fast -w stop || return 1
    fi
    rm -rf -- "$root"
}
trap cleanup EXIT
trap 'exit 130' INT TERM
export PGHOST="$root" PGPORT=55476 PGUSER=nvl_drill
initdb --locale=C --encoding=UTF8 -U "$PGUSER" -D "$root/data" --auth-local=trust --auth-host=reject >/dev/null
pg_ctl -D "$root/data" -l "$root/server.log" -o "-h '' -p $PGPORT -k $root" -w start
createdb source_media
createdb restored_media
export NVL_RESTORE_SOCKET="$root"
go test -count=1 -race -v -run '^TestCoordinatedRestore$' ./testdata/restore
if [[ -n "${NVL_PREVIOUS_CHECKOUT:-}" ]]; then
    old="$NVL_PREVIOUS_CHECKOUT/integration/postgres"
    [[ "$old" == /* && -f "$old/go.mod" && ! "$old" -ef "$PWD" ]] || exit 1
    createdb version_media
    files=("$PWD"/testdata/restore/*_test.go)
    switch_version() {
        echo "Version drill $1"
        (cd "$2" && NVL_SWITCH="$1" GOWORK=off go test -mod=readonly -count=1 -race -v -run '^TestVersionSwitch$' "${files[@]}")
    }
    switch_version seed "$old"
    switch_version upgrade "$PWD"
    switch_version rollback "$old"
    switch_version resume "$PWD"
fi
