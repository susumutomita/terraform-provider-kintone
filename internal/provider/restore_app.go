package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/susumutomita/terraform-provider-kintone/internal/kintone"
)

type restoreAPI interface {
	ObserveOwnedDrift(context.Context, kintone.OwnedApp, kintone.ManagedAppSpec) (kintone.OwnedDrift, error)
	RestoreOwnedApp(context.Context, kintone.OwnedApp, kintone.ManagedAppSpec, kintone.ManagedProgress, func(kintone.ManagedProgress) error) error
}

func isRestorationStage(stage string) bool {
	return strings.HasPrefix(stage, "restor") || stage == "roster_restored"
}
func (r *AppResource) readRestoreDrift(ctx context.Context, m appModel, resp *resource.ReadResponse) {
	c, ok := r.client.(restoreAPI)
	if !ok {
		resp.Diagnostics.AddError("Restoration unsupported", "Provider client does not support owned restoration.")
		return
	}
	ref, err := managedReference(m)
	if err != nil || ref.AppID != m.ID.ValueString() {
		resp.Diagnostics.AddError("Owned app reference invalid", "No remote mutation.")
		return
	}
	rights, ds := payload(ctx, m)
	resp.Diagnostics.Append(ds...)
	if ds.HasError() {
		return
	}
	s, err := managedSpec(m, rights)
	if err != nil {
		resp.Diagnostics.AddError("Invalid managed configuration", err.Error())
		return
	}
	drift, err := c.ObserveOwnedDrift(ctx, ref, s)
	if m.InitialStage.ValueString() == "restore_deploy_submitting" && drift.OwnershipVerified {
		// Resume status verification even when the partially restored preview
		// no longer has the initial drift's revision delta.
		m.ManagedDrift = types.StringValue(`["unfinished_checkpoint"]`)
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
		return
	}
	if err != nil {
		if !drift.OwnershipVerified && !(drift.ParentVerified && errors.Is(err, kintone.ErrOwnedAppNotVisible)) {
			resp.Diagnostics.AddError("Owned app identity not confirmed", fmt.Sprintf("App %s: %s; restoration and destruction blocked until ownership is established.", ref.AppID, err.Error()))
			return
		}
		// Preserve the parent-owned identity so destroy can still reach its
		// independent ownership checks. Normal apply remains blocked by
		// Update before any remote write, rather than returning a no-op success.
		m.ManagedDrift = types.StringValue(`["restoration_blocked"]`)
		resp.Diagnostics.AddWarning("Cannot establish safe restoration", fmt.Sprintf("App %s: %s; no restoration writes are permitted.", ref.AppID, err.Error()))
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
		return
	}
	labels := drift.Labels()
	if isRestorationStage(m.InitialStage.ValueString()) && len(labels) == 0 {
		labels = append(labels, "unfinished_checkpoint")
	}
	b, _ := json.Marshal(labels)
	m.ManagedDrift = types.StringValue(string(b))
	// Desired record values and ACLs remain in configuration/state. The drift
	// categories expose the plan difference without copying observed records
	// or participant edits into Terraform's state/logs.
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
func (r *AppResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	var m, prior appModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() || !enabledManaged(m) || !m.RestoreAfterPlay.ValueBool() || m.ManagedSpace.IsUnknown() {
		return
	}
	if !m.ManagedSpace.Equal(prior.ManagedSpace) {
		return
	} // parent replacement retains own lifecycle
	if !m.ManagedFields.Equal(prior.ManagedFields) {
		resp.Diagnostics.AddError("Field schema changes require a new dedicated space", "Roster restoration does not rewrite fields.")
		return
	}
	if prior.RestoreAfterPlay.ValueBool() && prior.ManagedDrift.ValueString() == "[]" && sameManagedConfiguration(m, prior) && !isRestorationStage(prior.InitialStage.ValueString()) {
		return
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("managed_drift"), types.StringValue("[]"))...)
	for _, name := range []string{"initial_record_ids_json", "managed_revision", "initial_stage"} {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(name), types.StringUnknown())...)
	}
}
func (r *AppResource) restoreManaged(ctx context.Context, m, prior appModel, rights json.RawMessage, resp *resource.UpdateResponse) {
	if prior.ManagedDrift.ValueString() == `["restoration_blocked"]` {
		resp.Diagnostics.AddError("Cannot establish safe restoration", "Inspect the owned app preview, identity and effective privileges. No restoration writes are permitted.")
		return
	}
	c, ok := r.client.(restoreAPI)
	if !ok {
		resp.Diagnostics.AddError("Restoration unsupported", "Provider client does not support owned restoration.")
		return
	}
	ref, err := managedReference(m)
	if err != nil || ref.AppID != prior.ID.ValueString() {
		resp.Diagnostics.AddError("Owned app reference invalid", "No remote mutation.")
		return
	}
	s, err := managedSpec(m, rights)
	if err != nil {
		resp.Diagnostics.AddError("Invalid managed configuration", err.Error())
		return
	}
	// Preserve the actual old record IDs until observed/reconciled. Update
	// failures retain state rather than tainting/recreating an identity.
	m.ID = prior.ID
	m.InitialRecordIDs = prior.InitialRecordIDs
	m.ManagedRevision = prior.ManagedRevision
	if prior.InitialStage.ValueString() == "restore_deploy_submitting" && !sameManagedConfiguration(m, prior) {
		resp.Diagnostics.AddError("Deployment outcome unconfirmed", "Keep the exact desired configuration until the recorded deployment is resolved.")
		return
	}
	priorProgress := kintone.ManagedProgress{AppID: prior.ID.ValueString(), Revision: prior.ManagedRevision.ValueString(), Stage: prior.InitialStage.ValueString()}
	err = c.RestoreOwnedApp(ctx, ref, s, priorProgress, func(p kintone.ManagedProgress) error {
		m.ID = types.StringValue(p.AppID)
		m.ManagedRevision = types.StringValue(p.Revision)
		m.InitialStage = types.StringValue(p.Stage)
		if len(p.RecordIDs) > 0 || p.Stage == "complete" {
			b, _ := json.Marshal(p.RecordIDs)
			m.InitialRecordIDs = types.StringValue(string(b))
		}
		if p.Stage == "complete" {
			m.ManagedDrift = types.StringValue("[]")
		} else {
			m.ManagedDrift = types.StringValue(`["unfinished_checkpoint"]`)
		}
		ds := resp.State.Set(ctx, &m)
		resp.Diagnostics.Append(ds...)
		if ds.HasError() {
			return errors.New("cannot checkpoint restoration")
		}
		return nil
	})
	if err != nil {
		resp.Diagnostics.AddError("Owned app restoration incomplete", fmt.Sprintf("App %s remains owned: %s", ref.AppID, err.Error()))
	}
}
