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
	"strings"
	"sync"
	"testing"
	"time"
)

// Optional executable-level acceptance uses a loopback TLS fixture only.
// The caller cannot supply a tenant URL or credentials.
func TestTerraformSpaceCLI(t *testing.T) {
	terraform, provider := os.Getenv("KINTONE_TEST_TERRAFORM"), os.Getenv("KINTONE_TEST_PROVIDER")
	if terraform == "" || provider == "" {
		t.Skip("set KINTONE_TEST_TERRAFORM and KINTONE_TEST_PROVIDER to local executable paths")
	}
	terraform, err := filepath.Abs(terraform)
	if err != nil {
		t.Fatal(err)
	}
	provider, err = filepath.Abs(provider)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	const password = "SYNTHETIC_TEST_MARKER"
	var mu sync.Mutex
	var state map[string]any
	creates, deletes, updates := 0, 0, 0
	failDelete, hidden := true, false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		write := func(status int, body any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(body)
		}
		if r.Header.Get("X-Cybozu-Authorization") != base64.StdEncoding.EncodeToString([]byte("fixture-admin:"+password)) {
			t.Error("mock authorization mismatch")
			write(401, map[string]string{"code": "MOCK_UNAUTHORIZED"})
			return
		}
		var body map[string]any
		if r.Method != "GET" {
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("invalid request body")
				write(400, map[string]string{"code": "MOCK_INVALID"})
				return
			}
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /k/v1/template/space.json":
			if state != nil || body["id"] != "10" || body["isPrivate"] != true || body["isGuest"] != false {
				t.Error("unexpected create")
				write(400, map[string]string{"code": "MOCK_INVALID"})
				return
			}
			creates++
			state = body
			state["id"] = "42"
			state["defaultThread"] = "7"
			state["creator"] = map[string]string{"code": "fixture-admin"}
			write(200, map[string]string{"id": "42"})
		case "GET /k/v1/space.json", "GET /k/v1/space/members.json":
			if r.URL.Query().Get("id") != "42" {
				t.Error("wrong resource ID")
				write(400, map[string]string{"code": "MOCK_INVALID"})
				return
			}
			if state == nil || hidden {
				write(404, map[string]string{"code": "MOCK_NOT_FOUND"})
				return
			}
			if r.URL.Path == "/k/v1/space.json" {
				write(200, state)
			} else {
				write(200, map[string]any{"members": state["members"]})
			}
		case "PUT /k/v1/space.json", "PUT /k/v1/space/members.json":
			if state == nil || body["id"] != "42" {
				t.Error("unexpected update")
				write(400, map[string]string{"code": "MOCK_INVALID"})
				return
			}
			updates++
			for k, v := range body {
				state[k] = v
			}
			write(200, map[string]any{})
		case "DELETE /k/v1/space.json":
			if state == nil || body["id"] != "42" {
				t.Error("unexpected delete")
				write(400, map[string]string{"code": "MOCK_INVALID"})
				return
			}
			deletes++
			if failDelete {
				failDelete = false
				write(403, map[string]string{"code": password, "message": password})
				return
			}
			state = nil
			write(200, map[string]any{})
		default:
			t.Error("unexpected mock route")
			write(400, map[string]string{"code": "MOCK_INVALID"})
		}
	}))
	defer server.Close()
	writeFile := func(name string, b []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("cert.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	writeFile("terraform.rc", []byte(fmt.Sprintf("provider_installation {\n dev_overrides {\n \"susumutomita/kintone\" = %q\n }\n direct {}\n}\n", filepath.Dir(provider))))
	writeFile("main.tf", []byte(`
terraform {
  required_providers {
    kintone = {
      source = "susumutomita/kintone"
    }
  }
}
provider "kintone" {}
resource "kintone_space" "fixture" {
  template_id = "10"
  name = "fixture"
  delete_on_destroy = true
  members = [{
    entity_type = "USER"
    entity_code = "fixture-admin"
    is_admin = true
    include_subs = false
  }]
}
`))
	noSecret := func(b []byte) {
		t.Helper()
		if strings.Contains(string(b), password) || strings.Contains(string(b), base64.StdEncoding.EncodeToString([]byte("fixture-admin:"+password))) {
			t.Fatal("synthetic credential marker found in output or state")
		}
	}
	run := func(want int, args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, terraform, append(args, "-no-color")...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "TF_CLI_CONFIG_FILE="+filepath.Join(dir, "terraform.rc"), "TF_LOG=TRACE", "TF_LOG_PATH="+filepath.Join(dir, "trace.log"), "TF_INPUT=0", "TF_IN_AUTOMATION=1", "CHECKPOINT_DISABLE=1", "KINTONE_BASE_URL="+server.URL, "KINTONE_USERNAME=fixture-admin", "KINTONE_PASSWORD="+password, "SSL_CERT_FILE="+filepath.Join(dir, "cert.pem"))
		out, err := cmd.CombinedOutput()
		noSecret(out)
		for _, name := range []string{"trace.log", "terraform.tfstate", "terraform.tfstate.backup"} {
			b, e := os.ReadFile(filepath.Join(dir, name))
			if e == nil {
				noSecret(b)
			} else if !os.IsNotExist(e) {
				t.Fatal(e)
			}
		}
		code := 0
		if err != nil {
			if exit, ok := err.(*exec.ExitError); ok {
				code = exit.ExitCode()
			} else {
				t.Fatal("Terraform process failed to start")
			}
		}
		if code != want {
			t.Fatalf("terraform %s returned %d, want %d: %s", args[0], code, want, out)
		}
		if args[0] == "destroy" && want == 1 && !strings.Contains(string(out), "42") {
			t.Fatal("failed delete did not report recorded ID")
		}
	}
	run(0, "apply", "-auto-approve")
	run(0, "plan", "-detailed-exitcode")
	mu.Lock()
	state["name"] = "drifted"
	mu.Unlock()
	run(2, "plan", "-detailed-exitcode")
	run(0, "apply", "-auto-approve")
	run(0, "plan", "-detailed-exitcode")
	mu.Lock()
	hidden = true
	mu.Unlock()
	run(1, "plan", "-detailed-exitcode")
	run(1, "destroy", "-auto-approve")
	mu.Lock()
	hidden = false
	mu.Unlock()
	run(0, "plan", "-detailed-exitcode")
	run(1, "destroy", "-auto-approve")
	run(0, "destroy", "-auto-approve")
	mu.Lock()
	defer mu.Unlock()
	if creates != 1 || deletes != 2 || updates != 1 || state != nil {
		t.Fatalf("unexpected lifecycle: creates=%d deletes=%d updates=%d", creates, deletes, updates)
	}
}
