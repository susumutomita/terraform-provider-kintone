package kintone

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ManagedAppSpec is the explicitly managed, disposable-space app mode.
// It does not relax the legacy UpdateApp guard against unpublished settings.
type ManagedAppSpec struct {
	Space             ManagedSpace
	Name, Description string
	Rights            json.RawMessage
	Fields            []FormField
	RecordRights      []RecordRight
	FieldRights       []FieldRight
	Records           []map[string]ManagedFieldValue
	Pending           *PendingACL
}
type FormField struct {
	Type     string   `json:"type"`
	Code     string   `json:"code"`
	Label    string   `json:"label"`
	Required bool     `json:"required"`
	Unique   bool     `json:"unique"`
	Options  []string `json:"options"`
}
type Entity struct {
	Type string `json:"type"`
	Code string `json:"code"`
}
type RecordPermission struct {
	Entity      Entity `json:"entity"`
	Viewable    bool   `json:"viewable"`
	Editable    bool   `json:"editable"`
	Deletable   bool   `json:"deletable"`
	IncludeSubs bool   `json:"includeSubs"`
}
type RecordRight struct {
	FilterCond string             `json:"filterCond"`
	Entities   []RecordPermission `json:"entities"`
}
type FieldPermission struct {
	Entity        Entity `json:"entity"`
	Accessibility string `json:"accessibility"`
	IncludeSubs   bool   `json:"includeSubs"`
}
type FieldRight struct {
	Code     string            `json:"code"`
	Entities []FieldPermission `json:"entities"`
}
type PendingACL struct {
	Kind   string          `json:"kind"`
	Rights json.RawMessage `json:"rights"`
}
type ManagedFieldValue struct {
	Value json.RawMessage `json:"value"`
}
type ManagedProgress struct {
	AppID     string
	Revision  string
	RecordIDs []string
	Stage     string
}
type ManagedObservation struct {
	Name, Description string
	Rights            json.RawMessage
	RecordRights      []RecordRight
	FieldRights       []FieldRight
	Pending           *PendingACL
}

func validEntity(e Entity, include bool) bool {
	return (e.Type == "USER" || e.Type == "GROUP" || e.Type == "ORGANIZATION" || e.Type == "FIELD_ENTITY") && validFixtureText(e.Code) && (!include || e.Type == "ORGANIZATION")
}
func validateRecordRights(rights []RecordRight) error {
	if rights == nil {
		return errors.New("record rights must be an array")
	}
	for _, row := range rights {
		if row.Entities == nil {
			return errors.New("record rights require an entities array")
		}
		seen := map[Entity]bool{}
		for _, e := range row.Entities {
			if !validEntity(e.Entity, e.IncludeSubs) || seen[e.Entity] || !e.Viewable && (e.Editable || e.Deletable) {
				return errors.New("invalid or duplicate record permission entity")
			}
			seen[e.Entity] = true
		}
	}
	return nil
}
func validateFieldRights(rights []FieldRight, known map[string]FormField) error {
	if rights == nil {
		return errors.New("field rights must be an array")
	}
	fields := map[string]bool{}
	for _, row := range rights {
		if _, ok := known[row.Code]; !ok || fields[row.Code] || row.Entities == nil {
			return errors.New("invalid field permission code")
		}
		fields[row.Code] = true
		seen := map[Entity]bool{}
		for _, e := range row.Entities {
			if !validEntity(e.Entity, e.IncludeSubs) || seen[e.Entity] || (e.Accessibility != "READ" && e.Accessibility != "WRITE" && e.Accessibility != "NONE") {
				return errors.New("invalid or duplicate field permission entity")
			}
			seen[e.Entity] = true
		}
	}
	return nil
}

// PlanManagedAppCreation validates before the first request and returns the
// deterministic order. All ACL PUTs target preview, and the intentional pending
// ACL is only written after the single successful deployment and record insert.
func PlanManagedAppCreation(s ManagedAppSpec) ([]string, error) {
	if !validFixtureText(s.Name) || utf8.RuneCountInString(s.Name) > 64 || !utf8.ValidString(s.Description) || utf8.RuneCountInString(s.Description) > 10000 {
		return nil, errors.New("invalid app name or description")
	}
	if err := validateRights(s.Rights); err != nil {
		return nil, err
	}
	if err := validateManagedAdministrator(s); err != nil {
		return nil, err
	}
	known := map[string]FormField{}
	for _, f := range s.Fields {
		if !validFixtureText(f.Code) || !validFixtureText(f.Label) || strings.HasPrefix(f.Code, "$") {
			return nil, errors.New("invalid field code or label")
		}
		if _, ok := known[f.Code]; ok {
			return nil, errors.New("duplicate field code")
		}
		switch f.Type {
		case "SINGLE_LINE_TEXT":
			if len(f.Options) != 0 {
				return nil, errors.New("text fields cannot have options")
			}
		case "DROP_DOWN", "RADIO_BUTTON", "CHECK_BOX", "MULTI_SELECT":
			if f.Unique || len(f.Options) == 0 {
				return nil, errors.New("choice fields require options and cannot be unique")
			}
			seen := map[string]bool{}
			for _, o := range f.Options {
				if !validFixtureText(o) || seen[o] {
					return nil, errors.New("invalid or duplicate field option")
				}
				seen[o] = true
			}
		default:
			return nil, errors.New("unsupported managed field type")
		}
		known[f.Code] = f
	}
	if err := validateRecordRights(s.RecordRights); err != nil {
		return nil, err
	}
	if err := validateFieldRights(s.FieldRights, known); err != nil {
		return nil, err
	}
	if len(s.Records) > 100 {
		return nil, errors.New("at most 100 initial records")
	}
	unique := map[string]map[string]bool{}
	for _, r := range s.Records {
		if len(r) == 0 {
			return nil, errors.New("empty initial record")
		}
		for code, v := range r {
			f, ok := known[code]
			if !ok {
				return nil, errors.New("record references undeclared field")
			}
			if f.Type == "CHECK_BOX" || f.Type == "MULTI_SELECT" {
				var a []string
				if json.Unmarshal(v.Value, &a) != nil || a == nil || f.Required && len(a) == 0 {
					return nil, errors.New("choice field requires array of allowed strings")
				}
				seen := map[string]bool{}
				for _, o := range a {
					if !slices.Contains(f.Options, o) || seen[o] {
						return nil, errors.New("invalid or duplicate record choice")
					}
					seen[o] = true
				}
			} else {
				var val string
				if len(v.Value) == 0 || v.Value[0] != '"' || json.Unmarshal(v.Value, &val) != nil || !utf8.ValidString(val) || f.Required && val == "" {
					return nil, errors.New("record field requires valid string")
				}
				if f.Type != "SINGLE_LINE_TEXT" && !slices.Contains(f.Options, val) {
					return nil, errors.New("record choice does not exist")
				}
				if f.Unique {
					if unique[code] == nil {
						unique[code] = map[string]bool{}
					}
					if unique[code][val] {
						return nil, errors.New("duplicate unique record value")
					}
					unique[code][val] = true
				}
			}
		}
		for code, f := range known {
			if _, ok := r[code]; f.Required && !ok {
				return nil, errors.New("record omits required field")
			}
		}
	}
	if s.Pending != nil {
		var deployed any
		if s.Pending.Kind == "record" {
			deployed = s.RecordRights
		} else if s.Pending.Kind == "field" {
			deployed = s.FieldRights
		}
		current, _ := json.Marshal(deployed)
		pending, err := NormalizeManagedACL(s.Pending.Kind, s.Pending.Rights)
		if err != nil {
			return nil, err
		}
		if bytes.Equal(current, pending) {
			return nil, errors.New("pending ACL must differ from deployed ACL")
		}
		switch s.Pending.Kind {
		case "record":
			var p []RecordRight
			if strictRights(s.Pending.Rights, &p) != nil {
				return nil, errors.New("invalid pending record rights")
			}
			if err := validateRecordRights(p); err != nil {
				return nil, err
			}
		case "field":
			var p []FieldRight
			if strictRights(s.Pending.Rights, &p) != nil {
				return nil, errors.New("invalid pending field rights")
			}
			if err := validateFieldRights(p, known); err != nil {
				return nil, err
			}
		default:
			return nil, errors.New("pending ACL kind must be record or field")
		}
	}
	order := []string{"app_created"}
	if len(s.Fields) > 0 {
		order = append(order, "fields_added")
	}
	order = append(order, "settings_saved", "app_acl_saved", "record_acl_saved", "field_acl_saved", "deployment_submitting", "deployed")
	if len(s.Records) > 0 {
		order = append(order, "records_submitting", "records_created", "records_verified")
	}
	if s.Pending != nil {
		order = append(order, "pending_acl_saved")
	}
	return append(order, "complete"), nil
}

func strictRights(raw json.RawMessage, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(v)
}
func (c *Client) VerifyManagedSpace(ctx context.Context, ref ManagedSpace) error {
	if err := c.checkManagedSpace(ref); err != nil {
		return err
	}
	current, err := c.ReadSpace(ctx, ref.Identity.ID)
	if err != nil {
		return err
	}
	if err := VerifySpaceIdentity(current.Identity, ref.Identity); err != nil {
		return err
	}
	if !current.Settings.Private {
		return errors.New("managed apps require a private space")
	}
	return ValidateSpaceSettings(current.Settings, c.username)
}

// VerifyManagedApp checks actual app placement independently of attachedApps,
// whose documented response omits unpublished apps. Only called after deployment.
func (c *Client) VerifyManagedApp(ctx context.Context, id string, space ManagedSpace) error {
	if err := validID(id); err != nil {
		return err
	}
	if err := c.VerifyManagedSpace(ctx, space); err != nil {
		return err
	}
	var r struct {
		AppID    numberString `json:"appId"`
		SpaceID  numberString `json:"spaceId"`
		ThreadID numberString `json:"threadId"`
		Creator  struct {
			Code string `json:"code"`
		} `json:"creator"`
	}
	if err := c.do(ctx, "GET", "/k/v1/app.json", url.Values{"id": {id}}, nil, &r); err != nil {
		return err
	}
	if string(r.AppID) != id || string(r.SpaceID) != space.Identity.ID || string(r.ThreadID) != space.Identity.ThreadID || r.Creator.Code != c.username {
		return errors.New("app identity does not match managed space and creator")
	}
	return nil
}
func (c *Client) createAppInSpace(ctx context.Context, s ManagedAppSpec) (string, string, error) {
	var r struct {
		App      numberString    `json:"app"`
		Revision json.RawMessage `json:"revision"`
	}
	if err := c.VerifyManagedSpace(ctx, s.Space); err != nil {
		return "", "", err
	}
	if err := c.do(ctx, "POST", "/k/v1/preview/app.json", nil, map[string]any{"name": s.Name, "space": json.Number(s.Space.Identity.ID), "thread": json.Number(s.Space.Identity.ThreadID)}, &r); err != nil {
		return "", "", err
	}
	if validID(string(r.App)) != nil {
		return "", "", errors.New("create response omitted valid ID; inspect before retry")
	}
	var rev numberString
	_ = json.Unmarshal(r.Revision, &rev)
	return string(r.App), string(rev), nil
}
func fieldProperties(fields []FormField) map[string]any {
	out := map[string]any{}
	for _, f := range fields {
		p := map[string]any{"type": f.Type, "code": f.Code, "label": f.Label, "required": f.Required}
		if f.Type == "SINGLE_LINE_TEXT" {
			p["unique"] = f.Unique
		} else {
			opts := map[string]map[string]string{}
			for i, o := range f.Options {
				opts[o] = map[string]string{"label": o, "index": strconv.Itoa(i)}
			}
			p["options"] = opts
			// For radio buttons the API requires a default; select first in the explicit order.
			if f.Type == "RADIO_BUTTON" {
				p["defaultValue"] = f.Options[0]
			}
		}
		out[f.Code] = p
	}
	return out
}
func (c *Client) writeRevision(ctx context.Context, method, path, id, revision, key string, value any) (string, error) {
	if !revisionPattern.MatchString(revision) {
		return "", errors.New("expected revision missing")
	}
	body := map[string]any{"app": id, "revision": revision, key: value}
	var r struct {
		Revision numberString `json:"revision"`
	}
	if err := c.do(ctx, method, path, nil, body, &r); err != nil {
		return "", err
	}
	if !revisionPattern.MatchString(string(r.Revision)) {
		return "", errors.New("response omitted revision; inspect before retry")
	}
	return string(r.Revision), nil
}
func (c *Client) writeManagedSettings(ctx context.Context, id, rev string, s ManagedAppSpec) (string, error) {
	var r struct {
		Revision numberString `json:"revision"`
	}
	if !revisionPattern.MatchString(rev) {
		return "", errors.New("expected revision missing")
	}
	if err := c.do(ctx, "PUT", "/k/v1/preview/app/settings.json", nil, map[string]any{"app": id, "revision": rev, "name": s.Name, "description": s.Description}, &r); err != nil {
		return "", err
	}
	if !revisionPattern.MatchString(string(r.Revision)) {
		return "", errors.New("settings response omitted revision")
	}
	return string(r.Revision), nil
}
func (c *Client) managedACL(ctx context.Context, id, kind string, preview bool) (json.RawMessage, error) {
	path := "/k/v1/"
	if preview {
		path += "preview/"
	}
	var r struct {
		Rights json.RawMessage `json:"rights"`
	}
	if err := c.do(ctx, "GET", path+kind+"/acl.json", url.Values{"app": {id}}, nil, &r); err != nil {
		return nil, err
	}
	if err := validateRights(r.Rights); err != nil {
		return nil, err
	}
	return r.Rights, nil
}
func NormalizeManagedACL(kind string, raw json.RawMessage) (json.RawMessage, error) {
	switch kind {
	case "record":
		var r []RecordRight
		if json.Unmarshal(raw, &r) != nil || r == nil {
			return nil, errors.New("invalid record rights response")
		}
		return json.Marshal(r)
	case "field":
		var r []FieldRight
		if json.Unmarshal(raw, &r) != nil || r == nil {
			return nil, errors.New("invalid field rights response")
		}
		return json.Marshal(r)
	default:
		return nil, errors.New("unknown ACL kind")
	}
}
func (c *Client) ReadManagedApp(ctx context.Context, id string, s ManagedSpace, pendingKind string) (ManagedObservation, error) {
	var o ManagedObservation
	if err := c.VerifyManagedApp(ctx, id, s); err != nil {
		return o, err
	}
	var err error
	o.Name, o.Description, err = c.ReadApp(ctx, id)
	if err != nil {
		return o, err
	}
	o.Rights, err = c.ReadRights(ctx, id)
	if err != nil {
		return o, err
	}
	records, err := c.managedACL(ctx, id, "record", false)
	if err != nil {
		return o, err
	}
	fields, err := c.managedACL(ctx, id, "field", false)
	if err != nil {
		return o, err
	}
	if json.Unmarshal(records, &o.RecordRights) != nil || json.Unmarshal(fields, &o.FieldRights) != nil {
		return o, errors.New("invalid deployed permission response")
	}
	if pendingKind != "" {
		p, err := c.managedACL(ctx, id, pendingKind, true)
		if err != nil {
			return o, err
		}
		p, err = NormalizeManagedACL(pendingKind, p)
		if err != nil {
			return o, err
		}
		o.Pending = &PendingACL{Kind: pendingKind, Rights: p}
	}
	return o, nil
}

// InitManagedApp only creates new apps in a verified managed space. Checkpoints
// preserve returned IDs through ordinary errors; unknown remote outcomes never
// cause an automatic repeat of a create or record submission.
func (c *Client) InitManagedApp(ctx context.Context, s ManagedAppSpec, checkpoint func(ManagedProgress) error) error {
	order, err := PlanManagedAppCreation(s)
	if err != nil {
		return err
	}
	if checkpoint == nil {
		return errors.New("checkpoint required")
	}
	p := ManagedProgress{RecordIDs: []string{}}
	save := func(stage string) error {
		p.Stage = stage
		copy := p
		copy.RecordIDs = append([]string{}, p.RecordIDs...)
		return checkpoint(copy)
	}
	p.AppID, p.Revision, err = c.createAppInSpace(ctx, s)
	if err != nil {
		return err
	}
	if err = save(order[0]); err != nil {
		return err
	}
	if !revisionPattern.MatchString(p.Revision) {
		return errors.New("app ID saved but revision missing")
	}
	update := func(stage, method, path, key string, val any) error {
		p.Revision, err = c.writeRevision(ctx, method, path, p.AppID, p.Revision, key, val)
		if err != nil {
			return err
		}
		return save(stage)
	}
	for _, stage := range order[1:] {
		switch stage {
		case "fields_added":
			err = update(stage, "POST", "/k/v1/preview/app/form/fields.json", "properties", fieldProperties(s.Fields))
		case "settings_saved":
			p.Revision, err = c.writeManagedSettings(ctx, p.AppID, p.Revision, s)
			if err == nil {
				err = save(stage)
			}
		case "app_acl_saved":
			err = update(stage, "PUT", "/k/v1/preview/app/acl.json", "rights", s.Rights)
		case "record_acl_saved":
			err = update(stage, "PUT", "/k/v1/preview/record/acl.json", "rights", s.RecordRights)
		case "field_acl_saved":
			err = update(stage, "PUT", "/k/v1/preview/field/acl.json", "rights", s.FieldRights)
		case "deployment_submitting":
			err = save(stage)
			if err == nil {
				err = c.deployAtRevision(ctx, p.AppID, p.Revision)
			}
		case "deployed":
			err = save(stage)
			if err == nil {
				err = c.VerifyManagedApp(ctx, p.AppID, s.Space)
			}
		case "records_submitting":
			err = save(stage)
			if err == nil {
				p.RecordIDs, err = c.addManagedRecords(ctx, p.AppID, s.Records)
			}
		case "records_created":
			err = save(stage)
		case "records_verified":
			err = c.verifyManagedRecords(ctx, p.AppID, p.RecordIDs, s)
			if err == nil {
				err = save(stage)
			}
		case "pending_acl_saved":
			// Do not touch any existing unrelated preview changes. The intentional
			// pending ACL is saved after deployment and remains unpublished.
			var live, preview appSettings
			live, err = c.settings(ctx, p.AppID, false)
			if err == nil {
				preview, err = c.settings(ctx, p.AppID, true)
			}
			if err == nil && live.Revision != preview.Revision {
				err = errors.New("unexpected unpublished settings before pending ACL")
			}
			if err == nil {
				p.Revision = string(preview.Revision)
				var normalized json.RawMessage
				normalized, err = NormalizeManagedACL(s.Pending.Kind, s.Pending.Rights)
				if err == nil {
					err = update(stage, "PUT", "/k/v1/preview/"+s.Pending.Kind+"/acl.json", "rights", normalized)
				}
			}
		case "complete":
			// Readback below must succeed before a complete checkpoint is written.
		default:
			return errors.New("unknown creation stage")
		}
		if err != nil {
			return err
		}
	}
	if err := c.verifyManagedDefinition(ctx, p.AppID, s, true); err != nil {
		return err
	}
	return save("complete")
}
func (c *Client) verifyManagedDefinition(ctx context.Context, id string, s ManagedAppSpec, pending bool) error {
	o, err := c.ReadManagedApp(ctx, id, s.Space, func() string {
		if pending && s.Pending != nil {
			return s.Pending.Kind
		}
		return ""
	}())
	if err != nil {
		return err
	}
	if !equalAppRights(o.Rights, s.Rights) {
		return errors.New("deployed app ACL differs")
	}
	if err := c.verifyManagedFields(ctx, id, s.Fields); err != nil {
		return err
	}
	if o.Name != s.Name || o.Description != s.Description {
		return errors.New("deployed app settings differ")
	}
	for _, pair := range [][2]any{{o.RecordRights, s.RecordRights}, {o.FieldRights, s.FieldRights}} {
		a, _ := json.Marshal(pair[0])
		b, _ := json.Marshal(pair[1])
		if !bytes.Equal(a, b) {
			return errors.New("deployed permission readback differs")
		}
	}
	if pending && s.Pending != nil {
		want, _ := NormalizeManagedACL(s.Pending.Kind, s.Pending.Rights)
		if !bytes.Equal(want, o.Pending.Rights) {
			return errors.New("pending permission readback differs")
		}
	}
	return nil
}
func (c *Client) addManagedRecords(ctx context.Context, id string, records []map[string]ManagedFieldValue) ([]string, error) {
	var r struct {
		IDs       []numberString `json:"ids"`
		Revisions []numberString `json:"revisions"`
	}
	if err := c.do(ctx, "POST", "/k/v1/records.json", nil, map[string]any{"app": id, "records": records}, &r); err != nil {
		return nil, err
	}
	if len(r.IDs) != len(records) || len(r.Revisions) != len(r.IDs) {
		return nil, errors.New("invalid record response; do not reinsert")
	}
	seen := map[string]bool{}
	ids := []string{}
	for i, id := range r.IDs {
		if validID(string(id)) != nil || seen[string(id)] || !revisionPattern.MatchString(string(r.Revisions[i])) {
			return nil, errors.New("invalid record identity; do not reinsert")
		}
		seen[string(id)] = true
		ids = append(ids, string(id))
	}
	return ids, nil
}

func (c *Client) verifyManagedRecords(ctx context.Context, id string, ids []string, s ManagedAppSpec) error {
	if len(ids) == 0 || len(ids) > 100 || len(ids) != len(s.Records) {
		return errors.New("invalid managed record verification set")
	}
	seenIDs := map[string]bool{}
	for _, rid := range ids {
		if validID(rid) != nil || seenIDs[rid] {
			return errors.New("invalid managed record ID")
		}
		seenIDs[rid] = true
	}

	var r struct {
		Records []map[string]struct {
			Type  string          `json:"type"`
			Value json.RawMessage `json:"value"`
		} `json:"records"`
	}
	q := url.Values{"app": {id}, "query": {"$id in (" + strings.Join(ids, ",") + ") limit 100"}}
	if err := c.do(ctx, "GET", "/k/v1/records.json", q, nil, &r); err != nil {
		return err
	}
	if len(r.Records) != len(ids) {
		return errors.New("record readback count mismatch")
	}
	types := map[string]string{}
	for _, f := range s.Fields {
		types[f.Code] = f.Type
	}
	seen := map[string]bool{}
	for _, row := range r.Records {
		var rid string
		if json.Unmarshal(row["$id"].Value, &rid) != nil {
			return errors.New("record identity missing")
		}
		i := slices.Index(ids, rid)
		if i < 0 || seen[rid] {
			return errors.New("unexpected record identity")
		}
		seen[rid] = true
		for code, want := range s.Records[i] {
			field, ok := row[code]
			var a, b any
			if !ok || field.Type != types[code] || json.Unmarshal(field.Value, &a) != nil || json.Unmarshal(want.Value, &b) != nil {
				return errors.New("field readback missing")
			}
			aa, _ := json.Marshal(a)
			bb, _ := json.Marshal(b)
			if !bytes.Equal(aa, bb) {
				return fmt.Errorf("record readback mismatch")
			}
		}
	}
	return nil
}

// Compare the documented permissions rather than presentation fields in the API
// or the white space of user-supplied JSON.
// Preserve direct app management for the recorded creator. When synthetic
// records are requested, also require the direct app-level insert/read rights;
// conditional record and field restrictions are verified by read-back.
func validateManagedAdministrator(s ManagedAppSpec) error {
	var rights []struct {
		Entity         Entity `json:"entity"`
		AppEditable    bool   `json:"appEditable"`
		RecordViewable bool   `json:"recordViewable"`
		RecordAddable  bool   `json:"recordAddable"`
	}
	if json.Unmarshal(s.Rights, &rights) != nil || len(rights) == 0 {
		return errors.New("managed app requires explicit administrator ACL")
	}
	// The creator's direct user entry or CREATOR must be first to preserve
	// ordered precedence. Other entities may have more restrictive grants.
	owner := rights[0]
	if !((owner.Entity.Type == "USER" && owner.Entity.Code == s.Space.Identity.Creator) || (owner.Entity.Type == "CREATOR" && owner.Entity.Code == "")) || !owner.AppEditable || len(s.Records) > 0 && (!owner.RecordViewable || !owner.RecordAddable) {
		return errors.New("first managed app ACL entry must preserve creator management and initial-record read/add rights")
	}
	return nil
}
func equalAppRights(a, b json.RawMessage) bool {
	type permission struct {
		Entity           Entity `json:"entity"`
		IncludeSubs      bool   `json:"includeSubs"`
		AppEditable      bool   `json:"appEditable"`
		RecordViewable   bool   `json:"recordViewable"`
		RecordAddable    bool   `json:"recordAddable"`
		RecordEditable   bool   `json:"recordEditable"`
		RecordDeletable  bool   `json:"recordDeletable"`
		RecordImportable bool   `json:"recordImportable"`
		RecordExportable bool   `json:"recordExportable"`
	}
	var x, y []permission
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil || x == nil || y == nil {
		return false
	}
	return slices.Equal(x, y)
}
func (c *Client) verifyManagedFields(ctx context.Context, id string, fields []FormField) error {
	if len(fields) == 0 {
		return nil
	}
	var r struct {
		Properties map[string]struct {
			Type     string `json:"type"`
			Code     string `json:"code"`
			Label    string `json:"label"`
			Required *bool  `json:"required"`
			Unique   *bool  `json:"unique"`
			Options  map[string]struct {
				Label string       `json:"label"`
				Index numberString `json:"index"`
			} `json:"options"`
		} `json:"properties"`
	}
	if err := c.do(ctx, "GET", "/k/v1/app/form/fields.json", url.Values{"app": {id}}, nil, &r); err != nil {
		return err
	}
	for _, f := range fields {
		v, ok := r.Properties[f.Code]
		if !ok || v.Code != f.Code || v.Type != f.Type || v.Label != f.Label || v.Required == nil || *v.Required != f.Required {
			return errors.New("deployed field readback differs")
		}
		if f.Type == "SINGLE_LINE_TEXT" {
			if v.Unique == nil || *v.Unique != f.Unique {
				return errors.New("deployed text field uniqueness differs")
			}
		} else {
			if len(v.Options) != len(f.Options) {
				return errors.New("deployed choice options differ")
			}
			for i, label := range f.Options {
				v, ok := v.Options[label]
				if !ok || v.Label != label || string(v.Index) != strconv.Itoa(i) {
					return errors.New("deployed choice option order differs")
				}
			}
		}
	}
	return nil
}
