package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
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
		{name: "owned_private_change_refused"},
		{name: "owned_delete_opt_out"},
		{name: "field_failure", fail: "fields", after: true},
		{name: "settings_failure", fail: "settings", after: true},
		{name: "app_acl_failure", fail: "app_acl", after: true},
		{name: "record_acl_failure", fail: "record_acl", after: true},
		{name: "field_acl_rejected", fail: "field_acl", after: false},
		{name: "field_acl_unknown_deploy_status", fail: "field_acl", after: true},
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
		case "PUT /k/v1/preview/app/acl.json", "PUT /k/v1/preview/record/acl.json", "PUT /k/v1/preview/field/acl.json":
			kind := strings.Split(r.URL.Path, "/")[4]
			stage := kind + "_acl"
			if deployed {
				stage = "pending"
			}
			if fail(stage, false) {
				return
			}
			preview[kind] = body["rights"]
			next(stage)
		case "POST /k/v1/preview/app/deploy.json":
			if failure == "deploy" && !after && !failed {
				deploymentStatus = "FAIL"
				if fail("deploy", false) {
					return
				}
			}
			deploys++
			if deploys != 1 {
				t.Error("deployment repeated")
			}
			liveRevision = revision
			liveName = name
			liveDescription = description
			liveFields = fields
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
			if deploymentStatus != "" {
				a = append(a, map[string]string{"app": "42", "status": deploymentStatus})
			}
			reply(map[string]any{"apps": a})
		case "GET /k/v1/app.json":
			if !appExists || !deployed {
				notVisible()
				return
			}
			reply(map[string]any{"appId": "42", "spaceId": "20", "threadId": "30", "creator": map[string]string{"code": "operator"}})
		case "GET /k/v1/app/settings.json":
			if !appExists || !deployed {
				notVisible()
				return
			}
			reply(map[string]string{"name": liveName, "description": liveDescription, "revision": strconv.Itoa(liveRevision)})
		case "GET /k/v1/preview/app/settings.json":
			if !appExists {
				notVisible()
				return
			}
			reply(map[string]string{"name": name, "description": description, "revision": strconv.Itoa(revision)})
		case "GET /k/v1/app/acl.json", "GET /k/v1/record/acl.json", "GET /k/v1/field/acl.json":
			if !deployed || !appExists {
				notVisible()
				return
			}
			reply(map[string]any{"rights": live[strings.Split(r.URL.Path, "/")[3]], "revision": strconv.Itoa(liveRevision)})
		case "GET /k/v1/preview/app/acl.json", "GET /k/v1/preview/record/acl.json", "GET /k/v1/preview/field/acl.json":
			if !appExists {
				notVisible()
				return
			}
			reply(map[string]any{"rights": preview[strings.Split(r.URL.Path, "/")[4]], "revision": strconv.Itoa(revision)})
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
			if len(records) != 0 {
				t.Error("duplicate roster")
			}
			if json.Unmarshal(body["records"], &records) != nil || len(records) != 1 {
				t.Error("invalid record request")
			}
			if fail("records", true) {
				return
			}
			reply(map[string][]string{"ids": {"11"}, "revisions": {"1"}})
		case "GET /k/v1/records.json":
			q := r.URL.Query().Get("query")
			if q == "$id in (11) limit 100" && fail("record_readback", false) {
				return
			}
			if q != "$id in (11) limit 100" && q != "limit 2" {
				t.Error("unexpected roster query")
			}
			rows := []any{}
			if len(records) > 0 {
				row := map[string]any{"$id": map[string]string{"value": "11"}}
				for code, typ := range map[string]string{"title": "SINGLE_LINE_TEXT", "category": "DROP_DOWN", "tags": "CHECK_BOX"} {
					row[code] = map[string]any{"type": typ, "value": records[0][code].Value}
				}
				rows = append(rows, row)
			}
			reply(map[string]any{"records": rows})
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
 record_rights_json = jsonencode([{filterCond="category = \"one\"",entities=[{entity={type="USER",code="operator"},viewable=true,editable=true}]}])
 field_rights_json = jsonencode([{code="title",entities=[{entity={type="USER",code="operator"},accessibility="WRITE"}]}])
 pending_acl_json = jsonencode({kind="record",rights=[{filterCond="category = \"two\"",entities=[{entity={type="USER",code="operator"},viewable=true}]}]})
}
`
	put("main.tf", []byte(config))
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
		if failure == "field_acl" && after {
			// The final ACL was accepted, but neither deployment status nor
			// live identity establishes whether deployment was submitted.
			// Never guess or re-submit a possibly unknown deployment.
			run(1, "apply", "-auto-approve")
			run(0, "destroy", "-auto-approve")
			mu.Lock()
			defer mu.Unlock()
			if spaceCreates != 1 || appCreates != 1 || deploys != 0 || inserts != 0 || deletes != 1 || space != nil {
				t.Error("uncertain deployment was retried or cleanup failed")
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
	mu.Lock()
	if spaceCreates != 1 || appCreates != 1 || deploys != 1 || inserts != 1 || liveRevision+1 != revision || string(live["record"]) == string(preview["record"]) {
		t.Error("managed lifecycle duplicated creation/deploy/roster or lost pending ACL")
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
func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }
