#!/usr/bin/env bash
# Download the official, checksum-pinned CLI only for a local mirror check.
set -euo pipefail
if [[ $# != 2 ]]; then
  echo "usage: $0 vMAJOR.MINOR.PATCH PACKAGE_DIRECTORY" >&2
  exit 2
fi
root=$(cd -- "$(dirname -- "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
curl --fail --silent --show-error --location --max-time 120 \
  https://releases.hashicorp.com/terraform/1.14.8/terraform_1.14.8_linux_amd64.zip \
  -o "$work/terraform.zip"
echo "56a5d12f47cbc1c6bedb8f5426ae7d5df984d1929572c24b56f4c82e9f9bf709  $work/terraform.zip" | sha256sum -c -
unzip -q "$work/terraform.zip" terraform -d "$work"
bash "$root/scripts/check-release-packages.sh" "$1" "$2" "$work/terraform" --schema
