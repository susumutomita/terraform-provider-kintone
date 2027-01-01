package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/susumutomita/terraform-provider-kintone/internal/kintone"
)

type spaceAPI interface {
	Origin() string
	ProvisioningUser() string
	CreateSpace(context.Context, string, kintone.SpaceSettings) (string, error)
	ReadSpace(context.Context, string) (kintone.Space, error)
	UpdateManagedSpace(context.Context, kintone.ManagedSpace, kintone.SpaceSettings) error
	DeleteManagedSpace(context.Context, kintone.ManagedSpace, bool) error
}

type SpaceResource struct{ client spaceAPI }

var _ resource.ResourceWithConfigure = &SpaceResource{}

func NewSpaceResource() resource.Resource { return &SpaceResource{} }
func (r *SpaceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_space"
}

type spaceModel struct {
	ID         types.String `tfsdk:"id"`
	TemplateID types.String `tfsdk:"template_id"`
	Name       types.String `tfsdk:"name"`
	Private    types.Bool   `tfsdk:"is_private"`
	Members    types.Set    `tfsdk:"members"`
	Delete     types.Bool   `tfsdk:"delete_on_destroy"`
	Created    types.Bool   `tfsdk:"created_by_provider"`
	Origin     types.String `tfsdk:"origin"`
	Thread     types.String `tfsdk:"default_thread_id"`
	Creator    types.String `tfsdk:"creator"`
}

type spaceMemberModel struct {
	Type        types.String `tfsdk:"entity_type"`
	Code        types.String `tfsdk:"entity_code"`
	Admin       types.Bool   `tfsdk:"is_admin"`
	IncludeSubs types.Bool   `tfsdk:"include_subs"`
}

var spaceMemberType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"entity_type": types.StringType, "entity_code": types.StringType, "is_admin": types.BoolType, "include_subs": types.BoolType,
}}

func (r *SpaceResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	computed := func() schema.StringAttribute {
		return schema.StringAttribute{Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}}
	}
	b := func(defaultValue bool) schema.BoolAttribute {
		return schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(defaultValue)}
	}
	resp.Schema = schema.Schema{
		Description: "Creates a normal kintone space from a template. Deletion is opt-in and restricted to the created space.",
		Attributes: map[string]schema.Attribute{
			"id": computed(), "origin": computed(), "creator": computed(), "default_thread_id": computed(),
			"created_by_provider": schema.BoolAttribute{Computed: true, PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()}},
			"template_id":         schema.StringAttribute{Required: true, PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
			"name":                schema.StringAttribute{Required: true},
			"is_private":          b(true), "delete_on_destroy": b(false),
			"members": schema.SetNestedAttribute{Required: true, NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"entity_type": schema.StringAttribute{Required: true}, "entity_code": schema.StringAttribute{Required: true}, "is_admin": schema.BoolAttribute{Required: true}, "include_subs": schema.BoolAttribute{Required: true},
			}}},
		},
	}
}

func (r *SpaceResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(spaceAPI)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", "Expected kintone client.")
		return
	}
	r.client = c
}

func spaceSettings(ctx context.Context, m spaceModel) (kintone.SpaceSettings, diag.Diagnostics) {
	var ds diag.Diagnostics
	var result kintone.SpaceSettings
	if m.Name.IsUnknown() || m.Name.IsNull() || m.Private.IsUnknown() || m.Private.IsNull() ||
		m.Members.IsUnknown() || m.Members.IsNull() {
		ds.AddError("Unresolved space settings", "Name, privacy and members must be known.")
		return result, ds
	}
	result.Name = m.Name.ValueString()
	result.Private = m.Private.ValueBool()
	var members []spaceMemberModel
	ds.Append(m.Members.ElementsAs(ctx, &members, false)...)
	if ds.HasError() {
		return result, ds
	}
	for _, member := range members {
		if member.Type.IsNull() || member.Code.IsNull() || member.Admin.IsNull() || member.IncludeSubs.IsNull() ||
			member.Type.IsUnknown() || member.Code.IsUnknown() || member.Admin.IsUnknown() || member.IncludeSubs.IsUnknown() {
			ds.AddError("Unresolved space member", "All member properties must be known.")
			return result, ds
		}
		var v kintone.SpaceMember
		v.Entity.Type = member.Type.ValueString()
		v.Entity.Code = member.Code.ValueString()
		v.IsAdmin, v.IncludeSubs = member.Admin.ValueBool(), member.IncludeSubs.ValueBool()
		result.Members = append(result.Members, v)
	}
	return result, ds
}

func assignSpaceSettings(ctx context.Context, m *spaceModel, settings kintone.SpaceSettings) diag.Diagnostics {
	m.Name = types.StringValue(settings.Name)
	m.Private = types.BoolValue(settings.Private)
	members := make([]spaceMemberModel, 0, len(settings.Members))
	for _, member := range settings.Members {
		members = append(members, spaceMemberModel{types.StringValue(member.Entity.Type), types.StringValue(member.Entity.Code), types.BoolValue(member.IsAdmin), types.BoolValue(member.IncludeSubs)})
	}
	set, ds := types.SetValueFrom(ctx, spaceMemberType, members)
	m.Members = set
	return ds
}

func (m spaceModel) ref() kintone.ManagedSpace {
	return kintone.ManagedSpace{
		Origin: m.Origin.ValueString(), Created: m.Created.ValueBool(),
		Identity: kintone.SpaceIdentity{ID: m.ID.ValueString(), ThreadID: m.Thread.ValueString(), Creator: m.Creator.ValueString()},
	}
}

func (r *SpaceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m spaceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	settings, ds := spaceSettings(ctx, m)
	resp.Diagnostics.Append(ds...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := r.client.CreateSpace(ctx, m.TemplateID.ValueString(), settings)
	if err != nil {
		resp.Diagnostics.AddError("Space creation failed", err.Error())
		return
	}
	m.ID, m.Origin = types.StringValue(id), types.StringValue(r.client.Origin())
	m.Creator, m.Created = types.StringValue(r.client.ProvisioningUser()), types.BoolValue(true)
	m.Thread = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	observed, err := r.client.ReadSpace(ctx, id)
	if err != nil || observed.Identity.Creator != m.Creator.ValueString() {
		resp.Diagnostics.AddError("Space identity not confirmed", fmt.Sprintf("Space %s was created but could not be verified. Its ID is retained; inspect before retrying.", id))
		return
	}
	m.Thread = types.StringValue(observed.Identity.ThreadID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if kintone.PlanSpaceChanges(observed.Settings, settings) != (kintone.SpaceChanges{}) {
		resp.Diagnostics.AddError("Space settings not confirmed", fmt.Sprintf("Space %s did not match the requested configuration; state was retained.", id))
	}
}

func (r *SpaceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m spaceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !m.Created.ValueBool() || m.Origin.ValueString() != r.client.Origin() ||
		m.Creator.ValueString() != r.client.ProvisioningUser() || m.Thread.IsNull() || m.Thread.IsUnknown() {
		resp.Diagnostics.AddError("Space ownership not confirmed", fmt.Sprintf("Space %s: retaining state rather than adopting a different or unverified space.", m.ID.ValueString()))
		return
	}
	observed, err := r.client.ReadSpace(ctx, m.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Space read failed", fmt.Sprintf("Space %s: %s", m.ID.ValueString(), err.Error()))
		return
	}
	if err := kintone.VerifySpaceIdentity(observed.Identity, m.ref().Identity); err != nil {
		resp.Diagnostics.AddError("Space identity changed", fmt.Sprintf("Space %s: %s", m.ID.ValueString(), err.Error()))
		return
	}
	resp.Diagnostics.Append(assignSpaceSettings(ctx, &m, observed.Settings)...)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}

func (r *SpaceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, prior spaceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	desired, ds := spaceSettings(ctx, m)
	resp.Diagnostics.Append(ds...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.UpdateManagedSpace(ctx, prior.ref(), desired); err != nil {
		resp.Diagnostics.AddError("Space update failed", err.Error())
		return
	}
	m.ID, m.Origin, m.Creator, m.Thread, m.Created = prior.ID, prior.Origin, prior.Creator, prior.Thread, prior.Created
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *SpaceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m spaceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.DeleteManagedSpace(ctx, m.ref(), m.Delete.ValueBool()); err != nil {
		resp.Diagnostics.AddError("Space deletion not confirmed", fmt.Sprintf("Space %s: %s", m.ID.ValueString(), err.Error()))
	}
}
