#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."
minimum="${NVL_MIN_COVERAGE:-70}"
go test -covermode=set -coverpkg=./... -coverprofile=coverage.out ./...
go tool cover -func=coverage.out | awk -v minimum="$minimum" '
  /^total:/ { gsub(/%/,"",$NF); found=1; measured=$NF+0; print "Root coverage: " measured "%; required: " minimum "%" }
  END { if (!found || measured < minimum) exit 1 }'
