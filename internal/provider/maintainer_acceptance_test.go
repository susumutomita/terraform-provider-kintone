package provider

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestTerraformMaintainerAcceptance is intentionally not a CI test against a
// tenant. It is an explicitly opted-in maintainer-only test using a dedicated
// synthetic fixture, with real credentials supplied solely via environment.
func TestTerraformMaintainerAcceptance(t *testing.T) {
	if os.Getenv("CI") != "" || os.Getenv("GITHUB_ACTIONS") != "" {
		t.Skip("real tenant acceptance is disabled in CI")
	}
	if os.Getenv("KINTONE_RUN_REAL_ACCEPTANCE") != "I_CONFIRM_DISPOSABLE_TEST_SPACE" {
		t.Skip("maintainer-only acceptance is not enabled")
	}
	rawURL, username, password := os.Getenv("KINTONE_BASE_URL"), os.Getenv("KINTONE_USERNAME"), os.Getenv("KINTONE_PASSWORD")
	template := os.Getenv("KINTONE_ACCEPTANCE_TEMPLATE_ID")
	confirmedOrigin := os.Getenv("KINTONE_ACCEPTANCE_CONFIRMED_ORIGIN")
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || confirmedOrigin != rawURL || username == "" || password == "" || !regexp.MustCompile(`^[1-9][0-9]*$`).MatchString(template) {
		t.Fatal("invalid maintainer-only acceptance environment; confirm exact HTTPS tenant origin, dedicated template and provisioning user")
	}
	terraform, provider := os.Getenv("KINTONE_TEST_TERRAFORM"), os.Getenv("KINTONE_TEST_PROVIDER")
	if terraform == "" || provider == "" {
		t.Fatal("explicit local executable paths required")
	}
	terraform, err = filepath.Abs(terraform)
	if err != nil {
		t.Fatal("invalid Terraform executable path")
	}
	provider, err = filepath.Abs(provider)
	if err != nil {
		t.Fatal("invalid provider executable path")
	}
	if filepath.Base(provider) != "terraform-provider-kintone" {
		t.Fatal("expected local terraform-provider-kintone executable")
	}
	for _, p := range []string{terraform, provider} {
		if f, e := os.Stat(p); e != nil || !f.Mode().IsRegular() {
			t.Fatal("local executable missing")
		}
	}
	var suffix [12]byte
	if _, e := rand.Read(suffix[:]); e != nil {
		t.Fatal("cannot generate unique fixture name")
	}
	name := "TC-PROVIDER-ACCEPT-" + hex.EncodeToString(suffix[:])
	// If apply fails or destruction cannot be positively confirmed, preserve
	// the local state directory. It contains only synthetic declarative data.
	// Never auto-recreate/retry uncertain creation and never remove state.
	dir, err := os.MkdirTemp("", "tc-provider-accept-")
	if err != nil {
		t.Fatal("cannot create isolated state directory")
	}
	complete := false
	defer func() {
		if complete {
			if os.RemoveAll(dir) != nil {
				t.Error("verified test cleanup; local directory could not be removed")
			}
		} else {
			t.Logf("Preserved private acceptance directory for maintainer inspection: %s; do not retry uncertain creation or remove state", dir)
		}
	}()
	put := func(n string, b []byte) {
		if os.WriteFile(filepath.Join(dir, n), b, 0600) != nil {
			t.Fatal("cannot write isolated fixture")
		}
	}
	put("terraform.rc", maintainerCLIConfig(filepath.Dir(provider)))
	raw := maintainerFixtureJSON(t, username, template, name)
	put("main.tf.json", raw)
	// Use explicit arguments and a clean Terraform CLI configuration. Do not
	// persist or forward raw Terraform output, which can contain tenant data.
	marker := []byte(password)
	encoded := []byte(base64.StdEncoding.EncodeToString([]byte(username + ":" + password)))
	leaked := func(b []byte) bool { return bytes.Contains(b, marker) || bytes.Contains(b, encoded) }
	run := func(args ...string) (int, bool) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, terraform, args...)
		cmd.Dir = dir
		// Do not forward unrelated credentials, CLI overrides or debug
		// logging options. The provider needs only its three documented
		// credential variables, ordinary process basics and, where the
		// network has one, the HTTPS proxy.
		for _, key := range []string{"PATH", "HOME", "TMPDIR", "TEMP", "TMP", "SYSTEMROOT", "SSL_CERT_FILE", "SSL_CERT_DIR", "HTTPS_PROXY", "NO_PROXY", "KINTONE_BASE_URL", "KINTONE_USERNAME", "KINTONE_PASSWORD"} {
			if value, ok := os.LookupEnv(key); ok {
				cmd.Env = append(cmd.Env, key+"="+value)
			}
		}
		cmd.Env = append(cmd.Env, "TF_CLI_CONFIG_FILE="+filepath.Join(dir, "terraform.rc"), "TF_LOG=OFF", "TF_INPUT=0", "TF_IN_AUTOMATION=1", "CHECKPOINT_DISABLE=1")
		output, e := cmd.CombinedOutput()
		if leaked(output) {
			t.Error("credential marker detected in Terraform output; raw output suppressed")
		}
		ok := !leaked(output)
		for _, file := range []string{"terraform.tfstate", "terraform.tfstate.backup"} {
			b, e := os.ReadFile(filepath.Join(dir, file))
			if e == nil && leaked(b) {
				t.Error("credential marker detected in local state; raw state suppressed")
				ok = false
			} else if e != nil && !os.IsNotExist(e) {
				t.Error("cannot inspect local state")
				ok = false
			}
		}
		if e == nil {
			return 0, ok
		}
		if x, yes := e.(*exec.ExitError); yes {
			return x.ExitCode(), ok
		}
		return -1, false
	}
	code, safe := run("apply", "-no-color", "-auto-approve")
	if code != 0 {
		t.Fatalf("initial apply failed with exit %d; no automatic retry or destructive cleanup of uncertain creation", code)
	}
	// Successful apply has positively confirmed parent-owned identity; always
	// attempt normal Terraform destroy even if the independent plan check fails.
	if !safe {
		t.Error("initial apply output/state inspection failed")
	}
	code, safe = run("plan", "-no-color", "-detailed-exitcode")
	if code != 0 || !safe {
		t.Errorf("post-apply plan exit %d; expected 0, inspect the preserved state if cleanup fails", code)
	}
	code, safe = run("destroy", "-no-color", "-auto-approve")
	if code != 0 || !safe {
		t.Fatalf("destroy exit %d; preserve private state and inspect exact recorded identity", code)
	}
	code, safe = run("plan", "-no-color", "-destroy", "-detailed-exitcode")
	if code != 0 || !safe {
		t.Fatalf("post-destroy plan exit %d; preserve private state", code)
	}
	complete = true
}

func maintainerFixtureJSON(t testing.TB, username, template, name string) []byte {
	t.Helper()
	// JSON HCL interpolation is deliberately restricted to a generated name,
	// numeric template and the configured dedicated provisioning principal.
	// Password is never a Terraform variable or configuration attribute.
	esc := func(v string) string {
		return strings.ReplaceAll(strings.ReplaceAll(v, "\u0024{", "\u0024\u0024{"), "%{", "%%{")
	}
	grant := map[string]any{"type": "USER", "code": username}
	acl := func(cond string) map[string]any {
		return map[string]any{"filterCond": cond, "entities": []any{map[string]any{"entity": grant, "viewable": true, "editable": true, "deletable": true}}}
	}
	j := func(v any) string {
		b, e := json.Marshal(v)
		if e != nil {
			t.Fatal("invalid synthetic fixture")
		}
		return esc(string(b))
	}
	cfg := map[string]any{"terraform": map[string]any{"required_providers": map[string]any{"kintone": map[string]any{"source": "susumutomita/kintone"}}}, "provider": map[string]any{"kintone": map[string]any{}}, "resource": map[string]any{
		"kintone_space": map[string]any{"fixture": map[string]any{"template_id": template, "name": name, "app_name": name + "-APP", "is_private": true, "delete_on_destroy": true, "members": []any{map[string]any{"entity_type": "USER", "entity_code": esc(username), "is_admin": true, "include_subs": false}}}},
		"kintone_app": map[string]any{"fixture": map[string]any{"name": name + "-APP", "description": "Synthetic acceptance fixture only", "managed_app_json": "\u0024{kintone_space.fixture.app_reference_json}", "restore_after_play": true,
			"rights":               []any{map[string]any{"entity_type": "USER", "entity_code": esc(username), "include_subs": false, "app_editable": true, "record_viewable": true, "record_addable": true, "record_editable": true, "record_deletable": true, "record_importable": false, "record_exportable": false}},
			"managed_fields_json":  j([]any{map[string]any{"type": "SINGLE_LINE_TEXT", "code": "title", "label": "Title", "unique": true, "required": true}, map[string]any{"type": "DROP_DOWN", "code": "category", "label": "Category", "options": []string{"one", "two"}}, map[string]any{"type": "CHECK_BOX", "code": "tags", "label": "Tags", "options": []string{"a", "b"}}}),
			"managed_records_json": j([]any{map[string]any{"title": map[string]any{"value": "sample"}, "category": map[string]any{"value": "one"}, "tags": map[string]any{"value": []string{"a"}}}}),
			"record_rights_json":   j([]any{acl("category in (\"one\")"), acl("")}),
			"field_rights_json":    j([]any{map[string]any{"code": "title", "entities": []any{map[string]any{"entity": grant, "accessibility": "WRITE"}}}}),
			"desktop_js_json":      j([]any{map[string]any{"name": "panel.js", "content": "/* synthetic */"}}),
			"pending_acl_json":     j(map[string]any{"kind": "record", "rights": []any{acl("category in (\"two\")"), acl("")}}),
		}},
	}}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal("cannot encode synthetic fixture")
	}

	return raw
}

func maintainerCLIConfig(dir string) []byte {
	return []byte(fmt.Sprintf(`provider_installation {
 dev_overrides {
 "susumutomita/kintone" = %q
 }
 direct { exclude = ["susumutomita/kintone"] }
}
`, dir))
}
