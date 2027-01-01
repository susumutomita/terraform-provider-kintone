#!/usr/bin/env bash
# Verify both archives and prove a packed mirror can be consumed offline.
set -euo pipefail
export LC_ALL=C TZ=UTC GOTOOLCHAIN=local
if [[ $# -lt 3 || $# -gt 4 || ! "$1" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] ||
   [[ $# == 4 && "$4" != --schema ]]; then
  echo "usage: $0 vMAJOR.MINOR.PATCH PACKAGE_DIRECTORY TERRAFORM_EXECUTABLE [--schema]" >&2
  exit 2
fi
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
tag=$1
version=${tag#v}
packages=$(cd -- "$2" && pwd)
terraform=$(realpath -- "$3")
binary="terraform-provider-kintone_$tag"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mirror="$work/mirror/registry.terraform.io/susumutomita/kintone"
mkdir -p -- "$mirror" "$work/project"

(
  cd "$packages"
  for arch in amd64 arm64; do
    zipname="terraform-provider-kintone_${version}_linux_$arch.zip"
    [[ -f "$zipname" && ! -L "$zipname" ]]
  done
  [[ -f SHA256SUMS && ! -L SHA256SUMS ]]
  # Recompute expected checksum contents instead of following arbitrary paths
  # listed by an untrusted manifest.
  sha256sum "terraform-provider-kintone_${version}_linux_amd64.zip" \
    "terraform-provider-kintone_${version}_linux_arm64.zip" | cmp - SHA256SUMS
  for arch in amd64 arm64; do
    zipname="terraform-provider-kintone_${version}_linux_$arch.zip"
    unzip -tq "$zipname"
    printf '%s\n' "$binary" LICENSE THIRD_PARTY_NOTICES.md | sort > "$work/expected"
    unzip -Z1 "$zipname" | sort | cmp - "$work/expected"
    mkdir -- "$work/$arch"
    unzip -q "$zipname" -d "$work/$arch"
    executable="$work/$arch/$binary"
    [[ -f "$executable" && ! -L "$executable" && -x "$executable" ]]
    case "$arch" in
      amd64) file -b "$executable" | grep -q 'ELF 64-bit.*x86-64' ;;
      arm64) file -b "$executable" | grep -q 'ELF 64-bit.*ARM aarch64' ;;
    esac
    go version -m "$executable" > "$work/$arch/build-info"
    grep -Fq "GOOS=linux" "$work/$arch/build-info"
    grep -Fq "GOARCH=$arch" "$work/$arch/build-info"
    # With -trimpath, Go intentionally omits linker flags from build info.
    grep -Fq "github.com/susumutomita/terraform-provider-kintone" "$work/$arch/build-info"
    grep -Fq "go$(awk '$1 == "go" { print $2; exit }' "$root/go.mod")" "$work/$arch/build-info"
    cmp "$work/$arch/LICENSE" "$root/LICENSE"
    cmp "$work/$arch/THIRD_PARTY_NOTICES.md" "$root/THIRD_PARTY_NOTICES.md"
    cp -- "$zipname" "$mirror/"
  done
)
cat > "$work/terraform.rc" <<CONFIG
provider_installation {
  filesystem_mirror {
    path = "$work/mirror"
    include = ["registry.terraform.io/susumutomita/kintone"]
  }
}
CONFIG
cat > "$work/project/main.tf" <<CONFIG
terraform {
  required_providers {
    kintone = {
      source = "susumutomita/kintone"
      version = "$version"
    }
  }
}
CONFIG
(
  cd "$work/project"
  # No provider configuration, resource, remote backend, registry fallback,
  # credentials, or apply.
  export TF_CLI_CONFIG_FILE="$work/terraform.rc" TF_IN_AUTOMATION=1 CHECKPOINT_DISABLE=1
  unset TF_PLUGIN_CACHE_DIR TF_CLI_ARGS TF_CLI_ARGS_init TF_CLI_ARGS_providers
  unset KINTONE_BASE_URL KINTONE_USERNAME KINTONE_PASSWORD
  "$terraform" providers lock -fs-mirror="$work/mirror" -platform=linux_amd64 -platform=linux_arm64
  "$terraform" init -backend=false -input=false
  if [[ ${4:-} == --schema ]]; then
    "$terraform" providers schema -json > "$work/schema.json"
    jq -e '.provider_schemas["registry.terraform.io/susumutomita/kintone"].resource_schemas.kintone_app != null' "$work/schema.json" > /dev/null
  fi
)
