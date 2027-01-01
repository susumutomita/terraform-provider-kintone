package kintone

import "testing"

func sampleSpaceMember(typ, code string, admin bool) SpaceMember {
	var m SpaceMember
	m.Entity.Type, m.Entity.Code, m.IsAdmin = typ, code, admin
	return m
}

func TestSpaceSettingsValidation(t *testing.T) {
	admin := sampleSpaceMember("USER", "fixture-admin", true)
	user := sampleSpaceMember("USER", "fixture-member", false)
	good := SpaceSettings{Name: "fixture", Private: true, Members: []SpaceMember{admin, user}}
	if err := ValidateSpaceSettings(good, "fixture-admin"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []SpaceSettings{
		{Name: "fixture", Members: []SpaceMember{user}},
		{Name: "fixture", Members: []SpaceMember{admin, admin}},
		{Name: "", Members: []SpaceMember{admin}},
	} {
		if ValidateSpaceSettings(bad, "fixture-admin") == nil {
			t.Fatal("invalid space settings accepted")
		}
	}
}

func TestPlanSpaceChanges(t *testing.T) {
	admin := sampleSpaceMember("USER", "fixture-admin", true)
	user := sampleSpaceMember("USER", "fixture-member", false)
	current := SpaceSettings{Name: "fixture", Private: true, Members: []SpaceMember{admin, user}}
	desired := SpaceSettings{Name: "fixture", Private: true, Members: []SpaceMember{user, admin}}
	if got := PlanSpaceChanges(current, desired); got != (SpaceChanges{}) {
		t.Fatalf("unchanged settings: %+v", got)
	}
	desired.Private = false
	desired.Members = []SpaceMember{admin}
	if got := PlanSpaceChanges(current, desired); got != (SpaceChanges{Settings: true, Members: true}) {
		t.Fatalf("missing change: %+v", got)
	}
	if current.Members[0] != admin || current.Members[1] != user {
		t.Fatal("comparison mutated input")
	}
}
