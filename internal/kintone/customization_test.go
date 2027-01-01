package kintone

import "testing"

func TestValidateScripts(t *testing.T) {
	ok := Script{Name: "panel.js", Content: "1;"}
	if err := validateScripts([]Script{ok, {Name: "b.js", Content: "2;"}}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]Script{{ok, ok}, {{Name: "a/b.js", Content: "1;"}}, {{Name: "a.css", Content: "1;"}}, {{Name: "a.js"}}, {{Name: "a.js", Content: "\xff"}}} {
		if validateScripts(bad) == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
}

func TestSameCustomization(t *testing.T) {
	want := desiredCustomization([]Script{{Name: "a.js", Content: "1;"}, {Name: "b.js", Content: "2;"}})
	swapped := desiredCustomization([]Script{{Name: "b.js", Content: "2;"}, {Name: "a.js", Content: "1;"}})
	styled := want
	styled.Others = []LoadedFile{{URL: "https://fixture.invalid/a.css"}}
	hidden := want
	hidden.Scope = "ADMIN"
	for _, other := range []Customization{swapped, styled, hidden, {Scope: "ALL"}} {
		if sameCustomization(want, other) {
			t.Fatalf("difference not seen: %+v", other)
		}
	}
	if !sameCustomization(want, want) || !sameCustomization(Customization{}, Customization{Scope: "NONE"}) {
		t.Fatal("equal customizations differ")
	}
}
