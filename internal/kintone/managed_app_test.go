package kintone

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func fixtureManagedSpec(c *Client) ManagedAppSpec {
	return ManagedAppSpec{
		Space: ManagedSpace{Origin: c.Origin(), Created: true, Identity: SpaceIdentity{ID: "20", ThreadID: "30", Creator: c.username}},
		Name:  "Fixture", Description: "Synthetic",
		Rights:       json.RawMessage(`[{"entity":{"type":"USER","code":"operator"},"appEditable":true,"recordViewable":true,"recordAddable":true}]`),
		Fields:       []FormField{{Type: "SINGLE_LINE_TEXT", Code: "title", Label: "Title", Required: true, Unique: true}, {Type: "DROP_DOWN", Code: "kind", Label: "Kind", Options: []string{"one", "two"}}, {Type: "CHECK_BOX", Code: "tags", Label: "Tags", Options: []string{"a", "b"}}},
		RecordRights: []RecordRight{{FilterCond: `kind = "one"`, Entities: []RecordPermission{{Entity: Entity{"USER", "operator"}, Viewable: true}}}},
		FieldRights:  []FieldRight{{Code: "title", Entities: []FieldPermission{{Entity: Entity{"USER", "operator"}, Accessibility: "WRITE"}}}},
		Records:      []map[string]ManagedFieldValue{{"title": {Value: json.RawMessage(`"sample"`)}, "kind": {Value: json.RawMessage(`"one"`)}, "tags": {Value: json.RawMessage(`["a"]`)}}},
		Pending:      &PendingACL{Kind: "record", Rights: json.RawMessage(`[{"filterCond":"kind = \"two\"","entities":[{"entity":{"type":"USER","code":"operator"},"viewable":true}]}]`)},
	}
}

type managedFixture struct {
	revision, liveRevision    int
	writes                    []string
	deploys, inserts, creates int
	deployed                  bool
	fail                      string
	failOccurrence            int
	occurrences               map[string]int
	preview, live             map[string]json.RawMessage
	properties                json.RawMessage
	recorded                  map[string]ManagedFieldValue
	failAfterInsert           bool
}

func managedAppMock(t *testing.T, fail string, occurrence int) (*Client, *managedFixture) {
	t.Helper()
	f := &managedFixture{fail: fail, failOccurrence: occurrence, occurrences: map[string]int{}, preview: map[string]json.RawMessage{}, live: map[string]json.RawMessage{}}
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		f.occurrences[key]++
		if key == f.fail && f.occurrences[key] == f.failOccurrence {
			w.WriteHeader(409)
			fmt.Fprint(w, `{"code":"MOCK_CONFLICT"}`)
			return
		}
		var body map[string]json.RawMessage
		if r.Method != "GET" {
			f.writes = append(f.writes, key)
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("invalid body")
			}
		}
		reply := func(v any) {
			if err := json.NewEncoder(w).Encode(v); err != nil {
				t.Error(err)
			}
		}
		revision := func() {
			var got string
			_ = json.Unmarshal(body["revision"], &got)
			if got != strconv.Itoa(f.revision) {
				t.Errorf("revision %s, expected %d", got, f.revision)
			}
			f.revision++
			reply(map[string]string{"revision": strconv.Itoa(f.revision)})
		}
		switch key {
		case "GET /k/v1/space.json":
			if r.URL.Query().Get("id") != "20" {
				t.Error("incorrect space")
			}
			fmt.Fprint(w, `{"id":"20","defaultThread":"30","name":"Fixture space","isPrivate":true,"isGuest":false,"creator":{"code":"operator"}}`)
		case "GET /k/v1/space/members.json":
			fmt.Fprint(w, `{"members":[{"entity":{"type":"USER","code":"operator"},"isAdmin":true}]}`)
		case "POST /k/v1/preview/app.json":
			f.creates++
			if f.creates != 1 || string(body["space"]) != "20" || string(body["thread"]) != "30" {
				t.Error("app not in verified managed space")
			}
			fmt.Fprint(w, `{"app":"42","revision":"0"}`)
		case "POST /k/v1/preview/app/form/fields.json":
			f.properties = body["properties"]
			revision()
		case "PUT /k/v1/preview/app/settings.json":
			revision()
		case "PUT /k/v1/preview/app/acl.json", "PUT /k/v1/preview/record/acl.json", "PUT /k/v1/preview/field/acl.json":
			kind := strings.Split(r.URL.Path, "/")[4]
			f.preview[kind] = body["rights"]
			revision()
		case "POST /k/v1/preview/app/deploy.json":
			f.deploys++
			if f.deploys != 1 || !strings.Contains(string(body["apps"]), `"revision":"`+strconv.Itoa(f.revision)+`"`) {
				t.Error("deployment revision or count")
			}
			for k, v := range f.preview {
				f.live[k] = v
			}
			f.liveRevision = f.revision
			f.deployed = true
			fmt.Fprint(w, `{}`)
		case "GET /k/v1/preview/app/deploy.json":
			if !f.deployed {
				t.Error("poll before deploy")
			}
			fmt.Fprint(w, `{"apps":[{"app":"42","status":"SUCCESS"}]}`)
		case "GET /k/v1/app.json":
			if !f.deployed {
				t.Error("unpublished app read")
			}
			fmt.Fprint(w, `{"appId":"42","spaceId":"20","threadId":"30","creator":{"code":"operator"}}`)
		case "POST /k/v1/records.json":
			f.inserts++
			if !f.deployed || f.inserts != 1 {
				t.Error("record insert before deployment or repeated")
			}
			var a []map[string]ManagedFieldValue
			_ = json.Unmarshal(body["records"], &a)
			if len(a) != 1 {
				t.Error("unexpected records")
			} else {
				f.recorded = a[0]
			}
			if f.failAfterInsert {
				w.WriteHeader(503)
				fmt.Fprint(w, `{"code":"MOCK_UNKNOWN"}`)
				return
			}
			fmt.Fprint(w, `{"ids":["10"],"revisions":["1"]}`)
		case "GET /k/v1/records.json":
			if r.URL.Query().Get("query") != "$id in (10) limit 100" && r.URL.Query().Get("query") != "limit 2" {
				t.Error("unbounded records read")
			}
			reply(map[string]any{"records": []any{map[string]any{"$id": map[string]string{"value": "10"},
				"title": map[string]any{"type": "SINGLE_LINE_TEXT", "value": f.recorded["title"].Value},
				"kind":  map[string]any{"type": "DROP_DOWN", "value": f.recorded["kind"].Value},
				"tags":  map[string]any{"type": "CHECK_BOX", "value": f.recorded["tags"].Value}}}})
		case "GET /k/v1/app/settings.json":
			reply(map[string]string{"name": "Fixture", "description": "Synthetic", "revision": strconv.Itoa(f.liveRevision)})
		case "GET /k/v1/preview/app/settings.json":
			reply(map[string]string{"name": "Fixture", "description": "Synthetic", "revision": strconv.Itoa(f.revision)})
		case "GET /k/v1/app/acl.json", "GET /k/v1/record/acl.json", "GET /k/v1/field/acl.json":
			kind := strings.Split(r.URL.Path, "/")[3]
			reply(map[string]json.RawMessage{"rights": f.live[kind]})
		case "GET /k/v1/preview/record/acl.json", "GET /k/v1/preview/field/acl.json":
			kind := strings.Split(r.URL.Path, "/")[4]
			reply(map[string]json.RawMessage{"rights": f.preview[kind]})
		case "GET /k/v1/app/form/fields.json":
			reply(map[string]json.RawMessage{"properties": f.properties})
		default:
			t.Errorf("unexpected %s", key)
			w.WriteHeader(500)
		}
	})
	return c, f
}
func TestManagedAppCreation(t *testing.T) {
	c, f := managedAppMock(t, "", 0)
	spec := fixtureManagedSpec(c)
	want, err := PlanManagedAppCreation(spec)
	if err != nil {
		t.Fatal(err)
	}
	var stages []string
	err = c.InitManagedApp(context.Background(), spec, func(p ManagedProgress) error {
		stages = append(stages, p.Stage)
		if p.AppID != "42" {
			t.Error("missing checkpoint")
		}
		return nil
	})
	if err != nil || !reflect.DeepEqual(stages, want) {
		t.Fatalf("workflow error %v, stages=%v, want=%v", err, stages, want)
	}
	if f.creates != 1 || f.deploys != 1 || f.inserts != 1 || f.revision != f.liveRevision+1 {
		t.Fatalf("invalid lifecycle: %+v", f)
	}
	if string(f.preview["record"]) == string(f.live["record"]) {
		t.Fatal("pending record ACL was deployed")
	}
}
func TestManagedAppCheckpointOnFailure(t *testing.T) {
	for _, v := range []struct {
		path  string
		n     int
		stage string
	}{
		{"POST /k/v1/preview/app/form/fields.json", 1, "app_created"},
		{"PUT /k/v1/preview/app/settings.json", 1, "fields_added"},
		{"PUT /k/v1/preview/app/acl.json", 1, "settings_saved"},
		{"PUT /k/v1/preview/record/acl.json", 1, "app_acl_saved"},
		{"PUT /k/v1/preview/field/acl.json", 1, "record_acl_saved"},
		{"POST /k/v1/preview/app/deploy.json", 1, "deployment_submitting"},
		{"GET /k/v1/preview/app/deploy.json", 1, "deployment_submitting"},
		{"POST /k/v1/records.json", 1, "records_submitting"},
		{"GET /k/v1/records.json", 1, "records_created"},
		{"PUT /k/v1/preview/record/acl.json", 2, "records_verified"},
	} {
		t.Run(v.stage+v.path, func(t *testing.T) {
			c, f := managedAppMock(t, v.path, v.n)
			spec := fixtureManagedSpec(c)
			var checkpoint ManagedProgress
			err := c.InitManagedApp(context.Background(), spec, func(p ManagedProgress) error { checkpoint = p; return nil })
			if err == nil || checkpoint.Stage != v.stage || checkpoint.AppID != "42" || f.creates != 1 || f.inserts > 1 || f.deploys > 1 {
				t.Fatalf("failure=%v checkpoint=%+v", err, checkpoint)
			}
		})
	}
}
func TestManagedAppRejectsWrongSpaceBeforeCreate(t *testing.T) {
	c, f := managedAppMock(t, "", 0)
	s := fixtureManagedSpec(c)
	s.Space.Identity.Creator = "other"
	if err := c.InitManagedApp(context.Background(), s, func(ManagedProgress) error { return nil }); err == nil || len(f.writes) != 0 {
		t.Fatal("foreign scope accepted")
	}
}
func TestManagedAppRejectsMissingOrInvalidFieldsBeforeCreate(t *testing.T) {
	c, f := managedAppMock(t, "", 0)
	s := fixtureManagedSpec(c)
	s.Records[0]["kind"] = ManagedFieldValue{Value: json.RawMessage(`"unknown"`)}
	if err := c.InitManagedApp(context.Background(), s, func(ManagedProgress) error { return nil }); err == nil || len(f.writes) != 0 {
		t.Fatal("invalid fixture accepted")
	}
}

func TestManagedAppRecoveryAfterUnknownRecordSubmission(t *testing.T) {
	c, f := managedAppMock(t, "", 0)
	f.failAfterInsert = true
	s := fixtureManagedSpec(c)
	var p ManagedProgress
	err := c.InitManagedApp(context.Background(), s, func(q ManagedProgress) error { p = q; return nil })
	if err == nil || p.Stage != "records_submitting" || f.inserts != 1 {
		t.Fatal("unknown submission fixture failed")
	}
	err = c.ResumeManagedApp(context.Background(), s, p, func(q ManagedProgress) error { p = q; return nil })
	if err != nil || p.Stage != "complete" || !reflect.DeepEqual(p.RecordIDs, []string{"10"}) || f.inserts != 1 || f.creates != 1 || f.deploys != 1 {
		t.Fatalf("recovery=%v checkpoint=%+v", err, p)
	}
}
func TestManagedAppRecoveryRefusesChangedRevisionAndNonmatchingRoster(t *testing.T) {
	for _, changed := range []bool{false, true} {
		c, f := managedAppMock(t, "", 0)
		f.failAfterInsert = true
		s := fixtureManagedSpec(c)
		var p ManagedProgress
		if err := c.InitManagedApp(context.Background(), s, func(q ManagedProgress) error { p = q; return nil }); err == nil {
			t.Fatal("fixture failed")
		}
		if changed {
			f.revision++
		} else {
			f.recorded["title"] = ManagedFieldValue{Value: json.RawMessage(`"other"`)}
		}
		writes := len(f.writes)
		if err := c.ResumeManagedApp(context.Background(), s, p, func(ManagedProgress) error { return nil }); err == nil || len(f.writes) != writes {
			t.Fatal("ambiguous recovery wrote remote state")
		}
	}
}
