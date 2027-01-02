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
	if p, e := PlanOwnedRestore(OwnedApp{Baseline: b}, s, live, preview); e != nil || !reflect.DeepEqual(p, RestorePlan{Revert: true}) {
		t.Fatalf("unexplained draft must be discarded before a deployment: %+v %v", p, e)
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
	if p, e := PlanOwnedRestore(OwnedApp{Baseline: b}, s, live, preview); e != nil || !reflect.DeepEqual(p, RestorePlan{Revert: true}) {
		t.Fatalf("unrelated draft must be discarded: %+v %v", p, e)
	}
	live.Fields = cloneRawMap(live.Fields)
	live.Fields["added"] = json.RawMessage(`{"type":"NUMBER"}`)
	if _, e := PlanOwnedRestore(OwnedApp{Baseline: b}, s, live, live); e == nil {
		t.Fatal("deployed field change accepted")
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

func value(v string) ManagedFieldValue { return ManagedFieldValue{Value: json.RawMessage(v)} }

// An emptied list is a declared roster too: every row goes.
func TestPlanRosterRestoreEmptyTarget(t *testing.T) {
	s := restorationFixture()
	s.Records = []map[string]ManagedFieldValue{}
	p, e := PlanRosterRestore(s, []CurrentRosterRecord{{ID: "11", Revision: "4", Values: map[string]ManagedFieldValue{"title": value(`""`)}}})
	if e != nil || !reflect.DeepEqual(p, RosterPlan{DeleteIDs: []string{"11"}, DeleteRevisions: []string{"4"}}) {
		t.Fatalf("plan=%+v err=%v", p, e)
	}
}

// Two rows that swapped their second unique value block each other as updates.
func TestPlanRosterRestoreReleasesUniqueValues(t *testing.T) {
	s := restorationFixture()
	s.Fields = append(s.Fields, FormField{Type: "SINGLE_LINE_TEXT", Code: "badge", Label: "Badge", Unique: true})
	s.Records[0]["badge"], s.Records[1]["badge"] = value(`"A"`), value(`"B"`)
	row := func(id, title, kind, tags, badge string) CurrentRosterRecord {
		return CurrentRosterRecord{ID: id, Revision: "2", Values: map[string]ManagedFieldValue{"title": value(title), "kind": value(kind), "tags": value(tags), "badge": value(badge)}}
	}
	p, e := PlanRosterRestore(s, []CurrentRosterRecord{row("1", `"sample"`, `"one"`, `["a"]`, `"B"`), row("2", `"second"`, `"two"`, `[]`, `"A"`)})
	if e != nil || len(p.Updates) != 0 || len(p.Inserts) != 2 || !reflect.DeepEqual(p.DeleteIDs, []string{"1", "2"}) {
		t.Fatalf("plan=%+v err=%v", p, e)
	}
}
