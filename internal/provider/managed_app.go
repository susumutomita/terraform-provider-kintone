package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/susumutomita/terraform-provider-kintone/internal/kintone"
)

type managedAppAPI interface {
	EnsureOwnedApp(context.Context, kintone.OwnedApp, kintone.ManagedAppSpec, func(kintone.ManagedProgress) error) error
	ReadManagedApp(context.Context, string, kintone.ManagedSpace, string) (kintone.ManagedObservation, error)
}

func jsonValue(v types.String, fallback string) string {
	if v.IsNull() || v.ValueString() == "" {
		return fallback
	}
	return v.ValueString()
}
func enabledManaged(m appModel) bool {
	return m.ManagedSpace.IsUnknown() || jsonValue(m.ManagedSpace, "null") != "null"
}
func hasManagedConfig(m appModel) bool {
	return m.RestoreAfterPlay.ValueBool() || jsonValue(m.ManagedFields, "[]") != "[]" || jsonValue(m.ManagedRecords, "[]") != "[]" || jsonValue(m.RecordRights, "[]") != "[]" || jsonValue(m.FieldRights, "[]") != "[]" || jsonValue(m.PendingACL, "null") != "null" || jsonValue(m.DesktopJS, "[]") != "[]"
}
func decodeManaged(v types.String, fallback string, out any) error {
	if v.IsUnknown() {
		return errors.New("managed app JSON must be known")
	}
	d := json.NewDecoder(bytes.NewBufferString(jsonValue(v, fallback)))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil || d.Decode(new(any)) != io.EOF {
		return errors.New("invalid managed app JSON shape")
	}
	return nil
}
func managedReference(m appModel) (kintone.OwnedApp, error) {
	var ref kintone.OwnedApp
	if err := decodeManaged(m.ManagedSpace, "null", &ref); err != nil {
		return ref, err
	}
	if !ref.Space.Created || ref.Space.Origin == "" || ref.Space.Identity.ID == "" || ref.Space.Identity.ThreadID == "" || ref.Space.Identity.Creator == "" || ref.AppID == "" || ref.Baseline.Revision == "" {
		return ref, errors.New("reference kintone_space.app_reference_json")
	}
	return ref, nil
}
func managedSpace(m appModel) (kintone.ManagedSpace, error) {
	ref, err := managedReference(m)
	return ref.Space, err
}
func pendingKind(m appModel) (string, error) {
	var p *kintone.PendingACL
	if err := decodeManaged(m.PendingACL, "null", &p); err != nil {
		return "", err
	}
	if p == nil {
		return "", nil
	}
	return p.Kind, nil
}
func managedSpec(m appModel, rights json.RawMessage) (kintone.ManagedAppSpec, error) {
	var s kintone.ManagedAppSpec
	var err error
	if s.Space, err = managedSpace(m); err != nil {
		return s, err
	}
	if jsonValue(m.InitialFields, "[]") != "[]" || jsonValue(m.InitialRecords, "[]") != "[]" {
		return s, errors.New("legacy initialization and managed-space mode cannot be combined")
	}
	s.Name = m.Name.ValueString()
	s.Description = m.Description.ValueString()
	s.Rights = rights
	for _, d := range []struct {
		v        types.String
		fallback string
		out      any
	}{{m.ManagedFields, "[]", &s.Fields}, {m.ManagedRecords, "[]", &s.Records}, {m.RecordRights, "[]", &s.RecordRights}, {m.FieldRights, "[]", &s.FieldRights}, {m.PendingACL, "null", &s.Pending}, {m.DesktopJS, "[]", &s.Scripts}} {
		if err = decodeManaged(d.v, d.fallback, d.out); err != nil {
			return s, err
		}
	}
	err = kintone.ValidateManagedAppSpec(s)
	if err == nil && m.RestoreAfterPlay.ValueBool() {
		err = kintone.ValidateRestoreSpec(s)
	}
	return s, err
}
func (r *AppResource) createManaged(ctx context.Context, m appModel, rights json.RawMessage, resp *resource.CreateResponse) {
	c, ok := r.client.(managedAppAPI)
	if !ok {
		resp.Diagnostics.AddError("Managed mode unsupported", "Provider client does not support managed app.")
		return
	}
	s, err := managedSpec(m, rights)
	if err != nil {
		resp.Diagnostics.AddError("Invalid managed app configuration", err.Error())
		return
	}
	ref, err := managedReference(m)
	if err != nil {
		resp.Diagnostics.AddError("Invalid owned app reference", err.Error())
		return
	}
	// State retains the parent-owned app ID even if configuration fails before
	// its first API read. Recreating this resource cannot recreate that app.
	m.ID = types.StringValue(ref.AppID)
	m.InitialStage = types.StringValue("identity_recorded")
	m.ManagedRevision = types.StringValue(ref.Baseline.Revision)
	m.InitialRecordIDs = types.StringValue("[]")
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err = c.EnsureOwnedApp(ctx, ref, s, func(p kintone.ManagedProgress) error {
		m.ID = types.StringValue(p.AppID)
		m.ManagedRevision = types.StringValue(p.Revision)
		m.InitialStage = types.StringValue(p.Stage)
		ids, _ := json.Marshal(p.RecordIDs)
		m.InitialRecordIDs = types.StringValue(string(ids))
		ds := resp.State.Set(ctx, &m)
		resp.Diagnostics.Append(ds...)
		if ds.HasError() {
			return errors.New("cannot checkpoint managed app")
		}
		return nil
	})
	if err != nil {
		resp.Diagnostics.AddError("Managed app initialization incomplete", fmt.Sprintf("App %s at checkpoint %s: retry uses the recorded space-owned identity, without creating another app. %s", m.ID.ValueString(), m.InitialStage.ValueString(), err.Error()))
	}
}
func normalizeManagedDefaults(m *appModel) {
	if m.RestoreAfterPlay.IsNull() {
		m.RestoreAfterPlay = types.BoolValue(false)
	}
	if m.ManagedDrift.IsNull() {
		m.ManagedDrift = types.StringValue("[]")
	}
	for _, f := range []struct {
		v        *types.String
		fallback string
	}{{&m.ManagedSpace, "null"}, {&m.ManagedFields, "[]"}, {&m.ManagedRecords, "[]"}, {&m.RecordRights, "[]"}, {&m.FieldRights, "[]"}, {&m.PendingACL, "null"}, {&m.DesktopJS, "[]"}, {&m.ManagedRevision, ""}} {
		if f.v.IsNull() {
			*f.v = types.StringValue(f.fallback)
		}
	}
}
func canonicalJSON(v string) []byte {
	var value any
	if json.Unmarshal([]byte(v), &value) != nil {
		return nil
	}
	b, _ := json.Marshal(value)
	return b
}
func refreshJSON(old types.String, value any) types.String {
	b, _ := json.Marshal(value)
	if bytes.Equal(canonicalJSON(old.ValueString()), canonicalJSON(string(b))) {
		return old
	}
	return types.StringValue(string(b))
}
func refreshPending(old types.String, value *kintone.PendingACL) types.String {
	var p kintone.PendingACL
	if json.Unmarshal([]byte(old.ValueString()), &p) == nil && p.Kind == value.Kind {
		normalized, err := kintone.NormalizeManagedACL(p.Kind, p.Rights)
		if err == nil && bytes.Equal(normalized, value.Rights) {
			return old
		}
	}
	return refreshJSON(old, value)
}
func sameManagedConfiguration(a, b appModel) bool {
	return a.Name.Equal(b.Name) && a.Description.Equal(b.Description) && a.Rights.Equal(b.Rights) && a.RecordRights.Equal(b.RecordRights) && a.FieldRights.Equal(b.FieldRights) && a.PendingACL.Equal(b.PendingACL) && a.DesktopJS.Equal(b.DesktopJS) && a.ManagedFields.Equal(b.ManagedFields) && a.ManagedRecords.Equal(b.ManagedRecords) && a.ManagedSpace.Equal(b.ManagedSpace)
}

func refreshACL(kind string, old types.String, value any) types.String {
	b, _ := json.Marshal(value)
	normalized, err := kintone.NormalizeManagedACL(kind, json.RawMessage(old.ValueString()))
	if err == nil && bytes.Equal(normalized, b) {
		return old
	}
	return refreshJSON(old, value)
}
