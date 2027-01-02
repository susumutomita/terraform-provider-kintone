package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The same real Terraform executable and TLS fake cover normal apply, failed
// config replacement/retry, unknown identity, and parent-owned destruction.
func TestTerraformManagedAppCLI(t *testing.T) {
	cases := []struct {
		name, fail                                       string
		after                                            bool
		deleteManually, failDelete, failConfirm, foreign bool
	}{
		{name: "success"},
		{name: "maintainer_synthetic_fixture"},
		{name: "restore_deployed_and_roster"},
		{name: "restore_pending_only"},
		{name: "restore_unrelated_preview_discarded"},
		{name: "restore_deployed_with_saved_draft"},
		{name: "restore_moved_app_refused"},
		{name: "restore_app_deleted_first"},
		{name: "restore_parent_unverified"},
		{name: "restore_deploy_processing"},
		{name: "restore_deploy_lost"},
		{name: "restore_enable_after_play"},
		{name: "owned_private_change_refused"},
		{name: "owned_delete_opt_out"},
		{name: "field_failure", fail: "fields", after: true},
		{name: "settings_failure", fail: "settings", after: true},
		{name: "javascript_failure", fail: "javascript", after: true},
		{name: "javascript_upload_rejected", fail: "upload"},
		{name: "app_acl_failure", fail: "app_acl", after: true},
		{name: "record_acl_failure", fail: "record_acl", after: true},
		{name: "field_acl_rejected", fail: "field_acl", after: false},
		{name: "field_acl_response_lost", fail: "field_acl", after: true},
		{name: "field_acl_lost_confirmed_cancel", fail: "field_acl_confirmed", after: true},
		{name: "deploy_rejected", fail: "deploy", after: false},
		{name: "deploy_response_lost", fail: "deploy", after: true},
		{name: "deploy_poll_failure", fail: "deploy_poll"},
		{name: "record_response_lost", fail: "records", after: true},
		{name: "record_rejected", fail: "records", after: false},
		{name: "record_readback_failure", fail: "record_readback"},
		{name: "pending_response_lost", fail: "pending", after: true},
		{name: "app_identity_unknown", fail: "app_create", after: true},
		{name: "space_identity_unknown", fail: "space_create", after: true},
		{name: "app_deleted_first", deleteManually: true},
		{name: "space_delete_failure", failDelete: true},
		{name: "delete_confirmation_failure", failConfirm: true},
		{name: "unrelated_app_refused", foreign: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runManagedLifecycle(t, tc.fail, tc.after, tc.deleteManually, tc.failDelete, tc.failConfirm, tc.foreign)
		})
	}
}
func runManagedLifecycle(t *testing.T, failure string, after, deleteManually, failDelete, failConfirm, foreign bool) {
	t.Helper()
	terraform, provider := os.Getenv("KINTONE_TEST_TERRAFORM"), os.Getenv("KINTONE_TEST_PROVIDER")
	if terraform == "" || provider == "" {
		t.Skip("local executables not supplied")
	}
	terraform, _ = filepath.Abs(terraform)
	provider, _ = filepath.Abs(provider)
	var mu sync.Mutex
	var space map[string]any
	var appExists, deployed, failed, confirmFailed, deleted bool
	var revision, liveRevision, spaceCreates, appCreates, deploys, inserts, deletes int
	var name, description, liveName, liveDescription string
	fields, liveFields := json.RawMessage(`{}`), json.RawMessage(`{}`)
	var records []map[string]struct{ Value json.RawMessage }
	maintainerFixture := strings.HasSuffix(t.Name(), "/maintainer_synthetic_fixture")
	restore := strings.Contains(t.Name(), "/restore_") || maintainerFixture
	var recordIDs, recordRevisions []string
	var updates, recordDeletes, writes int
	var unrelatedPending, movedApp, parentUnverified bool
	var restoreDeployPolls, reverts int
	files := map[string]*mockFile{}
	var scripts, liveScripts []string
	preview, live := map[string]json.RawMessage{"app": json.RawMessage(`[]`), "record": json.RawMessage(`[]`), "field": json.RawMessage(`[]`)}, map[string]json.RawMessage{}
	deploymentStatus := ""
	const password = "SYNTHETIC_MANAGED_TEST_MARKER"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		notVisible := func() { w.WriteHeader(404); reply(map[string]string{"code": "MOCK_NOT_VISIBLE"}) }
		fail := func(stage string, when bool) bool {
			target := failure
			if failure == "field_acl_confirmed" {
				target = "field_acl"
			}
			if stage != target || after != when || failed {
				return false
			}
			failed = true
			if failure == "field_acl_confirmed" {
				// API positively reports a cancelled/unsuccessful deployment; unlike
				// an empty status this permits the exact revision deployment retry.
				deploymentStatus = "CANCEL"
			}
			w.WriteHeader(503)
			reply(map[string]string{"code": password, "message": password})
			return true
		}
		if r.Header.Get("X-Cybozu-Authorization") != base64.StdEncoding.EncodeToString([]byte("operator:"+password)) {
			w.WriteHeader(401)
			return
		}
		var body map[string]json.RawMessage
		if r.URL.Path == "/k/v1/file.json" {
			if r.Method == "GET" {
				key := r.URL.Query().Get("fileKey")
				if files[key] == nil {
					notVisible()
					return
				}
				_, _ = w.Write(files[key].content)
				return
			}
			if fail("upload", false) {
				return
			}
			f, header, err := r.FormFile("file")
			if err != nil {
				t.Error("invalid upload")
				w.WriteHeader(400)
				return
			}
			content, _ := io.ReadAll(f)
			key := "upload-" + strconv.Itoa(len(files))
			files[key] = &mockFile{header.Filename, content}
			reply(map[string]string{"fileKey": key})
			return
		}
		if r.Method != "GET" {
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("invalid request")
				w.WriteHeader(400)
				return
			}
		}
		next := func(stage string) {
			var got string
			_ = json.Unmarshal(body["revision"], &got)
			if got != strconv.Itoa(revision) {
				t.Errorf("revision mismatch %s != %d", got, revision)
			}
			revision++
			if fail(stage, true) {
				return
			}
			reply(map[string]string{"revision": strconv.Itoa(revision)})
		}
		key := r.Method + " " + r.URL.Path
		if r.Method != "GET" {
			writes++
		}
		switch key {
		case "POST /k/v1/template/space.json":
			if fail("space_create", false) {
				return
			}
			spaceCreates++
			if space != nil {
				t.Error("duplicate space")
			}
			if json.Unmarshal(mustJSON(body), &space) != nil {
				t.Error("invalid space")
			}
			space["id"] = "20"
			space["defaultThread"] = "30"
			space["creator"] = map[string]string{"code": "operator"}
			if fail("space_create", true) {
				return
			}
			reply(map[string]string{"id": "20"})
		case "GET /k/v1/space.json":
			if deleted && failConfirm && !confirmFailed {
				confirmFailed = true
				w.WriteHeader(503)
				reply(map[string]string{"code": "MOCK_CONFIRM"})
				return
			}
			if space == nil {
				notVisible()
				return
			}
			attached := []map[string]string{}
			if appExists && deployed {
				attached = append(attached, map[string]string{"appId": "42"})
			}
			if foreign && deployed {
				attached = append(attached, map[string]string{"appId": "99"})
			}
			space["attachedApps"] = attached
			if parentUnverified {
				space["creator"] = map[string]string{"code": "other"}
			}
			reply(space)
		case "GET /k/v1/space/members.json":
			if space == nil {
				notVisible()
				return
			}
			reply(map[string]any{"members": space["members"]})
		case "POST /k/v1/preview/app.json":
			if fail("app_create", false) {
				return
			}
			appCreates++
			if appExists || string(body["space"]) != "20" || string(body["thread"]) != "30" {
				t.Error("app creation outside scope or repeated")
			}
			appExists = true
			_ = json.Unmarshal(body["name"], &name)
			description = ""
			if fail("app_create", true) {
				return
			}
			reply(map[string]string{"app": "42", "revision": "0"})
		case "POST /k/v1/preview/app/form/fields.json":
			if fail("fields", false) {
				return
			}
			fields = body["properties"]
			next("fields")
		case "PUT /k/v1/preview/app/settings.json":
			if fail("settings", false) {
				return
			}
			_ = json.Unmarshal(body["name"], &name)
			_ = json.Unmarshal(body["description"], &description)
			next("settings")
		case "PUT /k/v1/preview/app/customize.json":
			if fail("javascript", false) {
				return
			}
			var side struct {
				JS []struct {
					File struct{ FileKey string }
				}
			}
			if string(body["scope"]) != `"ALL"` || json.Unmarshal(body["desktop"], &side) != nil {
				t.Error("invalid customization")
			}
			scripts = nil
			for _, f := range side.JS {
				// kintone hands out another key for an attached file.
				attached := "attached-" + strconv.Itoa(len(files))
				files[attached] = files[f.File.FileKey]
				scripts = append(scripts, attached)
			}
			next("javascript")
		case "GET /k/v1/app/customize.json", "GET /k/v1/preview/app/customize.json":
			shown, rev := scripts, revision
			if r.URL.Path == "/k/v1/app/customize.json" {
				shown, rev = liveScripts, liveRevision
				if !deployed {
					notVisible()
					return
				}
			}
			if !appExists {
				notVisible()
				return
			}
			js := []any{}
			for _, key := range shown {
				js = append(js, map[string]any{"type": "FILE", "file": map[string]string{"fileKey": key, "name": files[key].name}})
			}
			none := map[string]any{"js": []any{}, "css": []any{}}
			reply(map[string]any{"scope": "ALL", "desktop": map[string]any{"js": js, "css": []any{}}, "mobile": none, "revision": strconv.Itoa(rev)})
		case "PUT /k/v1/preview/app/acl.json", "PUT /k/v1/preview/record/acl.json", "PUT /k/v1/preview/field/acl.json":
			kind := strings.Split(r.URL.Path, "/")[4]
			stage := kind + "_acl"
			if deployed {
				stage = "pending"
			}
			if fail(stage, false) {
				return
			}
			if strings.Contains(string(body["rights"]), `category = `) {
				// A drop-down takes only "in" and "not in" in a condition.
				w.WriteHeader(400)
				reply(map[string]string{"code": "GAIA_IQ03"})
				return
			}
			preview[kind] = body["rights"]
			next(stage)
		case "POST /k/v1/preview/app/deploy.json":
			if string(body["revert"]) == "true" {
				reverts++
				name, description, fields, scripts = liveName, liveDescription, liveFields, liveScripts
				for k, v := range live {
					preview[k] = v
				}
				unrelatedPending = false
				revision = liveRevision
				reply(map[string]any{})
				return
			}
			if failure == "deploy" && !after && !failed {
				deploymentStatus = "FAIL"
				if fail("deploy", false) {
					return
				}
			}
			deploys++
			if deploys == 2 && (strings.HasSuffix(t.Name(), "restore_deploy_processing") || strings.HasSuffix(t.Name(), "restore_deploy_lost")) {
				deploymentStatus = ""
				if strings.HasSuffix(t.Name(), "restore_deploy_processing") {
					deploymentStatus = "PROCESSING"
				}
				w.WriteHeader(503)
				reply(map[string]string{"code": "MOCK_RESPONSE_LOST"})
				return
			}
			if !restore && deploys != 1 {
				t.Error("deployment repeated")
			}
			liveRevision = revision
			liveName = name
			liveDescription = description
			liveFields, liveScripts = fields, scripts
			for k, v := range preview {
				live[k] = v
			}
			deployed = true
			deploymentStatus = "SUCCESS"
			if fail("deploy", true) {
				return
			}
			reply(map[string]any{})
		case "GET /k/v1/preview/app/deploy.json":
			if deployed && fail("deploy_poll", false) {
				return
			}
			a := []map[string]string{}
			if deploymentStatus == "PROCESSING" && deploys == 2 {
				restoreDeployPolls++
				if restoreDeployPolls >= 2 {
					liveRevision = revision
					liveName, liveDescription = name, description
					liveFields, liveScripts = fields, scripts
					for k, v := range preview {
						live[k] = v
					}
					deploymentStatus = "SUCCESS"
				}
			}
			if deploymentStatus != "" {
				a = append(a, map[string]string{"app": "42", "status": deploymentStatus})
			}
			reply(map[string]any{"apps": a})
		case "GET /k/v1/app.json":
			if !appExists || !deployed {
				notVisible()
				return
			}
			spaceID := "20"
			if movedApp {
				spaceID = "98"
			}
			reply(map[string]any{"appId": "42", "spaceId": spaceID, "threadId": "30", "creator": map[string]string{"code": "operator"}})
		case "GET /k/v1/app/settings.json":
			if !appExists || !deployed {
				notVisible()
				return
			}
			reply(map[string]any{"name": liveName, "description": liveDescription, "titleField": mockTitleField(liveFields), "revision": strconv.Itoa(liveRevision)})
		case "GET /k/v1/preview/app/settings.json":
			if !appExists {
				notVisible()
				return
			}
			settings := map[string]any{"name": name, "description": description, "titleField": mockTitleField(fields), "revision": strconv.Itoa(revision)}
			if unrelatedPending {
				settings["theme"] = "changed"
			}
			reply(settings)
		case "GET /k/v1/app/acl.json", "GET /k/v1/record/acl.json", "GET /k/v1/field/acl.json":
			if !deployed || !appExists {
				notVisible()
				return
			}
			kind := strings.Split(r.URL.Path, "/")[3]
			reply(map[string]any{"rights": mockWithEveryone(t, kind, live[kind]), "revision": strconv.Itoa(liveRevision)})
		case "GET /k/v1/preview/app/acl.json", "GET /k/v1/preview/record/acl.json", "GET /k/v1/preview/field/acl.json":
			if !appExists {
				notVisible()
				return
			}
			kind := strings.Split(r.URL.Path, "/")[4]
			reply(map[string]any{"rights": mockWithEveryone(t, kind, preview[kind]), "revision": strconv.Itoa(revision)})
		case "GET /k/v1/preview/app/form/fields.json":
			if !appExists {
				notVisible()
				return
			}
			reply(map[string]any{"properties": fields, "revision": strconv.Itoa(revision)})
		case "GET /k/v1/app/form/fields.json":
			if !deployed || !appExists {
				notVisible()
				return
			}
			reply(map[string]any{"properties": liveFields, "revision": strconv.Itoa(liveRevision)})
		case "POST /k/v1/records.json":
			if fail("records", false) {
				return
			}
			inserts++
			if !restore && len(records) != 0 {
				t.Error("duplicate roster")
			}
			var newRecords []map[string]struct{ Value json.RawMessage }
			if json.Unmarshal(body["records"], &newRecords) != nil || len(newRecords) == 0 || (!restore && len(newRecords) != 1) {
				t.Error("invalid record request")
			}
			ids, revs := []string{}, []string{}
			for i, rec := range newRecords {
				id := strconv.Itoa(10 + inserts*10 + i)
				if !restore {
					id = "11"
				}
				records = append(records, rec)
				recordIDs = append(recordIDs, id)
				recordRevisions = append(recordRevisions, "1")
				ids, revs = append(ids, id), append(revs, "1")
			}
			if fail("records", true) {
				return
			}
			reply(map[string][]string{"ids": ids, "revisions": revs})
		case "PUT /k/v1/records.json":
			var changes []struct {
				ID, Revision string
				Record       map[string]struct{ Value json.RawMessage }
			}
			if !restore || json.Unmarshal(body["records"], &changes) != nil || len(changes) != 1 || changes[0].ID != "20" || changes[0].Revision != "2" {
				t.Error("invalid roster update")
				w.WriteHeader(400)
				return
			}
			updates++
			for code, v := range changes[0].Record {
				records[0][code] = v
			}
			recordRevisions[0] = "3"
			reply(map[string]any{"records": []map[string]string{{"id": "20", "revision": "3"}}})
		case "DELETE /k/v1/records.json":
			if !restore || string(body["ids"]) != `["99"]` || string(body["revisions"]) != `["3"]` {
				t.Error("invalid roster deletion")
				w.WriteHeader(400)
				return
			}
			recordDeletes++
			for i, id := range recordIDs {
				if id == "99" {
					records = append(records[:i], records[i+1:]...)
					recordIDs = append(recordIDs[:i], recordIDs[i+1:]...)
					recordRevisions = append(recordRevisions[:i], recordRevisions[i+1:]...)
					break
				}
			}
			reply(map[string]any{})
		case "GET /k/v1/records.json":
			q := r.URL.Query().Get("query")
			if q == "$id in (11) limit 100" && fail("record_readback", false) {
				return
			}
			if !restore && q != "$id in (11) limit 100" && q != "limit 2" {
				t.Error("unexpected roster query")
			}
			rows := []any{}
			for i, rec := range records {
				row := map[string]any{"$id": map[string]string{"value": recordIDs[i]}, "$revision": map[string]string{"value": recordRevisions[i]}}
				for code, typ := range map[string]string{"title": "SINGLE_LINE_TEXT", "category": "DROP_DOWN", "tags": "CHECK_BOX"} {
					row[code] = map[string]any{"type": typ, "value": rec[code].Value}
				}
				rows = append(rows, row)
			}
			reply(map[string]any{"records": rows, "totalCount": strconv.Itoa(len(rows))})
		case "DELETE /k/v1/space.json":
			deletes++
			if failDelete && deletes == 1 {
				w.WriteHeader(403)
				reply(map[string]string{"code": "MOCK_DENIED"})
				return
			}
			if space == nil || string(body["id"]) != `"20"` {
				t.Error("unexpected space deletion")
			}
			space = nil
			appExists = false
			deployed = false
			deleted = true
			reply(map[string]any{})
		default:
			t.Errorf("unexpected request %s", key)
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	put := func(n string, b []byte) {
		if e := os.WriteFile(filepath.Join(dir, n), b, 0600); e != nil {
			t.Fatal(e)
		}
	}
	put("cert.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	put("terraform.rc", []byte(fmt.Sprintf("provider_installation {\n dev_overrides {\n \"susumutomita/kintone\" = %q\n }\n direct {}\n}\n", filepath.Dir(provider))))
	config := `
terraform {
 required_providers {
  kintone = { source = "susumutomita/kintone" }
 }
}
provider "kintone" {}
resource "kintone_space" "fixture" {
 template_id = "10"
 name = "Fixture space"
 app_name = "Fixture app"
 delete_on_destroy = true
 members = [{
  entity_type = "USER"
  entity_code = "operator"
  is_admin = true
  include_subs = false
 }]
}
resource "kintone_app" "fixture" {
 name = "Fixture app"
 description = "Synthetic"
 managed_app_json = kintone_space.fixture.app_reference_json
 rights = [{
  entity_type = "USER"
  entity_code = "operator"
  include_subs = false
  app_editable = true
  record_viewable = true
  record_addable = true
  record_editable = true
  record_deletable = true
  record_importable = false
  record_exportable = false
 }]
 managed_fields_json = jsonencode([
  {type="SINGLE_LINE_TEXT",code="title",label="Title",required=true,unique=true},
  {type="DROP_DOWN",code="category",label="Category",options=["one","two"]},
  {type="CHECK_BOX",code="tags",label="Tags",options=["a","b"]}
 ])
 managed_records_json = jsonencode([{title={value="sample"},category={value="one"},tags={value=["a"]}}])
 desktop_js_json = jsonencode([{name="lib.js",content="var a = 1;"},{name="panel.js",content="// ${kintone_space.fixture.id}\nalert(a);"}])
 record_rights_json = jsonencode([{filterCond="category in (\"one\")",entities=[{entity={type="USER",code="operator"},viewable=true,editable=true}]}])
 field_rights_json = jsonencode([{code="title",entities=[{entity={type="USER",code="operator"},accessibility="WRITE"}]}])
 pending_acl_json = jsonencode({kind="record",rights=[{filterCond="category in (\"two\")",entities=[{entity={type="USER",code="operator"},viewable=true}]}]})
}
`
	if restore {
		config = strings.Replace(config, "managed_app_json =", "restore_after_play = true\n managed_app_json =", 1)
		config = strings.Replace(config, `managed_records_json = jsonencode([{title={value="sample"},category={value="one"},tags={value=["a"]}}])`, `managed_records_json = jsonencode([{title={value="sample"},category={value="one"},tags={value=["a"]}}, {title={value="second"},category={value="two"},tags={value=["b"]}}])`, 1)
		config = strings.Replace(config, `viewable=true,editable=true}]}])`, `viewable=true,editable=true,deletable=true}]}, {filterCond="",entities=[{entity={type="USER",code="operator"},viewable=true,editable=true,deletable=true}]}])`, 1)
	}
	if maintainerFixture {
		put("terraform.rc", maintainerCLIConfig(filepath.Dir(provider)))
		put("main.tf.json", maintainerFixtureJSON(t, "operator", "10", "TC-PROVIDER-ACCEPT-SYNTHETIC"))
	} else if strings.HasSuffix(t.Name(), "restore_enable_after_play") {
		put("main.tf", []byte(strings.Replace(config, "restore_after_play = true", "restore_after_play = false", 1)))
	} else {
		put("main.tf", []byte(config))
	}
	run := func(want int, args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, terraform, append([]string{args[0], "-no-color"}, args[1:]...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "TF_CLI_CONFIG_FILE="+filepath.Join(dir, "terraform.rc"), "TF_LOG=TRACE", "TF_LOG_PATH="+filepath.Join(dir, "trace.log"), "TF_INPUT=0", "TF_IN_AUTOMATION=1", "CHECKPOINT_DISABLE=1", "KINTONE_BASE_URL="+server.URL, "KINTONE_USERNAME=operator", "KINTONE_PASSWORD="+password, "SSL_CERT_FILE="+filepath.Join(dir, "cert.pem"))
		output, e := cmd.CombinedOutput()
		verify := func(b []byte) {
			if strings.Contains(string(b), password) || strings.Contains(string(b), base64.StdEncoding.EncodeToString([]byte("operator:"+password))) {
				t.Fatal("credential marker leaked")
			}
		}
		verify(output)
		for _, n := range []string{"trace.log", "terraform.tfstate", "terraform.tfstate.backup"} {
			b, e := os.ReadFile(filepath.Join(dir, n))
			if e == nil {
				verify(b)
			} else if !os.IsNotExist(e) {
				t.Fatal(e)
			}
		}
		code := 0
		if e != nil {
			if v, ok := e.(*exec.ExitError); ok {
				code = v.ExitCode()
			} else {
				t.Fatal(e)
			}
		}
		if code != want {
			t.Fatalf("Terraform %s exit %d want %d: %s", args[0], code, want, output)
		}
	}
	if failure != "" {
		run(1, "apply", "-auto-approve")
		// Identity must remain in the parent Terraform state, including an
		// explicit uncertain sentinel when a creation response is lost.
		raw, err := os.ReadFile(filepath.Join(dir, "terraform.tfstate"))
		if err != nil {
			t.Fatal(err)
		}
		var state struct {
			Resources []struct {
				Type      string
				Instances []struct {
					Status     string
					Attributes map[string]any
				}
			}
		}
		if json.Unmarshal(raw, &state) != nil {
			t.Fatal("failed state not decodable")
		}
		found := false
		for _, r := range state.Resources {
			if r.Type == "kintone_space" {
				for _, i := range r.Instances {
					if failure == "space_create" {
						found = i.Attributes["app_creation_status"] == "space_creation_unconfirmed"
					}
					if failure == "app_create" {
						found = i.Attributes["id"] == "20" && i.Attributes["app_creation_status"] == "app_creation_submitting"
					}
					if failure != "space_create" && failure != "app_create" {
						found = i.Attributes["id"] == "20" && i.Attributes["app_id"] == "42" && i.Attributes["app_creation_status"] == "created"
					}
				}
			}
		}
		if !found {
			t.Fatal("parent ownership or unknown marker absent from state")
		}
		if failure == "app_create" || failure == "space_create" {
			run(1, "apply", "-auto-approve")
			run(1, "destroy", "-auto-approve")
			mu.Lock()
			defer mu.Unlock()
			if spaceCreates != 1 || appCreates > 1 || deletes != 0 {
				t.Fatal("unknown creation was restarted or deleted")
			}
			return
		}
		// No manual untaint: only configuration resource is tainted. App ID is
		// retained by the separate space owner, and retry reconciles readback.
		run(0, "apply", "-auto-approve")
	} else {
		run(0, "apply", "-auto-approve")
	}
	run(0, "plan", "-detailed-exitcode")
	if strings.HasSuffix(t.Name(), "/owned_private_change_refused") {
		put("main.tf", []byte(strings.Replace(config, "app_name = \"Fixture app\"", "app_name = \"Fixture app\"\n is_private = false", 1)))
		run(1, "plan", "-detailed-exitcode")
		run(1, "apply", "-auto-approve")
		mu.Lock()
		if space["isPrivate"] != true || spaceCreates != 1 || appCreates != 1 || deletes != 0 {
			t.Error("owned privacy mutation escaped guard")
		}
		mu.Unlock()
		put("main.tf", []byte(config))
		run(0, "plan", "-detailed-exitcode")
	}
	if strings.HasSuffix(t.Name(), "/owned_delete_opt_out") {
		put("main.tf", []byte(strings.Replace(config, "delete_on_destroy = true", "delete_on_destroy = false", 1)))
		run(0, "apply", "-auto-approve")
		run(1, "destroy", "-auto-approve")
		mu.Lock()
		if deletes != 0 || !appExists {
			t.Error("deletion opt-out did not preserve space")
		}
		mu.Unlock()
		put("main.tf", []byte(config))
		run(0, "apply", "-auto-approve")
	}
	if maintainerFixture {
		run(0, "destroy", "-auto-approve")
		run(0, "plan", "-destroy", "-detailed-exitcode")
		mu.Lock()
		defer mu.Unlock()
		if space != nil || appExists || spaceCreates != 1 || appCreates != 1 || deploys != 1 || inserts != 1 || deletes != 1 {
			t.Error("maintainer fixture lifecycle mismatch")
		}
		return
	}
	if restore {
		mu.Lock()
		beforeWrites := writes
		originalPending := preview["record"]
		fullRestore := strings.HasSuffix(t.Name(), "restore_deployed_and_roster")
		deployRetry := strings.HasSuffix(t.Name(), "restore_deploy_processing") || strings.HasSuffix(t.Name(), "restore_deploy_lost")
		enableRestore := strings.HasSuffix(t.Name(), "restore_enable_after_play")
		if fullRestore || deployRetry {
			liveName = "Changed"
			name = liveName
			liveRevision++
			// Somebody also replaced the panel and deployed it.
			files["other"] = &mockFile{"panel.js", []byte("alert(2);")}
			liveScripts = []string{liveScripts[0], "other"}
			scripts = liveScripts
			live["field"] = json.RawMessage(`[]`)
			preview["field"] = live["field"]
			liveRevision++
			preview["record"] = json.RawMessage(`[]`)
			revision = liveRevision + 1
			records[0]["category"] = struct{ Value json.RawMessage }{json.RawMessage(`"two"`)}
			recordRevisions[0] = "2"
			records[1]["title"] = struct{ Value json.RawMessage }{json.RawMessage(`"extra"`)}
			recordIDs[1], recordRevisions[1] = "99", "3"
		} else if enableRestore {
			records[0]["category"] = struct{ Value json.RawMessage }{json.RawMessage(`"two"`)}
			recordRevisions[0] = "2"
		} else if strings.HasSuffix(t.Name(), "restore_pending_only") {
			preview["record"] = json.RawMessage(`[]`)
			revision++
		} else if strings.HasSuffix(t.Name(), "restore_moved_app_refused") {
			movedApp = true
		} else if strings.HasSuffix(t.Name(), "restore_parent_unverified") {
			parentUnverified = true
		} else if strings.HasSuffix(t.Name(), "restore_app_deleted_first") {
			appExists, deployed = false, false
		} else {
			if strings.HasSuffix(t.Name(), "restore_deployed_with_saved_draft") {
				// Deployed once, then saved twice without deploying.
				live["record"] = json.RawMessage(`[]`)
				liveRevision = revision + 1
				revision = liveRevision + 1
			}
			unrelatedPending = true
			revision++
		}
		mu.Unlock()
		if enableRestore {
			put("main.tf", []byte(config))
		}
		if strings.HasSuffix(t.Name(), "restore_moved_app_refused") || strings.HasSuffix(t.Name(), "restore_parent_unverified") {
			run(1, "plan", "-detailed-exitcode")
			run(1, "apply", "-auto-approve")
			run(1, "destroy", "-auto-approve")
			mu.Lock()
			defer mu.Unlock()
			if writes != beforeWrites || space == nil || !appExists {
				t.Error("ownership loss was mutated")
			}
			return
		}
		if strings.HasSuffix(t.Name(), "restore_app_deleted_first") {
			run(2, "plan", "-detailed-exitcode")
			run(1, "apply", "-auto-approve")
			mu.Lock()
			if writes != beforeWrites {
				t.Error("a deleted app was written to")
			}
			mu.Unlock()
		} else {
			run(2, "plan", "-detailed-exitcode")
			if deployRetry {
				run(1, "apply", "-auto-approve")
			}
			run(0, "apply", "-auto-approve")
			run(0, "plan", "-detailed-exitcode")
			mu.Lock()
			if len(liveScripts) != 2 || string(files[liveScripts[1]].content) != "// 20\nalert(a);" {
				t.Error("JavaScript not restored")
			}
			if string(preview["record"]) != string(originalPending) {
				t.Error("pending ACL not restored")
			}
			if fullRestore || deployRetry {
				wantDeploys := 2
				if strings.HasSuffix(t.Name(), "restore_deploy_lost") {
					wantDeploys = 3
				}
				if deploys != wantDeploys || updates != 1 || inserts != 2 || recordDeletes != 1 || len(records) != 2 || liveName != "Fixture app" {
					t.Error("restoration mismatch")
				}
			} else if enableRestore {
				if updates != 1 || deploys != 1 || inserts != 1 || recordDeletes != 0 {
					t.Error("explicit opt-in did not restore on same apply")
				}
			} else if strings.HasSuffix(t.Name(), "restore_deployed_with_saved_draft") {
				if reverts != 1 || deploys != 2 || unrelatedPending || string(live["record"]) == `[]` || updates+recordDeletes != 0 {
					t.Error("saved draft was published or the deployed change stayed")
				}
			} else if want := map[bool]int{true: 1}[strings.HasSuffix(t.Name(), "restore_unrelated_preview_discarded")]; reverts != want {
				t.Errorf("drafts discarded %d times, want %d", reverts, want)
			} else if deploys != 1 || updates != 0 || inserts != 1 || recordDeletes != 0 {
				t.Error("preview-only restoration deployed or mutated records")
			}
			mu.Unlock()
		}
		run(0, "destroy", "-auto-approve")
		mu.Lock()
		defer mu.Unlock()
		if space != nil || appExists || spaceCreates != 1 || appCreates != 1 || deletes != 1 {
			t.Error("restore duplicate identity or cleanup mismatch")
		}
		return
	}
	mu.Lock()
	if spaceCreates != 1 || appCreates != 1 || deploys != 1 || inserts != 1 || liveRevision+1 != revision || string(live["record"]) == string(preview["record"]) {
		t.Error("managed lifecycle duplicated creation/deploy/roster or lost pending ACL")
	}
	if len(liveScripts) != 2 || files[liveScripts[0]].name != "lib.js" || string(files[liveScripts[1]].content) != "// 20\nalert(a);" {
		t.Error("JavaScript is not live, or in another order")
	}
	if deleteManually {
		appExists = false
		deployed = false
	}
	mu.Unlock()
	if foreign {
		run(1, "destroy", "-auto-approve")
		mu.Lock()
		defer mu.Unlock()
		if deletes != 0 || space == nil {
			t.Fatal("foreign app did not veto deletion")
		}
		return
	}
	if failDelete || failConfirm {
		run(1, "destroy", "-auto-approve")
	}
	run(0, "destroy", "-auto-approve")
	mu.Lock()
	defer mu.Unlock()
	wantDeletes := 1
	if failDelete {
		wantDeletes = 2
	}
	if deletes != wantDeletes || space != nil || appExists {
		t.Fatalf("cleanup mismatch: deletes=%d want %d", deletes, wantDeletes)
	}
}

type mockFile struct {
	name    string
	content []byte
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

// mockTitleField follows real kintone: while the choice is automatic, the
// record title moves from the record number to the first text field.
func mockTitleField(fields json.RawMessage) map[string]string {
	var properties map[string]struct{ Type string }
	_ = json.Unmarshal(fields, &properties)
	code := "record_number"
	for name, f := range properties {
		if f.Type == "SINGLE_LINE_TEXT" {
			code = name
		}
	}
	return map[string]string{"selectionMode": "AUTO", "code": code}
}

// mockWithEveryone follows real kintone: a saved permission list that leaves
// out everyone is read back with them last and without any right.
func mockWithEveryone(t *testing.T, kind string, rights json.RawMessage) []map[string]any {
	t.Helper()
	list := []map[string]any{}
	if json.Unmarshal(rights, &list) != nil {
		t.Error("invalid rights")
	}
	everyone := func(denied map[string]any) map[string]any {
		denied["entity"] = map[string]any{"type": "GROUP", "code": "everyone"}
		denied["includeSubs"] = false
		return denied
	}
	switch kind {
	case "app":
		if len(list) > 0 {
			list = append(list, everyone(map[string]any{"appEditable": false, "recordViewable": false, "recordAddable": false, "recordEditable": false, "recordDeletable": false, "recordImportable": false, "recordExportable": false}))
		}
	case "record", "field":
		denied := map[string]any{"viewable": false, "editable": false, "deletable": false}
		if kind == "field" {
			denied = map[string]any{"accessibility": "NONE"}
		}
		for _, row := range list {
			entities, _ := row["entities"].([]any)
			row["entities"] = append(entities, everyone(denied))
		}
	}
	return list
}
