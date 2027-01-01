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
	InitManagedApp(context.Context, kintone.ManagedAppSpec, func(kintone.ManagedProgress) error) error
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
	return jsonValue(m.ManagedFields, "[]") != "[]" || jsonValue(m.ManagedRecords, "[]") != "[]" || jsonValue(m.RecordRights, "[]") != "[]" || jsonValue(m.FieldRights, "[]") != "[]" || jsonValue(m.PendingACL, "null") != "null"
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
func managedSpace(m appModel) (kintone.ManagedSpace, error) {
	var in struct {
		Origin   string `json:"origin"`
		ID       string `json:"id"`
		ThreadID string `json:"thread_id"`
		Creator  string `json:"creator"`
		Created  bool   `json:"created_by_provider"`
	}
	if err := decodeManaged(m.ManagedSpace, "null", &in); err != nil {
		return kintone.ManagedSpace{}, err
	}
	if !in.Created || in.Origin == "" || in.ID == "" || in.ThreadID == "" || in.Creator == "" {
		return kintone.ManagedSpace{}, errors.New("reference a created kintone_space identity")
	}
	return kintone.ManagedSpace{Origin: in.Origin, Created: in.Created, Identity: kintone.SpaceIdentity{ID: in.ID, ThreadID: in.ThreadID, Creator: in.Creator}}, nil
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
	}{{m.ManagedFields, "[]", &s.Fields}, {m.ManagedRecords, "[]", &s.Records}, {m.RecordRights, "[]", &s.RecordRights}, {m.FieldRights, "[]", &s.FieldRights}, {m.PendingACL, "null", &s.Pending}} {
		if err = decodeManaged(d.v, d.fallback, d.out); err != nil {
			return s, err
		}
	}
	_, err = kintone.PlanManagedAppCreation(s)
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
	err = c.InitManagedApp(ctx, s, func(p kintone.ManagedProgress) error {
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
		resp.Diagnostics.AddError("Managed app initialization incomplete", fmt.Sprintf("App %s at checkpoint %s: inspect or remove the verified containing space before retrying. %s", m.ID.ValueString(), m.InitialStage.ValueString(), err.Error()))
	}
}
func normalizeManagedDefaults(m *appModel) {
	for _, f := range []struct {
		v        *types.String
		fallback string
	}{{&m.ManagedSpace, "null"}, {&m.ManagedFields, "[]"}, {&m.ManagedRecords, "[]"}, {&m.RecordRights, "[]"}, {&m.FieldRights, "[]"}, {&m.PendingACL, "null"}, {&m.ManagedRevision, ""}} {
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
	return a.Name.Equal(b.Name) && a.Description.Equal(b.Description) && a.Rights.Equal(b.Rights) && a.RecordRights.Equal(b.RecordRights) && a.FieldRights.Equal(b.FieldRights) && a.PendingACL.Equal(b.PendingACL) && a.ManagedFields.Equal(b.ManagedFields) && a.ManagedRecords.Equal(b.ManagedRecords) && a.ManagedSpace.Equal(b.ManagedSpace)
}

func refreshACL(kind string, old types.String, value any) types.String {
	b, _ := json.Marshal(value)
	normalized, err := kintone.NormalizeManagedACL(kind, json.RawMessage(old.ValueString()))
	if err == nil && bytes.Equal(normalized, b) {
		return old
	}
	return refreshJSON(old, value)
}
