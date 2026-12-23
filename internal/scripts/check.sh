#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."
bad="$(find . -name '*.go' -not -path './.git/*' -print0 | xargs -0 gofmt -l)"
if [[ -n "$bad" ]]; then printf 'Unformatted files:\n%s\n' "$bad"; exit 1; fi
for dir in . adapters/s3 adapters/laravel test/integration/postgres; do
  echo "== $dir =="
  (cd "$dir"; go mod tidy -diff; go vet ./...; go test -race ./...)
done
# These modules need credentials or a full application to run. Compile them here.
for dir in test/integration/laravel test/integration/r2; do
  echo "== $dir =="
  (cd "$dir"; go mod tidy -diff; go vet ./...)
done
(cd test/integration/laravel && go vet -tags nvl_r2 ./...)
go vet internal/scripts/compatibility.go
go vet ./internal/scripts/testdata/preflight
go test -count=1 -run '^TestVersionParsing$' ./internal/scripts/testdata/preflight
(cd test/integration/postgres && go vet ./testdata/restore ./testdata/native)
go run ./internal/cmd/apicatalog -check
python3 internal/scripts/client.py --check
if command -v node >/dev/null; then node --test media/web/client.test.mjs media/web/view.test.mjs; fi
if command -v tsc >/dev/null; then tsc --strict --noEmit --target es2022 --module nodenext media/web/client.types.mts; fi
make compatibility
go run ./examples/basic

go run ./examples/local-http
