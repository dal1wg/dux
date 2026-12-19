#!/bin/sh
set -eu

mode=${1:-unit}
case "$mode" in
  quality|unit) ;;
  *) echo "Usage: scripts/ci-backend.sh [quality|unit]" >&2; exit 2 ;;
esac

gofmt_check() {
  status=0
  for file in $(git ls-files '*.go'); do
    if [ -n "$(gofmt -d "$file")" ]; then
      echo "$file is not gofmt-clean" >&2
      status=1
    fi
  done
  exit "$status"
}

if [ "$mode" = quality ]; then
  gofmt_check
  go mod verify
  go vet ./...
else
  go test ./internal/... ./cmd/... -count=1 -race -coverprofile=coverage.out -covermode=atomic
  go tool cover -func=coverage.out | tail -1
  go test ./tests/integration -run '^$' -count=1
fi
