#!/bin/sh
set -eu

target=${1:-all}
platforms=${2:-linux}
architectures=${3:-amd64}
version=${4:-$(date -u +%Y%m%d%H%M%S)}
output_dir=${5:-dist}

case "$target" in
  all|backend|frontend) ;;
  *) echo "Usage: scripts/build.sh [all|backend|frontend] [platforms] [architectures] [version] [output-dir]" >&2; exit 2 ;;
esac

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"
package_root="$output_dir/dux-$version"
rm -rf "$package_root"
mkdir -p "$package_root"

if [ "$target" = all ] || [ "$target" = backend ]; then
  command -v go >/dev/null || { echo "go is required" >&2; exit 1; }
  go test ./internal/... ./cmd/... -count=1
  mkdir -p "$package_root/server"
  IFS=','
  for os in $platforms; do
    for arch in $architectures; do
      suffix=""
      [ "$os" = windows ] && suffix=".exe"
      output="$package_root/server/$os-$arch"
      mkdir -p "$output"
      for binary in master minion; do
        echo "Building $binary for $os/$arch"
        CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
          go build -trimpath -ldflags '-s -w' -o "$output/$binary$suffix" "./cmd/$binary"
      done
    done
  done
  unset IFS
  cp -R configs contracts migrations "$package_root/server/"
  cp go.mod go.sum "$package_root/server/"
fi

if [ "$target" = all ] || [ "$target" = frontend ]; then
  command -v npm >/dev/null || { echo "npm is required" >&2; exit 1; }
  cd web
  npm ci --no-audit --no-fund
  npm run api:generate
  npm run typecheck
  npm run test
  npm run build
  cd "$root"
  mkdir -p "$package_root"
  cp -R web/dist "$package_root/console"
fi

archive="$output_dir/dux-$version.zip"
rm -f "$archive"
if command -v zip >/dev/null; then
  (cd "$package_root" && zip -qr "../dux-$version.zip" .)
elif command -v tar >/dev/null; then
  archive="$output_dir/dux-$version.tar.gz"
  rm -f "$archive"
  tar -C "$package_root" -czf "$archive" .
else
  echo "zip or tar is required" >&2
  exit 1
fi
echo "Package created: $archive"
