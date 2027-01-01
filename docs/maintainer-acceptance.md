# Opt-in maintainer acceptance (real tenant)

This is **not** an ordinary CI test. Implementation contributors must not run
it against a real tenant. It is for an authorized maintainer with dedicated
credentials and a disposable test template, after reviewing all current
limitations in the README. The default Go suite skips it; it is hard-disabled whenever CI or GitHub Actions is detected, even if the opt-in variable is accidentally present. The same fixture
generator is exercised separately by the normal TLS loopback Terraform
acceptance; that test never contacts a real tenant.

The test generates a new private space named
`TC-PROVIDER-ACCEPT-<random suffix>`, creates one app in it, applies synthetic
text/choice/checkbox fields and all three access lists, deploys once, seeds
one synthetic record, and saves a pending record ACL last. It checks ordinary
plan exit 0; destroys only via the provider's positively verified owning
space, and checks an ordinary destroy-plan exit 0. The provider must verify
the acknowledged removal of the space and known app. It also adds one JavaScript file, so
the provisioning user must be a kintone administrator. Participant-driven UI
mutations are intentionally not part of this acceptance yet. No real tenant result is claimed until a maintainer runs it.

## Maintainer prerequisites

- Confirm the exact dedicated HTTPS tenant origin and authorize creation and
  deletion of a new private synthetic exercise space. Do not use a shared
  space, imported app, customer data, or a template containing any existing
  apps. The template must be suitable for private-space creation.
- Use a dedicated authorized provisioning user; confirm its access rights,
  template, tenant isolation, and pricing/licensing separately. Do not provide
  those credentials to an implementation agent.
- Provide locally built provider and locally installed Terraform (CI exercises
  the loopback contract with Terraform 1.14.8). Use the checked-out source,
  not a Registry deployment. Set the full local paths using environment
  variables `KINTONE_TEST_TERRAFORM` and `KINTONE_TEST_PROVIDER`; the latter
  executable must be named `terraform-provider-kintone`.
- Set existing `KINTONE_BASE_URL`, `KINTONE_USERNAME`, `KINTONE_PASSWORD`
  using your normal private mechanism. Do not place secrets in Terraform
  variables, source, command history, or arguments. Set
  `KINTONE_ACCEPTANCE_TEMPLATE_ID` to the approved template's positive
  decimal ID and `KINTONE_ACCEPTANCE_CONFIRMED_ORIGIN` to exactly the
  same HTTPS origin as `KINTONE_BASE_URL`. Only after verifying the above,
  explicitly set `KINTONE_RUN_REAL_ACCEPTANCE=I_CONFIRM_DISPOSABLE_TEST_SPACE`.

Run only as the maintainer, with the above values already set:

```sh
go test ./internal/provider -run '^TestTerraformMaintainerAcceptance$' -count=1 -v
```

The separate local working directory has restricted permissions and a local
provider override; the test does not install from the Registry. Terraform
debug logging is disabled, unrelated environment options/credentials are
not forwarded, raw output is suppressed, and stdout/state are checked for
password markers and encoded authorization. The state contains the synthetic
fixture and provisioning username; still handle it privately. No state
or logs should be pasted into an issue or shared.

If apply fails, the harness preserves the state directory and does not
automatically retry or attempt uncertain destruction. If apply succeeds,
ordinary destroy is attempted even when post-apply plan fails. If deletion
or its confirmation fails, the state directory remains for maintainer
inspection. Do not remove state blindly or use `-replace` to retry uncertain
creation; use the existing owned identity and documented recovery path.
Never manually delete an unverified app or shared space. Once destroy and
its final no-op plan confirm cleanup, the isolated local fixture directory
is removed. Report only redacted exit codes and observed lifecycle results.
