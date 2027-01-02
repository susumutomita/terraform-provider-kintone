package provider

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/susumutomita/terraform-provider-kintone/internal/kintone"
)

type fakeSpaceAPI struct {
	current   kintone.Space
	readErr   error
	deleteErr error
	ref       kintone.ManagedSpace
	approved  bool
}

func (f *fakeSpaceAPI) Origin() string           { return "https://fixture.invalid" }
func (f *fakeSpaceAPI) ProvisioningUser() string { return "operator" }
func (f *fakeSpaceAPI) CreateSpace(_ context.Context, _ string, s kintone.SpaceSettings) (string, error) {
	f.current = kintone.Space{Identity: kintone.SpaceIdentity{ID: "42", ThreadID: "7", Creator: "operator"}, Settings: s}
	return "42", nil
}
func (f *fakeSpaceAPI) ReadSpace(context.Context, string) (kintone.Space, error) {
	return f.current, f.readErr
}
func (f *fakeSpaceAPI) UpdateManagedSpace(_ context.Context, ref kintone.ManagedSpace, s kintone.SpaceSettings) error {
	f.ref = ref
	f.current.Settings = s
	return nil
}
func (f *fakeSpaceAPI) DeleteManagedSpace(_ context.Context, ref kintone.ManagedSpace, approved bool) error {
	f.ref, f.approved = ref, approved
	return f.deleteErr
}

func TestSpaceResourceStateLifecycle(t *testing.T) {
	ctx := context.Background()
	f := &fakeSpaceAPI{}
	r := SpaceResource{client: f}
	var schemaResponse resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schemaResponse)
	s := schemaResponse.Schema
	members, ds := types.SetValueFrom(ctx, spaceMemberType, []spaceMemberModel{{
		types.StringValue("USER"), types.StringValue("operator"), types.BoolValue(true), types.BoolValue(false),
	}})
	if ds.HasError() {
		t.Fatal(ds)
	}
	m := spaceModel{TemplateID: types.StringValue("10"), Name: types.StringValue("fixture"), Private: types.BoolValue(true), Members: members, Delete: types.BoolValue(true), ID: types.StringUnknown(), Thread: types.StringUnknown(), Origin: types.StringUnknown(), Creator: types.StringUnknown(), Created: types.BoolUnknown()}
	p := tfsdk.Plan{Schema: s}
	if ds := p.Set(ctx, m); ds.HasError() {
		t.Fatal(ds)
	}
	create := resource.CreateResponse{State: tfsdk.State{Schema: s}}
	r.Create(ctx, resource.CreateRequest{Plan: p}, &create)
	if create.Diagnostics.HasError() {
		t.Fatal(create.Diagnostics)
	}
	var got spaceModel
	if ds := create.State.Get(ctx, &got); ds.HasError() {
		t.Fatal(ds)
	}
	if !got.Created.ValueBool() || got.ID.ValueString() != "42" || got.Thread.ValueString() != "7" || got.Origin.ValueString() != f.Origin() {
		t.Fatal("creation identity not checkpointed")
	}
	f.readErr = kintone.ErrSpaceNotFound
	invisible := resource.ReadResponse{State: create.State}
	r.Read(ctx, resource.ReadRequest{State: create.State}, &invisible)
	if !invisible.Diagnostics.HasError() || !strings.Contains(invisible.Diagnostics[0].Detail(), "42") {
		t.Fatal("invisible space was treated as deleted")
	}
	if ds := invisible.State.Get(ctx, &got); ds.HasError() || got.ID.ValueString() != "42" {
		t.Fatal("invisible space identity lost")
	}
	f.readErr = nil
	f.current.Settings.Name = "drifted"
	read := resource.ReadResponse{State: create.State}
	r.Read(ctx, resource.ReadRequest{State: create.State}, &read)
	if read.Diagnostics.HasError() {
		t.Fatal(read.Diagnostics)
	}
	if ds := read.State.Get(ctx, &got); ds.HasError() {
		t.Fatal(ds)
	}
	if got.Name.ValueString() != "drifted" {
		t.Fatal("drift was not refreshed")
	}
	update := resource.UpdateResponse{State: read.State}
	r.Update(ctx, resource.UpdateRequest{State: read.State, Plan: p}, &update)
	if update.Diagnostics.HasError() {
		t.Fatal(update.Diagnostics)
	}
	if f.current.Settings.Name != "fixture" || !f.ref.Created || f.ref.Identity.ID != "42" {
		t.Fatal("update did not use recorded ownership")
	}
	f.deleteErr = errors.New("space 42 still exists")
	var del resource.DeleteResponse
	r.Delete(ctx, resource.DeleteRequest{State: update.State}, &del)
	if !del.Diagnostics.HasError() || !f.approved || f.ref.Identity.ID != "42" {
		t.Fatal("failed deletion not reported")
	}
	f.deleteErr = nil
	del = resource.DeleteResponse{}
	r.Delete(ctx, resource.DeleteRequest{State: update.State}, &del)
	if del.Diagnostics.HasError() {
		t.Fatal(del.Diagnostics)
	}
	// A new resource created but not read back retains the returned ID.
	f.readErr = errors.New("read failed")
	create = resource.CreateResponse{State: tfsdk.State{Schema: s}}
	r.Create(ctx, resource.CreateRequest{Plan: p}, &create)
	if !create.Diagnostics.HasError() {
		t.Fatal("missing readback failure")
	}
	if ds := create.State.Get(ctx, &got); ds.HasError() {
		t.Fatal(ds)
	}
	if got.ID.ValueString() != "42" || !got.Thread.IsNull() {
		t.Fatal("partial identity not preserved")
	}
}

func TestSpaceImportIsNotSupported(t *testing.T) {
	if _, ok := NewSpaceResource().(resource.ResourceWithImportState); ok {
		t.Fatal("existing spaces must not be adopted for destruction")
	}
}

func TestOwnedSpacePrivacyRejectedBeforeUpdate(t *testing.T) {
	ctx := context.Background()
	f := &fakeSpaceAPI{current: kintone.Space{Settings: kintone.SpaceSettings{Private: true}}}
	r := SpaceResource{client: f}
	var sr resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &sr)
	members, ds := types.SetValueFrom(ctx, spaceMemberType, []spaceMemberModel{{types.StringValue("USER"), types.StringValue("operator"), types.BoolValue(true), types.BoolValue(false)}})
	if ds.HasError() {
		t.Fatal(ds)
	}
	prior := spaceModel{ID: types.StringValue("42"), AppName: types.StringValue("fixture"), AppStatus: types.StringValue("created"), Private: types.BoolValue(true), Members: members}
	state := tfsdk.State{Schema: sr.Schema}
	if d := state.Set(ctx, prior); d.HasError() {
		t.Fatal(d)
	}
	desired := prior
	desired.Private = types.BoolValue(false)
	plan := tfsdk.Plan{Schema: sr.Schema}
	if d := plan.Set(ctx, desired); d.HasError() {
		t.Fatal(d)
	}
	resp := resource.UpdateResponse{State: state}
	r.Update(ctx, resource.UpdateRequest{State: state, Plan: plan}, &resp)
	if !resp.Diagnostics.HasError() || resp.Diagnostics[0].Summary() != "Owned app requires a private space" || !f.current.Settings.Private || f.ref.Identity.ID != "" {
		t.Fatal("owned privacy guard did not stop remote update")
	}
}
