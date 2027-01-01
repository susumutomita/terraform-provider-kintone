#!/usr/bin/env bash
# Build the exact two Linux provider packages without publishing anything.
set -euo pipefail
export LC_ALL=C TZ=UTC GOTOOLCHAIN=local
umask 022

if [[ $# != 2 || ! "$1" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  echo "usage: $0 vMAJOR.MINOR.PATCH NEW_OUTPUT_DIRECTORY" >&2
  exit 2
fi
tag=$1
version=${tag#v}
root=$(cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"
required_go=$(awk '$1 == "go" { print $2; exit }' go.mod)
if [[ "$(go env GOVERSION)" != "go$required_go" ]]; then
  echo "Go $required_go is required by go.mod" >&2
  exit 1
fi
# Refuse a pre-existing directory, including a symlink, to avoid stale archives.
mkdir -- "$2"
out=$(cd -- "$2" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

go mod download
go mod verify
binary="terraform-provider-kintone_$tag"
for arch in amd64 arm64; do
  stage="$work/$arch"
  mkdir -- "$stage"
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -mod=readonly -trimpath -buildvcs=false \
    -ldflags="-s -w -X main.version=$version" -o "$stage/$binary" .
  chmod 0755 "$stage/$binary"
  cp -- LICENSE THIRD_PARTY_NOTICES.md "$stage/"
  chmod 0644 "$stage/LICENSE" "$stage/THIRD_PARTY_NOTICES.md"
  touch -t 198001010000.00 "$stage/$binary" "$stage/LICENSE" "$stage/THIRD_PARTY_NOTICES.md"
  (
    cd "$stage"
    zip -X -q "$out/terraform-provider-kintone_${version}_linux_$arch.zip" \
      "$binary" LICENSE THIRD_PARTY_NOTICES.md
  )
done
(
  cd "$out"
  sha256sum "terraform-provider-kintone_${version}_linux_amd64.zip" \
    "terraform-provider-kintone_${version}_linux_arm64.zip" > SHA256SUMS
)
