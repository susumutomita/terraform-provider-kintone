package kintone

import (
	"encoding/json"
	"reflect"
	"testing"
)

func restorationFixture() ManagedAppSpec {
	s := fixtureManagedSpec()
	s.Rights = json.RawMessage(`[{"entity":{"type":"USER","code":"operator"},"appEditable":true,"recordViewable":true,"recordAddable":true,"recordEditable":true,"recordDeletable":true}]`)
	s.RecordRights = []RecordRight{{FilterCond: `kind = "one"`, Entities: []RecordPermission{{Entity: Entity{"USER", "operator"}, Viewable: true, Editable: true, Deletable: true}}}, {FilterCond: "", Entities: []RecordPermission{{Entity: Entity{"USER", "operator"}, Viewable: true, Editable: true, Deletable: true}}}}
	s.Records = append(s.Records, map[string]ManagedFieldValue{"title": {Value: json.RawMessage(`"second"`)}, "kind": {Value: json.RawMessage(`"two"`)}, "tags": {Value: json.RawMessage(`[]`)}})
	return s
}
func TestRestorePlanDeployedAndPending(t *testing.T) {
	s, b := restorationFixture(), fixtureBaseline()
	steps, err := InitialMutationPlan(b, s)
	if err != nil {
		t.Fatal(err)
	}
	live := expectedPrefix(t, b, s, steps, len(steps))
	live.Revision = "20"
	live.RecordACL = json.RawMessage(`[]`)
	preview := live
	preview.Revision = "21"
	preview.FieldACL = json.RawMessage(`[]`)
	plan, err := PlanOwnedRestore(OwnedApp{Space: s.Space, AppID: "42", Baseline: b}, s, live, preview)
	if err != nil || !plan.Deploy || !plan.PendingWrite || !reflect.DeepEqual(plan.PreviewWrites, []string{"record", "field"}) {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	preview.Revision = "22"
	if _, e := PlanOwnedRestore(OwnedApp{Baseline: b}, s, live, preview); e == nil {
		t.Fatal("unexplained deploy revision accepted")
	}
}
func TestRestorePlanDraftOnlyNeverDeploys(t *testing.T) {
	s, b := restorationFixture(), fixtureBaseline()
	steps, _ := InitialMutationPlan(b, s)
	live := expectedPrefix(t, b, s, steps, len(steps))
	preview := live
	preview.Revision = "18"
	preview.RecordACL = json.RawMessage(`[]`)
	plan, err := PlanOwnedRestore(OwnedApp{Baseline: b}, s, live, preview)
	if err != nil || plan.Deploy || !plan.PendingWrite || len(plan.PreviewWrites) != 0 {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	preview.Settings = cloneRawMap(preview.Settings)
	preview.Settings["theme"] = json.RawMessage(`"RED"`)
	if _, e := PlanOwnedRestore(OwnedApp{Baseline: b}, s, live, preview); e == nil {
		t.Fatal("unrelated preview setting accepted")
	}
}
func TestPlanRosterRestoreExactRevision(t *testing.T) {
	s := restorationFixture()
	existing := []CurrentRosterRecord{
		{ID: "11", Revision: "4", Values: map[string]ManagedFieldValue{"title": {Value: json.RawMessage(`"sample"`)}, "kind": {Value: json.RawMessage(`"two"`)}, "tags": {Value: json.RawMessage(`["a"]`)}}},
		{ID: "13", Revision: "2", Values: map[string]ManagedFieldValue{"title": {Value: json.RawMessage(`"extra"`)}, "kind": {Value: json.RawMessage(`"one"`)}, "tags": {Value: json.RawMessage(`[]`)}}},
	}
	p, e := PlanRosterRestore(s, existing)
	if e != nil || len(p.Updates) != 1 || p.Updates[0].ID != "11" || p.Updates[0].Revision != "4" || len(p.Updates[0].Record) != 1 || len(p.Inserts) != 1 || !reflect.DeepEqual(p.DeleteIDs, []string{"13"}) || !reflect.DeepEqual(p.DeleteRevisions, []string{"2"}) {
		t.Fatalf("plan=%+v err=%v", p, e)
	}
	existing[0].Revision = ""
	if _, e := PlanRosterRestore(s, existing); e == nil {
		t.Fatal("unknown revision accepted")
	}
}
func TestRestoreRequiresExplicitRosterPermissions(t *testing.T) {
	s := fixtureManagedSpec()
	if ValidateRestoreSpec(s) == nil {
		t.Fatal("incomplete provisioning access accepted")
	}
	s = restorationFixture()
	if e := ValidateRestoreSpec(s); e != nil {
		t.Fatal(e)
	}
}
