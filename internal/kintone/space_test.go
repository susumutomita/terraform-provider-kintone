package kintone

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// A private, synthetic space fixture. No requests leave the TLS test server.
func TestManagedSpaceLifecycle(t *testing.T) {
	var mu sync.Mutex
	exists, rejectDelete, keepOnDelete, hidden := false, false, false, false
	settings := SpaceSettings{Name: "fixture", Private: true, Members: []SpaceMember{sampleSpaceMember("USER", "operator", true)}}
	deletes, writes := 0, 0
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "POST /k/v1/template/space.json":
			var body struct {
				ID        string
				Name      string
				IsPrivate bool
				IsGuest   bool
				Members   []SpaceMember
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body.ID != "10" || body.Name != "fixture" || !body.IsPrivate || body.IsGuest || len(body.Members) != 1 {
				t.Error("unexpected create payload")
			}
			exists = true
			fmt.Fprint(w, `{"id":"42"}`)
		case "GET /k/v1/space.json":
			if r.URL.Query().Get("id") != "42" {
				t.Error("unexpected ID")
			}
			if !exists || hidden {
				w.WriteHeader(404)
				fmt.Fprint(w, `{"code":"MOCK_SPACE_NOT_FOUND"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "42", "defaultThread": "7", "name": settings.Name, "isPrivate": settings.Private, "isGuest": false, "creator": map[string]string{"code": "operator"}})
		case "GET /k/v1/space/members.json":
			_ = json.NewEncoder(w).Encode(map[string]any{"members": settings.Members})
		case "PUT /k/v1/space.json":
			writes++
			var body struct {
				ID        string
				Name      string
				IsPrivate bool
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.ID != "42" {
				t.Error("unexpected update ID")
			}
			settings.Name, settings.Private = body.Name, body.IsPrivate
			fmt.Fprint(w, `{}`)
		case "PUT /k/v1/space/members.json":
			writes++
			var body struct {
				ID      string
				Members []SpaceMember
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.ID != "42" {
				t.Error("unexpected member ID")
			}
			settings.Members = body.Members
			fmt.Fprint(w, `{}`)
		case "DELETE /k/v1/space.json":
			deletes++
			var body struct{ ID string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.ID != "42" {
				t.Error("unexpected delete ID")
			}
			if rejectDelete {
				w.WriteHeader(403)
				fmt.Fprint(w, `{"code":"FAKE_TEST_PASSWORD","message":"fake-test-password"}`)
				return
			}
			if !keepOnDelete {
				exists = false
			}
			fmt.Fprint(w, `{}`)
		default:
			t.Error("unexpected route")
			w.WriteHeader(500)
		}
	})
	ctx := context.Background()
	id, err := c.CreateSpace(ctx, "10", settings)
	if err != nil || id != "42" {
		t.Fatalf("%q %v", id, err)
	}
	observed, err := c.ReadSpace(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	ref := ManagedSpace{Origin: c.Origin(), Created: true, Identity: observed.Identity}
	desired := SpaceSettings{Name: "changed", Private: true, Members: []SpaceMember{sampleSpaceMember("USER", "operator", true), sampleSpaceMember("USER", "fixture-user", false)}}
	if err := c.UpdateManagedSpace(ctx, ref, desired); err != nil {
		t.Fatal(err)
	}
	if err := c.UpdateManagedSpace(ctx, ref, desired); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if writes != 2 {
		t.Error("unexpected redundant update")
	}
	mu.Unlock()
	for _, bad := range []ManagedSpace{
		{Origin: c.Origin(), Created: false, Identity: ref.Identity},
		{Origin: "https://other.invalid", Created: true, Identity: ref.Identity},
		{Origin: c.Origin(), Created: true, Identity: SpaceIdentity{"42", "8", "operator"}},
	} {
		if c.DeleteManagedSpace(ctx, bad, true) == nil {
			t.Fatal("unowned resource accepted")
		}
	}
	if c.DeleteManagedSpace(ctx, ref, false) == nil {
		t.Fatal("deletion without opt-in accepted")
	}
	mu.Lock()
	if deletes != 0 {
		t.Error("unauthorized deletion sent")
	}
	hidden = true
	mu.Unlock()
	if err := c.DeleteManagedSpace(ctx, ref, true); err == nil {
		t.Fatal("invisible resource was treated as absent")
	}
	mu.Lock()
	if deletes != 0 {
		t.Error("delete attempted while identity invisible")
	}
	hidden = false
	rejectDelete = true
	mu.Unlock()
	err = c.DeleteManagedSpace(ctx, ref, true)
	if err == nil || !strings.Contains(err.Error(), "42") || strings.Contains(err.Error(), "PASSWORD") || strings.Contains(err.Error(), "fake-test-password") {
		t.Fatalf("unexpected diagnostic: %v", err)
	}
	mu.Lock()
	rejectDelete = false
	keepOnDelete = true
	mu.Unlock()
	if err = c.DeleteManagedSpace(ctx, ref, true); err == nil || !strings.Contains(err.Error(), "42") {
		t.Fatalf("missing verification error: %v", err)
	}
	mu.Lock()
	keepOnDelete = false
	mu.Unlock()
	if err = c.DeleteManagedSpace(ctx, ref, true); err != nil {
		t.Fatal(err)
	}
	if err = c.DeleteManagedSpace(ctx, ref, true); err == nil {
		t.Fatal("absence before an acknowledged delete is unconfirmed")
	}
	mu.Lock()
	if deletes != 3 || exists {
		t.Error("delete not idempotent")
	}
	mu.Unlock()
}
