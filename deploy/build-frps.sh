#!/usr/bin/env bash
# Build in a private copy, never change the shared Go module cache.
set -euo pipefail
export GOWORK=off CGO_ENABLED=0 GOOS=linux
go_cmd=${GO:-go}
if [[ $# -gt 1 || ( $# -eq 1 && $1 != --test && $1 != --windows-amd64 ) ]]; then
  echo 'usage: build-frps.sh [--test | --windows-amd64]' >&2
  exit 2
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
"$go_cmd" mod download -json github.com/fatedier/frp@v0.61.0 > "$work/module.json"
grep -Fq '"Sum": "h1:+OuBLMtfsd3bHTd+uiYUKaz2h5Xv8JJnKfHD2FLwjOU="' "$work/module.json"
cp -R "$("$go_cmd" env GOMODCACHE)/github.com/fatedier/frp@v0.61.0" "$work/src"
chmod -R u+w "$work/src"
for patch in third_party/frp/patches/*.patch; do
  tr -d '\r' < "$patch" > "$work/change.patch"
  (cd "$work/src" && git apply --whitespace=nowarn "$work/change.patch")
done
mkdir -p dist
if [[ ${1:-} == --test ]]; then
  host_os=$("$go_cmd" env GOHOSTOS)
  host_arch=$("$go_cmd" env GOHOSTARCH)
  (cd "$work/src" && GOOS="$host_os" GOARCH="$host_arch" "$go_cmd" test -mod=readonly \
    ./pkg/metrics/mem ./server/proxy ./server)
  for arch in amd64 arm64; do
    (cd "$work/src" && GOARCH="$arch" "$go_cmd" build -mod=readonly -trimpath -ldflags '-s -w' -o "$work/frpc" ./cmd/frpc)
    install -m 755 "$work/frpc" "dist/frpc_$arch"
  done
fi
cp "$work/src/LICENSE" dist/LICENSE.frp
if [[ ${1:-} == --windows-amd64 ]]; then
  (cd "$work/src" && GOOS=windows GOARCH=amd64 "$go_cmd" build -mod=readonly -trimpath -ldflags '-s -w' -o "$work/frps.exe" ./cmd/frps)
  install -m 755 "$work/frps.exe" dist/frps_amd64.exe
  exit 0
fi
for arch in amd64 arm64; do
  (cd "$work/src" && GOARCH="$arch" "$go_cmd" build -mod=readonly -trimpath -ldflags '-s -w' -o "$work/frps" ./cmd/frps)
  install -m 755 "$work/frps" "dist/frps_$arch"
done
