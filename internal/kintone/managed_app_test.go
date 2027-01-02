package kintone

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"testing"
)

func fixtureManagedSpec() ManagedAppSpec {
	return ManagedAppSpec{
		Space: ManagedSpace{Origin: "https://fixture.invalid", Created: true, Identity: SpaceIdentity{ID: "20", ThreadID: "30", Creator: "operator"}},
		Name:  "Fixture", Description: "Synthetic",
		Rights:       json.RawMessage(`[{"entity":{"type":"USER","code":"operator"},"appEditable":true,"recordViewable":true,"recordAddable":true}]`),
		Fields:       []FormField{{Type: "SINGLE_LINE_TEXT", Code: "title", Label: "Title", Required: true, Unique: true}, {Type: "DROP_DOWN", Code: "kind", Label: "Kind", Options: []string{"one", "two"}}, {Type: "CHECK_BOX", Code: "tags", Label: "Tags", Options: []string{"a", "b"}}},
		RecordRights: []RecordRight{{FilterCond: `kind = "one"`, Entities: []RecordPermission{{Entity: Entity{"USER", "operator"}, Viewable: true}}}},
		FieldRights:  []FieldRight{{Code: "title", Entities: []FieldPermission{{Entity: Entity{"USER", "operator"}, Accessibility: "WRITE"}}}},
		Records:      []map[string]ManagedFieldValue{{"title": {Value: json.RawMessage(`"sample"`)}, "kind": {Value: json.RawMessage(`"one"`)}, "tags": {Value: json.RawMessage(`["a"]`)}}},
		Pending:      &PendingACL{Kind: "record", Rights: json.RawMessage(`[{"filterCond":"kind = \"two\"","entities":[{"entity":{"type":"USER","code":"operator"},"viewable":true}]}]`)},
	}
}
func fixtureBaseline() AppBaseline {
	return AppBaseline{Revision: "10", Settings: map[string]json.RawMessage{"name": json.RawMessage(`"Fixture"`), "description": json.RawMessage(`""`), "theme": json.RawMessage(`"BLUE"`)}, Fields: map[string]json.RawMessage{"system": json.RawMessage(`{"type":"RECORD_NUMBER","code":"system","label":"System"}`)}, AppACL: json.RawMessage(`[]`), RecordACL: json.RawMessage(`[]`), FieldACL: json.RawMessage(`[]`)}
}
func expectedPrefix(t *testing.T, b AppBaseline, s ManagedAppSpec, steps []string, n int) AppBaseline {
	t.Helper()
	out := b
	out.Settings = cloneRawMap(b.Settings)
	out.Fields = cloneRawMap(b.Fields)
	out.Revision = strconv.Itoa(10 + n)
	for _, step := range steps[:n] {
		switch step {
		case "fields_added":
			for k, v := range fieldProperties(s.Fields) {
				out.Fields[k] = canonicalValue(v)
			}
		case "settings_saved":
			out.Settings = expectedSettings(b, s)
		case "app_acl_saved":
			out.AppACL = s.Rights
		case "record_acl_saved":
			out.RecordACL = canonicalValue(s.RecordRights)
		case "field_acl_saved":
			out.FieldACL = canonicalValue(s.FieldRights)
		default:
			t.Fatalf("unknown step")
		}
	}
	return out
}
func TestInitialMutationPlanAndEveryPrefix(t *testing.T) {
	s, b := fixtureManagedSpec(), fixtureBaseline()
	steps, err := InitialMutationPlan(b, s)
	want := []string{"fields_added", "settings_saved", "app_acl_saved", "record_acl_saved", "field_acl_saved"}
	if err != nil || !reflect.DeepEqual(steps, want) {
		t.Fatalf("plan %v err %v", steps, err)
	}
	for n := 0; n <= len(steps); n++ {
		got := expectedPrefix(t, b, s, steps, n)
		observed, e := MatchInitialPrefix(b, got, s, steps, false)
		if e != nil || observed != n {
			t.Fatalf("prefix %d -> %d, %v", n, observed, e)
		}
		got.Settings["theme"] = json.RawMessage(`"RED"`)
		if _, e = MatchInitialPrefix(b, got, s, steps, false); e == nil {
			t.Fatal("unrelated edit accepted")
		}
	}
	got := expectedPrefix(t, b, s, steps, len(steps))
	got.Revision = "16"
	got.RecordACL = s.Pending.Rights
	if n, e := MatchInitialPrefix(b, got, s, steps, true); e != nil || n != len(steps) {
		t.Fatal("pending ACL not positively recognized")
	}
	if _, e := MatchInitialPrefix(b, got, s, steps, false); e == nil {
		t.Fatal("pending ACL mistaken for live")
	}
}
func TestInitialMutationPlanRejectsUnsafeOrInvalidSpec(t *testing.T) {
	for _, change := range []func(*ManagedAppSpec){
		func(s *ManagedAppSpec) { s.Records[0]["kind"] = ManagedFieldValue{Value: json.RawMessage(`"unknown"`)} },
		func(s *ManagedAppSpec) { s.Fields[0].Unique = false },
		func(s *ManagedAppSpec) { s.Rights = json.RawMessage(`[]`) },
		func(s *ManagedAppSpec) { s.Fields[0].Code = "system" },
		func(s *ManagedAppSpec) {
			s.Records = nil
			s.Rights = json.RawMessage(`[{"entity":{"type":"USER","code":"operator"},"appEditable":true}]`)
		},
	} {
		s := fixtureManagedSpec()
		change(&s)
		if _, err := InitialMutationPlan(fixtureBaseline(), s); err == nil {
			t.Fatal("unsafe/invalid spec accepted")
		}
	}
}
func TestRecoverRosterRequiresExactPositiveProof(t *testing.T) {
	for _, v := range []struct {
		title string
		want  bool
	}{{"sample", true}, {"other", false}} {
		c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/k/v1/records.json" || r.URL.Query().Get("query") != "limit 2" {
				t.Error("unexpected/unbounded recovery request")
			}
			fmt.Fprintf(w, `{"records":[{"$id":{"value":"10"},"title":{"type":"SINGLE_LINE_TEXT","value":%q},"kind":{"type":"DROP_DOWN","value":"one"},"tags":{"type":"CHECK_BOX","value":["a"]}}]}`, v.title)
		})
		ids, err := c.recoverManagedRecordIDs(context.Background(), "42", fixtureManagedSpec())
		if v.want && (err != nil || !reflect.DeepEqual(ids, []string{"10"})) || !v.want && err == nil {
			t.Fatalf("recovery %v err %v", ids, err)
		}
	}
}

// kintone keeps radio buttons required, whatever the configuration leaves out.
func TestRadioButtonRequiredFlagIsFixed(t *testing.T) {
	f := FormField{Type: "RADIO_BUTTON", Code: "size", Label: "Size", Options: []string{"S", "M"}}
	sent := fieldProperties([]FormField{f})["size"].(map[string]any)
	if sent["required"] != true || !matchConfiguredField(canonicalValue(sent), f) {
		t.Fatalf("radio button cannot be confirmed: %v", sent)
	}
}
