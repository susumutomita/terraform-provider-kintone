# terraform-provider-kintone (community prototype)

Experimental, unofficial Terraform Plugin Framework provider for **an existing dedicated kintone tenant**. Not affiliated with Cybozu. Not published to the Terraform Registry.

## Current scope

`kintone_app` creates a preview app, updates its name/description and complete ordered app ACL, deploys the settings and waits for deployment. Refresh reads deployed settings to expose GUI drift. Import accepts an existing numeric app ID.

`kintone_space` creates a normal space from a template, defaults to private, reads its name/privacy/explicit members, and supports scoped updates. Deletion requires `delete_on_destroy = true` and an identity recorded by this resource at create time. Importing an existing space is not supported.

This is **not yet a complete TenkaCloud exercise**: record/field ACLs, participant provisioning, per-user grading and TenkaCloud integration are not implemented. Optional creation-only text fields and synthetic fixture records are experimental. No real kintone acceptance tests have been run.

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

This is an unofficial community prototype, not a Cybozu product or an endorsed integration. kintone is a Cybozu product; product names identify API compatibility only. No affiliation, partnership or transfer agreement is implied.

Source code is available under the MIT license. Dependencies retain their respective licenses; see THIRD_PARTY_NOTICES.md. This repository does not distribute the Terraform CLI or vendored dependency source/binaries.

No Terraform Registry release or signed binary distribution exists yet. `susumutomita/kintone` is the development source address. Before a release, add generated Registry documentation, signed release artifacts, supported platform verification and real-tenant acceptance tests. A future source-address change requires coordinated configuration and state migration; repository transfer alone does not migrate Registry consumers.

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

Phase 1 has local TLS mock and resource-state tests. Real kintone and complete app lifecycle are unverified. No production tenant should be used for testing.

## Managed app in a private space (phase 2)

The optional `managed_space_json` attribute of `kintone_app` opts in to the
new app initialization mode. Reference the identity of a space created by the
same Terraform configuration. The provider verifies tenant origin, space ID,
original thread, creator, privacy, and the provisioning user's administrative
membership before creation; the live app's placement and creator are checked
after deployment. See [examples/managed-app/main.tf](examples/managed-app/main.tf).
The legacy standalone app and its default preview protection are unchanged.

- `managed_fields_json`: ordered input array of objects with `type`, `code`,
  `label`, optional `required`, `unique` (text only), and `options` (ordered
  choice labels). Supported: SINGLE_LINE_TEXT, DROP_DOWN, RADIO_BUTTON,
  CHECK_BOX, MULTI_SELECT. RADIO_BUTTON defaults to the first configured option.
- `rights`: complete ordered deployed app ACL, as before. Its first entry must preserve the provisioning creator’s management access (and record read/add permission when initial records are requested).
- `record_rights_json`: ordered record permission array in the [API shape](https://kintone.dev/en/docs/kintone/rest-api/apps/settings/update-record-permissions/), including `filterCond`.
- `field_rights_json`: ordered field permission array in the [API shape](https://kintone.dev/en/docs/kintone/rest-api/apps/settings/update-field-permissions/).
- `managed_records_json`: synthetic records only; each field is an object with
  `value` (string, or array of strings for checkbox/multi-select).
- `pending_acl_json`: null or object with `kind` ("record" or "field") and
  `rights` (same array shape as above). This is saved **after** the single
  deployment and record readback; it must differ from the deployed ACL.
  It remains in preview, never published automatically.

Inputs are validated before creation. Each revision-changing call uses the
previous returned revision. A live app, fields, all three deployed ACL types,
records, and intentional pending ACL are read back. Existing state and IDs are
checkpointed after each acknowledged stage; on errors the provider stops rather
than blindly creating another app or inserting the roster twice. Unknown
outcomes and [Terraform's tainted-create semantics](https://developer.hashicorp.com/terraform/plugin/framework/resources/create) mean automatic recovery
after a failed creation is **not yet supported**. Inspect the preserved ID,
revision, stage and record IDs before retrying. Managed-app drift restoration
and parent-space cascade cleanup are the next phase; this phase does not
enable independent app deletion or relax the existing retain-on-destroy guard. Managed mode currently refuses even a forget/replacement, including when retain_on_destroy was set; that prevents a tainted instance from silently creating a second app. Parent-space cleanup is phase 3.
For a **positively inspected post-deployment checkpoint only**, the explicit
`allow_checkpoint_resume = true` opt-in permits recovery after a maintainer
has confirmed the recorded Terraform instance and resolved its taint.
Do not untaint an unverified instance. An uncertain record submission is
recoverable only when a declared unique text field identifies every expected
record and the entire configured roster can be positively read back.
The provider never inserts records or deploys settings during recovery. A
missing record, changed revision, unexpected pending edit, wrong identity,
or pre-deployment checkpoint is refused. Automatic next-apply recovery from
failed Create remains unresolved; Terraform Core plans replacement from a
null prior value for tainted instances, and the public app delete API has not
been established. A single apply after a failed creation cannot be guaranteed
without changing the lifecycle design. JavaScript is not supported in this phase. No real tenant has been tested;
the ordinary CI uses a local TLS fake and actual Terraform executable.
