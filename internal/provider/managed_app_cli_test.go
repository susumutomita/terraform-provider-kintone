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

// Real Terraform executable + disposable TLS mock. No tenant arguments are
// accepted; the client always targets this local synthetic endpoint.
func TestTerraformManagedAppCLI(t *testing.T) {
	t.Run("success", func(t *testing.T) { testTerraformManagedAppCLI(t, false) })
	t.Run("failed_create_ambiguous_record_submission", func(t *testing.T) { testTerraformManagedAppCLI(t, true) })
}
func testTerraformManagedAppCLI(t *testing.T, failRecords bool) {
	terraform, provider := os.Getenv("KINTONE_TEST_TERRAFORM"), os.Getenv("KINTONE_TEST_PROVIDER")
	if terraform == "" || provider == "" {
		t.Skip("local executables not supplied")
	}
	terraform, _ = filepath.Abs(terraform)
	provider, _ = filepath.Abs(provider)
	var mu sync.Mutex
	var space map[string]any
	var fields json.RawMessage
	var records []map[string]struct{ Value json.RawMessage }
	var revision, liveRevision, appCreates, deploys, inserts int
	var name, description string
	preview, live := map[string]json.RawMessage{}, map[string]json.RawMessage{}
	const password = "SYNTHETIC_MANAGED_TEST_MARKER"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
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
		next := func() {
			var got string
			_ = json.Unmarshal(body["revision"], &got)
			if got != strconv.Itoa(revision) {
				t.Errorf("revision mismatch %s != %d", got, revision)
			}
			revision++
			reply(map[string]string{"revision": strconv.Itoa(revision)})
		}
		key := r.Method + " " + r.URL.Path
		switch key {
		case "POST /k/v1/template/space.json":
			if json.Unmarshal(mustJSON(body), &space) != nil {
				t.Error("invalid space")
			}
			space["id"] = "20"
			space["defaultThread"] = "30"
			space["creator"] = map[string]string{"code": "operator"}
			reply(map[string]string{"id": "20"})
		case "GET /k/v1/space.json":
			reply(space)
		case "GET /k/v1/space/members.json":
			reply(map[string]any{"members": space["members"]})
		case "POST /k/v1/preview/app.json":
			appCreates++
			if string(body["space"]) != "20" || string(body["thread"]) != "30" {
				t.Error("space identity not passed")
			}
			reply(map[string]string{"app": "42", "revision": "0"})
		case "POST /k/v1/preview/app/form/fields.json":
			fields = body["properties"]
			next()
		case "PUT /k/v1/preview/app/settings.json":
			_ = json.Unmarshal(body["name"], &name)
			_ = json.Unmarshal(body["description"], &description)
			next()
		case "PUT /k/v1/preview/app/acl.json", "PUT /k/v1/preview/record/acl.json", "PUT /k/v1/preview/field/acl.json":
			preview[strings.Split(r.URL.Path, "/")[4]] = body["rights"]
			next()
		case "POST /k/v1/preview/app/deploy.json":
			deploys++
			liveRevision = revision
			for k, v := range preview {
				live[k] = v
			}
			reply(map[string]any{})
		case "GET /k/v1/preview/app/deploy.json":
			reply(map[string]any{"apps": []map[string]string{{"app": "42", "status": "SUCCESS"}}})
		case "GET /k/v1/app.json":
			reply(map[string]any{"appId": "42", "spaceId": "20", "threadId": "30", "creator": map[string]string{"code": "operator"}})
		case "GET /k/v1/app/settings.json":
			reply(map[string]string{"name": name, "description": description, "revision": strconv.Itoa(liveRevision)})
		case "GET /k/v1/preview/app/settings.json":
			reply(map[string]string{"name": name, "description": description, "revision": strconv.Itoa(revision)})
		case "GET /k/v1/app/acl.json", "GET /k/v1/record/acl.json", "GET /k/v1/field/acl.json":
			reply(map[string]json.RawMessage{"rights": live[strings.Split(r.URL.Path, "/")[3]]})
		case "GET /k/v1/preview/record/acl.json":
			reply(map[string]json.RawMessage{"rights": preview["record"]})
		case "GET /k/v1/app/form/fields.json":
			reply(map[string]json.RawMessage{"properties": fields})
		case "POST /k/v1/records.json":
			inserts++
			if json.Unmarshal(body["records"], &records) != nil || len(records) != 1 {
				t.Error("invalid record request")
			}
			if failRecords {
				// Simulate an accepted insertion followed by an unsuccessful response.
				// No second request may be made when the outcome is unknown.
				w.WriteHeader(503)
				reply(map[string]string{"code": password, "message": password})
				return
			}
			reply(map[string][]string{"ids": {"11"}, "revisions": {"1"}})
		case "GET /k/v1/records.json":
			if (r.URL.Query().Get("query") != "$id in (11) limit 100" && r.URL.Query().Get("query") != "limit 2") || len(records) != 1 {
				t.Error("invalid record readback request")
				w.WriteHeader(400)
				return
			}
			row := map[string]any{"$id": map[string]string{"value": "11"}}
			for code, typ := range map[string]string{"title": "SINGLE_LINE_TEXT", "category": "DROP_DOWN", "tags": "CHECK_BOX"} {
				row[code] = map[string]any{"type": typ, "value": records[0][code].Value}
			}
			reply(map[string]any{"records": []any{row}})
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
 managed_space_json = jsonencode({
  origin = kintone_space.fixture.origin
  id = kintone_space.fixture.id
  thread_id = kintone_space.fixture.default_thread_id
  creator = kintone_space.fixture.creator
  created_by_provider = kintone_space.fixture.created_by_provider
 })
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
	if failRecords {
		config = strings.Replace(config, "name = \"Fixture app\"", "name = \"Fixture app\"\n retain_on_destroy = true", 1)
	}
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
	if failRecords {
		run(1, "apply", "-auto-approve")
		// The framework/core marks Create failures as tainted despite retaining
		// known response state. Verify both the checkpoint and the absence of
		// any mutation when a repeat apply is attempted.
		data, err := os.ReadFile(filepath.Join(dir, "terraform.tfstate"))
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
		if json.Unmarshal(data, &state) != nil {
			t.Fatal("failed state not decodable")
		}
		found := false
		for _, resource := range state.Resources {
			if resource.Type == "kintone_app" {
				for _, instance := range resource.Instances {
					if instance.Status == "tainted" && instance.Attributes["id"] == "42" && instance.Attributes["initial_stage"] == "records_submitting" {
						found = true
					}
				}
			}
		}
		if !found {
			t.Fatal("tainted state did not retain app ID and submitting checkpoint")
		}
		run(1, "apply", "-auto-approve")
		mu.Lock()
		if appCreates != 1 || deploys != 1 || inserts != 1 {
			t.Error("retry repeated mutation")
		}
		mu.Unlock()
		// An operator inspects the synthetic state/fixture first. The explicit
		// opt-in and manual untaint are NOT automatic recovery and are only
		// exercised here after positive proof of the expected owned app/roster.
		config = strings.Replace(config, "retain_on_destroy = true", "retain_on_destroy = true\n allow_checkpoint_resume = true", 1)
		put("main.tf", []byte(config))
		run(0, "untaint", "kintone_app.fixture")
		run(0, "apply", "-auto-approve")
		run(0, "plan", "-detailed-exitcode")
		mu.Lock()
		defer mu.Unlock()
		if appCreates != 1 || deploys != 1 || inserts != 1 || revision != liveRevision+1 || string(live["record"]) == string(preview["record"]) {
			t.Fatal("recovery repeated mutation or lost pending ACL")
		}
		return
	}
	run(0, "apply", "-auto-approve")
	run(0, "plan", "-detailed-exitcode")
	mu.Lock()
	defer mu.Unlock()
	if appCreates != 1 || deploys != 1 || inserts != 1 || liveRevision+1 != revision || string(live["record"]) == string(preview["record"]) {
		t.Fatal("managed app lifecycle did not end with a single pending ACL")
	}
}
func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }
