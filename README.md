# terraform-provider-kintone (community prototype)

Experimental, unofficial Terraform Plugin Framework provider for **an existing dedicated kintone tenant**. Not affiliated with Cybozu. Not published to the Terraform Registry.

## Current scope

`kintone_app` creates a preview app, updates its name/description and complete ordered app ACL, deploys the settings and waits for deployment. Refresh reads deployed settings to expose GUI drift. Import accepts an existing numeric app ID.

`kintone_space` creates a normal space from a template, defaults to private, reads its name/privacy/explicit members, and supports scoped updates. Deletion requires `delete_on_destroy = true` and an identity recorded by this resource at create time. Importing an existing space is not supported.

This is **not yet a complete TenkaCloud exercise**: record/field ACLs, participant provisioning, per-user grading and TenkaCloud integration are not implemented. Optional creation-only text fields and synthetic fixture records are experimental. What was checked against real kintone is listed under the restoration notes below.

## Safety and ownership

- Use a dedicated test tenant, never a production app for initial testing. ACL writes replace the entire ACL; omitted principals may lose access. Include a named provisioning administrator with `app_editable = true` and keep break-glass administrative access.
- The provider authenticates as one user with `KINTONE_USERNAME` / `KINTONE_PASSWORD` using HTTPS. API tokens alone cannot create apps. OAuth, guest spaces, additional Basic authentication and MFA login flows are not implemented. Pass the password only through `KINTONE_PASSWORD`; the previous optional HCL password attribute is removed. Do not put passwords in `.tf` files, CLI arguments, logs or Git. Terraform state/plan files can contain sensitive information; secure them.
- App deployment publishes **all preview changes**, not only the fields managed by this provider. Updates fail if live and preview revisions differ. Do not edit preview settings concurrently; exact revisions guard writes/deploy, but there is no multi-request transaction or automatic rollback.
- Failed create retains the app ID in state after the server returns it. A network timeout during initial creation can still have an unknown outcome: inspect the tenant before retrying so you do not create duplicates. Failed configuration/deployment can leave pending drafts. Resolve the draft manually before retrying, or import the completed app.
- No public app deletion API is implemented. Destroy **fails by default**. Set `retain_on_destroy = true` and apply before destroy to intentionally forget it from state without any remote deletion. Permissions and data remain. This is NOT cleanup and not an automatic environment reset.
- App read errors, including access denied and not-found responses, preserve state instead of treating the app as deleted. Space ownership is bound to the creating tenant, user, ID and original thread; ambiguous identity or permission errors retain state rather than proceeding. A read returning HTTP 404 by itself does not establish absence; state is retained. Only after an acknowledged delete of a verified identity does the mock accept a subsequent structured 404 as supporting evidence. The real service’s missing-space response still requires maintainer validation.
- Space deletion is deliberately opt-in. A disposable space can contain apps; deleting it can also remove those apps. Do not move existing apps into a provider-managed exercise space. App placement and per-app cleanup verification are not implemented yet.
- The provider never provisions a contract/tenant or installs software on kintone. Confirm applicable developer-license/education usage terms with Cybozu before training use.

## Local development

```sh
go mod download
go test -race ./...
go vet ./...
go build -o bin/terraform-provider-kintone .
```

Use Terraform's `dev_overrides` in a **project-local** CLI config file (do not change global configuration). Example, replace the absolute path with this checkout:

```hcl
provider_installation {
  dev_overrides {
    "susumutomita/kintone" = "/absolute/path/terraform-provider-kintone/bin"
  }
  direct {}
}
```

Set `TF_CLI_CONFIG_FILE` to that file. `terraform init` is not needed for this local dev override; no registry package exists. Run `terraform validate` and inspect `terraform plan` first. **Do not apply the example without permission to modify the specific tenant.** Set the three KINTONE_* environment variables in your own authorized environment. The repository includes no credentials or remote state.

```sh
terraform import kintone_app.exercise 123
```

A GUI change can be inspected using `terraform plan`; applying the original config intentionally restores the desired ACL, so do not automatically apply during a learner's exercise. Grading is a separate read-only operation and is not implemented here.

## Source contracts

- [Create preview app](https://cybozu.dev/ja/kintone/docs/rest-api/apps/add-app/)
- [Get app settings](https://cybozu.dev/ja/kintone/docs/rest-api/apps/settings/get-general-settings/)
- [Update app settings](https://cybozu.dev/ja/kintone/docs/rest-api/apps/settings/update-general-settings/)
- [Get app ACL](https://cybozu.dev/ja/kintone/docs/rest-api/apps/settings/get-app-permissions/)
- [Update app ACL](https://cybozu.dev/ja/kintone/docs/rest-api/apps/settings/update-app-permissions/)
- [Deploy](https://cybozu.dev/ja/kintone/docs/rest-api/apps/settings/deploy-app-settings/)
- [Deployment status](https://cybozu.dev/ja/kintone/docs/rest-api/apps/settings/get-app-deploy-status/)
- [Terraform Plugin Framework](https://developer.hashicorp.com/terraform/plugin/framework)

The implementation follows these reference contracts. Tests use a fake HTTP server; passing tests establish local behavior, not real-tenant compatibility.

## 検証状況と未検証事項

ローカルで `go test -race ./...`、`go vet ./...`、ビルド、Terraform 1.14.8 の `validate` とダミー認証による `plan -refresh=false` を確認済みです。HTTP は TLS モックで検証しました。実 kintone への `apply`、受入テスト、研修運用は未検証です。

kintone は説明文を HTML として返します。文字列の正規化による永続差分がないか、実テナントで確認が必要です。最初の実験では説明文を空文字にしてください。

ローカルの `retain_on_destroy` だけの変更はリモート更新を行いません。`include_subs=true` は ORGANIZATION に限定しています。

## Distribution and license

[Linux ZIP packaging and filesystem mirror](docs/release-packages.md) describes the maintainer-only draft release workflow and its local verification.

This is an unofficial community prototype, not a Cybozu product or an endorsed integration. kintone is a Cybozu product; product names identify API compatibility only. No affiliation, partnership or transfer agreement is implied.

Source code is available under the MIT license. Dependencies retain their respective licenses; see THIRD_PARTY_NOTICES.md. This repository does not distribute the Terraform CLI or vendored dependency source/binaries.

The provider is not in the Terraform Registry. GitHub Releases hold unsigned Linux packages for a [local mirror](docs/release-packages.md). `susumutomita/kintone` is the development source address. Before a Registry release, add generated Registry documentation, signed artifacts and supported platform verification. A future source-address change requires coordinated configuration and state migration; repository transfer alone does not migrate Registry consumers.

## Pending settings and concurrency

The official [ACL update documentation](https://cybozu.dev/ja/kintone/docs/rest-api/apps/settings/update-app-permissions/) warns that writing the live app ACL can publish all preview settings. This provider does **not** use the live ACL PUT: the HTTP client rejects live app-settings mutations. A separate, narrowly allowlisted `POST /k/v1/records.json` primitive exists for synthetic fixture creation; it cannot update ACLs.

For an existing app, the exact flow is:

1. Read preview and live general-settings revisions; stop without writes if they differ.
2. PUT preview general settings with the preview revision.
3. PUT preview ACL with the revision returned by step 2.
4. POST preview deployment with the revision returned by step 3, then poll status.

A revision conflict at any write stops the operation. There is no automatic retry with a newer revision, unguarded revision `-1`, live-ACL shortcut, or automatic revert. A conflict or error after step 2 may leave this provider's partial changes in the preview. Inspect and reconcile them manually; retrying must not publish someone else's changes.

These are optimistic concurrency safeguards, not an exclusive lock or transactional rollback. Fresh creation skips the live comparison because no deployed app exists; nobody else may edit that newly created preview before initial configuration. Existing/imported production apps remain unsuitable for this prototype until real-tenant acceptance covers revision behavior, concurrent UI edits and asynchronous deployment. Mock tests simulate those contracts; they cannot establish the service's real behavior.

## Fixture groundwork

`kintone_app` accepts optional creation-only `initial_fields_json` and `initial_records_json`. The initialization flow carries the creation revision through field addition, settings, ACL and deployment, waits for success, inserts fixtures once, then reads the returned record IDs back to verify every supplied field value. See [exercise-fixtures.md](docs/exercise-fixtures.md) and `examples/main.tf`.

These are **initialization inputs**, not continuously managed fields/records. Refresh does not detect fixture or form drift, and update never reseeds. Changing either input requires resource replacement; default destroy protection blocks it. Even whitespace-only JSON changes can request replacement. `initial_stage` and `initial_record_ids_json` are recovery metadata, not live health or a current data inventory.

Checkpoints update the resource response state, which Terraform receives when the operation returns. They are **not a durable write-ahead log**: a provider/process crash can lose IDs before Terraform stores them. Do not retry blindly. A normal returned error preserves the latest available IDs/stage, but failed creation may be tainted and require manual reconciliation. No automatic resume, rollback, or cleanup exists. Sensitive display of initial records does not encrypt Terraform state; use synthetic data only.

## Disposable space (first phase)

A template and provisioning user already existing in the dedicated tenant are required. The provisioning user must be explicitly included as a space administrator. Each space member specifies both `is_admin` and `include_subs` explicitly. The provider does not delete or import spaces it did not create.

See `examples/space/main.tf` for a generic configuration with deletion opt-in. Read-back verifies the space and membership on creation and update. A failure to verify deletion retains the recorded ID so the next destroy can retry; an incomplete creation without a verified identity is retained for manual inspection. Template replacement requires deletion opt-in before destroying the old space. If a prior delete may have succeeded but visibility is lost, inspect the recorded space rather than automatically treating it as gone. Deletion removes the space from active use; the vendor may retain recoverable spaces for up to 14 days. The maintainer should verify the disposable private space's status and sanitized vendor error code before deletion, when unreadable, and after acknowledged deletion. Never use the published-app summary alone to infer that a space contains no other apps.

- [Create space from template](https://kintone.dev/en/docs/kintone/rest-api/spaces/add-space-from-template/)
- [Get space](https://kintone.dev/en/docs/kintone/rest-api/spaces/get-space/)
- [Update space](https://kintone.dev/en/docs/kintone/rest-api/spaces/update-space/)
- [Space members](https://kintone.dev/en/docs/kintone/rest-api/spaces/get-space-members/)
- [Delete space](https://cybozu.dev/ja/kintone/docs/rest-api/spaces/delete-space/)

Phase 1 has local TLS mock and resource-state tests. An existing app managed this way was not checked against real kintone. No production tenant should be used for testing.

## Managed app in a private space (phase 2)

The approved lifecycle separates app identity creation from initialization.
Use `kintone_space.app_name` for the optional **one** app in a newly created,
private, explicitly disposable space (`delete_on_destroy = true`).
The space resource owns the app's creation and deletion boundary; it preserves
the acknowledged app ID and initial preview metadata/revision in
`app_reference_json`. Reference that computed value from the existing
`kintone_app.managed_app_json`, which now initializes/configures that app
without creating another app. This explicitly differs from the original
single-resource plan in Issue #5; Terraform Core can taint a failed Create
and replace the configuration resource without discarding the space-owned
app identity. See [examples/managed-app/main.tf](examples/managed-app/main.tf).
The earlier draft-only managed_space_json and allow_checkpoint_resume
attributes are replaced; they were never released. The default standalone
app and ordinary space mode are unchanged. An owned-app space must remain private; a request to make it public is rejected before any remote write. Explicitly disabling deletion later remains possible and prevents destruction.

- `managed_fields_json`: ordered array of objects with `type`, `code`,
  `label`, optional `required`, `unique` (text only), and `options` (ordered
  choice labels). SINGLE_LINE_TEXT, DROP_DOWN, RADIO_BUTTON, CHECK_BOX and
  MULTI_SELECT. Radio defaults to the first configured choice.
- `rights`: complete ordered deployed app ACL. First entry must preserve the
  provisioning creator’s management access and initial record read/add rights.
- `record_rights_json`: ordered [record ACL](https://kintone.dev/en/docs/kintone/rest-api/apps/settings/update-record-permissions/) including filterCond.
- `field_rights_json`: ordered [field ACL](https://kintone.dev/en/docs/kintone/rest-api/apps/settings/update-field-permissions/).
- `managed_records_json`: synthetic records only, each field object has a
  `value` string or string array for checkbox/multi-select. A configured
  unique text key on every record is required for retry without duplicates.
- `desktop_js_json`: ordered list of [JavaScript files](https://kintone.dev/en/docs/kintone/rest-api/apps/settings/update-customization/),
  each with a `name` ending in `.js` and its `content` (at most 30 files of
  512 KiB). It is the app's complete customization, for all users on desktop.
  The provisioning user must be a kintone administrator to change it. Contents
  are in the state and readable by every user of the app, so never put a
  secret there. All of it lives in `internal/kintone/customization.go`.
- `pending_acl_json`: null or object with `kind` ("record" or "field") and
  `rights`. It is saved last and never automatically deployed.

Normal setup is one Terraform apply. A failed configuration retains the
separate space-owned app identity. The next apply retries configuration on
that identity, not app creation. The provider recognizes the exact known
prefix of initial settings/fields/ACLs using readback and revision, avoids
repeating completed writes and recognizes an already deployed app. A
positively matched roster is reused; an empty returned roster may submit the
initial atomic insert, and a unique field prevents duplicate keys. Partial
or nonmatching data is refused. The provider refuses unfamiliar preview
settings/revisions, not knowingly publishing unrelated edits.

One destroy drops the configuration state (no remote app deletion), then the
owning space deletes its created private space and confirms both known app
and space disappear. If deletion was acknowledged but confirmation fails,
that acknowledgement and the IDs stay in state for another destroy. A
positively observed unrelated app vetoes deletion. An empty visible app list
does not prove absence of unpublished or hidden apps: the dedicated template
and space must contain no unrelated/imported apps. Never use the managed mode
for a shared or previously imported space.

**Conservative stop cases.** A lost or invalid response from space or app
creation (or failure to establish an initial preview baseline) remains an
uncertain identity in the parent state. Terraform does not automatically
drop or replace it, including on destroy. Ask the maintainer to inspect the
recorded space/app IDs, exact origin and creation history; only after
independent confirmation and cleanup should the maintainer reconcile the
state and start a new disposable space. Do not blindly remove state, import
an existing app, or retry an uncertain create. A revision sequence that
does not match one revision per recognized write, or unknown pending edits
before the first deployment, also stops. A lost deployment response does
not: the next apply waits until no deployment is running, and submits the
same revision again only if the app is still not live and the whole preview
reads back as the configured one. Verify response/visibility semantics against real
kintone before enabling this on a rehearsal tenant. A failed parent delete
without acknowledgement and an ambiguous 404 likewise require inspection.

## Restore a dedicated exercise app after play (phase 3)

Set `restore_after_play = true` on the managed app configuration resource.
The default remains false (no post-play restoration). The example enables
this opt-in. Stop the exercise and participant writes before applying again.
It declares the complete disposable synthetic roster, not merely a subset.
The provisioning principal must retain direct app record edit/delete
permissions, direct view/edit/delete in every configured deployed record ACL
including an unconditional fallback, and direct write in every configured
field ACL. A unique text key identifies each record.

A subsequent ordinary plan reports drift categories; apply restores the
declared deployed name/description, three ACL types and JavaScript, then reconciles
the visible roster by unique key. It updates/deletes only exact observed
record IDs and revisions in the verified owned app, inserts missing keys,
and restores the intentional pending ACL last. An empty list removes every
visible record. Rows to remove go first, so that their unique values are
free. Preview-only repairs never deploy.

Settings that somebody saved without updating the app are never published.
When the preview holds changes to fields or other settings, or more saved
revisions than its visible differences explain, they are discarded first with
[`revert`](https://kintone.dev/en/docs/kintone/rest-api/apps/deploy-app-settings/),
and the preview must read back equal to the live app. It refuses deployed
field changes, ownership mismatch, duplicate keys, incomplete readback and
rosters exceeding 100 visible records.
Already deployed unrelated settings are preserved. Managed field schema
changes are not restored. To avoid deleting actual participant data, use this
mode only for dedicated disposable synthetic exercises. The total count is
visibility-scoped; it does not prove there are no records hidden from the
provisioning principal. Confirm effective live privileges before resetting in
a real rehearsal tenant; never use this mode for shared apps or customer data.

A blocked restoration reports a warning and a drift difference in plan;
apply refuses before any restorative write. This is not a successful reset.
A previously known app that is now not visible is not recreated. If its
dedicated parent is still positively verified, destroy may proceed only
through the normal parent-owned cascade and inventory checks; a moved app
or unverified parent stops. A 404 alone does not prove absence.

A failed restoration retains the owned identity. An uncertain submitted
deployment is settled by the next apply: it waits while one is running, goes
on if the live app reads back as the recorded revision, and submits that
revision again only if the preview is still exactly the same.
Mock tests and ordinary
Terraform CLI acceptance test the local contract only. Checked against real
kintone on 2027-01-02, with Terraform 1.14.3: creation of a private space and
its app with JavaScript, an empty plan afterwards, restoration after deployed
permission changes, a deleted record and saved drafts, and destruction of the
space together with its app. A user who is not a member of the private space
cannot read the app, even when everyone may view it. Not checked against real
kintone: an interrupted or failed run, and JavaScript as it shows on the
screen.

## Maintainer-only real tenant acceptance

See [the opt-in acceptance guide](docs/maintainer-acceptance.md). Normal
tests use the same fixture on a synthetic loopback server; only an
authorized maintainer may opt in to the real tenant test. No credentials
or real tenant results are included in the repository.
