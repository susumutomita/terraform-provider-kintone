# Linux packages for a Terraform filesystem mirror

This experimental provider is not published to the Terraform Registry. Issue #5
(T-13) adds a release packaging workflow, not an automatic release or Registry
publication. The maintainer chooses when a release is appropriate.

## Packages

For a version such as `v0.1.0`, the workflow builds and checks:

- `terraform-provider-kintone_0.1.0_linux_amd64.zip`
- `terraform-provider-kintone_0.1.0_linux_arm64.zip`
- `SHA256SUMS` (both ZIP hashes)

Each ZIP has the correctly versioned executable at its root and includes the
license and third-party notices. Go version is fixed by `go.mod`; the workflow
pins official actions by full commit SHA and verifies downloaded Go modules.
The binaries are built with CGO disabled; no Terraform CLI is bundled.

## Maintainer-only release preparation

After reviewing all implementation and acceptance results, a maintainer may
choose a canonical existing version tag (`vMAJOR.MINOR.PATCH`) whose commit is
already reachable from main and manually run **Release (draft only)** at that
tag. The workflow verifies the tag, runs tests, packages both targets and checks
the same archives using a local Terraform mirror. A separate step with limited
GitHub release-write permission attaches those unchanged files to a **new
draft** GitHub Release; it does not create a tag, overwrite an existing release,
or publish the draft. A maintainer reviews it and publishes only when approved.
Ordinary PR/push checks have read-only permissions and cannot invoke release.
No release or tag has been created by this change.

## Local verification without releasing

From the source root, with the pinned Go version and `zip`, `unzip`, `file`,
`sha256sum`, and Terraform already available:

```sh
bash scripts/package-release.sh v0.0.1 ./dist
bash scripts/check-release-packages.sh v0.0.1 ./dist /absolute/path/to/terraform
```

The first command requires a new output directory. The version here is synthetic:
it does not create a tag or release. The check verifies archive names, checksum
contents, executable mode, ELF architecture, Go build information, and license
files. It installs from a temporary filesystem mirror (including lock checksums
for both platforms) using an explicit provider installation configuration with
no direct-registry fallback. The ordinary Package check CI and release
preparation also check the installed amd64 provider schema with a checksum-pinned
Terraform CLI. They never configure a real tenant or run plan/apply/destroy.
ARM64 execution on actual ARM64 hardware and real kintone acceptance remain
unconfirmed.

## Use the packed mirror

Only after an approved release has been made available by its maintainer, download
the two ZIP files and `SHA256SUMS` together into a trusted local directory.
Verify the hashes with the independently trusted release manifest. The hashes
are integrity checks; this workflow does not create cryptographic release
signatures, and Terraform will report local-mirror installation as unauthenticated. Copy the ZIP files, unchanged, to the packed layout:

```text
/absolute/path/mirror/
  registry.terraform.io/
    susumutomita/
      kintone/
        terraform-provider-kintone_0.1.0_linux_amd64.zip
        terraform-provider-kintone_0.1.0_linux_arm64.zip
```

A project-local Terraform CLI configuration can select this mirror:

```hcl
provider_installation {
  filesystem_mirror {
    path    = "/absolute/path/mirror"
    include = ["registry.terraform.io/susumutomita/kintone"]
  }
}
```

Set `TF_CLI_CONFIG_FILE` to that file for the project. Set an exact provider
version in the project's `required_providers` block; do not assume a Registry
exists. This allows `terraform init` to install the matching package without a
Registry connection. If a project uses other providers, configure their
installation methods separately rather than enabling unqualified direct
fallback for the kintone provider. See HashiCorp's
[packed filesystem mirror layout](https://developer.hashicorp.com/terraform/cli/config/config-file#explicit-installation-method-configuration).
