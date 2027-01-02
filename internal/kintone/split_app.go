package kintone

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// AppBaseline is captured immediately after the space-owned app creation.
// All values are application metadata; no credentials or record data.
type AppBaseline struct {
	Revision  string                     `json:"revision"`
	Settings  map[string]json.RawMessage `json:"settings"`
	Fields    map[string]json.RawMessage `json:"fields"`
	AppACL    json.RawMessage            `json:"app_acl"`
	RecordACL json.RawMessage            `json:"record_acl"`
	FieldACL  json.RawMessage            `json:"field_acl"`
	Customize Customization              `json:"customization"`
}
type OwnedApp struct {
	Space    ManagedSpace `json:"space"`
	AppID    string       `json:"app_id"`
	Baseline AppBaseline  `json:"baseline"`
}

// CreateOwnedApp belongs only to the space resource. No initialization,
// deployment or record writes occur here. Record the returned ID before
// reading the baseline. Unknown results are not retried automatically.
func (c *Client) CreateOwnedApp(ctx context.Context, space ManagedSpace, name string) (string, string, error) {
	if !validFixtureText(name) {
		return "", "", errors.New("invalid initial app name")
	}
	if err := c.checkSpaceAppInventory(ctx, space, ""); err != nil {
		return "", "", err
	}
	return c.createAppInSpace(ctx, ManagedAppSpec{Space: space, Name: name})
}
func (c *Client) CaptureAppBaseline(ctx context.Context, space ManagedSpace, id, revision string) (OwnedApp, error) {
	if err := validID(id); err != nil {
		return OwnedApp{}, err
	}
	if err := c.VerifyManagedSpace(ctx, space); err != nil {
		return OwnedApp{}, err
	}
	b, err := c.readAppSnapshot(ctx, id, true)
	if err != nil {
		return OwnedApp{}, err
	}
	if b.Revision != revision || !revisionPattern.MatchString(revision) {
		return OwnedApp{}, errors.New("new app baseline revision was not confirmed")
	}
	return OwnedApp{Space: space, AppID: id, Baseline: b}, nil
}

func (c *Client) readAppSnapshot(ctx context.Context, id string, preview bool) (AppBaseline, error) {
	var b AppBaseline
	if err := validID(id); err != nil {
		return b, err
	}
	prefix := "/k/v1/"
	if preview {
		prefix += "preview/"
	}
	q := url.Values{"app": {id}}
	var settings map[string]json.RawMessage
	if err := c.do(ctx, "GET", prefix+"app/settings.json", q, nil, &settings); err != nil {
		return b, err
	}
	var rev numberString
	if json.Unmarshal(settings["revision"], &rev) != nil || !revisionPattern.MatchString(string(rev)) {
		return b, errors.New("app snapshot missing revision")
	}
	b.Revision = string(rev)
	delete(settings, "revision")
	if settings["name"] == nil || settings["description"] == nil {
		return b, errors.New("app settings incomplete")
	}
	b.Settings = settings
	var f struct {
		Revision   numberString               `json:"revision"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := c.do(ctx, "GET", prefix+"app/form/fields.json", q, nil, &f); err != nil {
		return b, err
	}
	if string(f.Revision) != b.Revision || f.Properties == nil {
		return b, errors.New("field snapshot revision differs")
	}
	b.Fields = f.Properties
	for _, item := range []struct {
		kind string
		dst  *json.RawMessage
	}{{"app", &b.AppACL}, {"record", &b.RecordACL}, {"field", &b.FieldACL}} {
		var r struct {
			Revision numberString    `json:"revision"`
			Rights   json.RawMessage `json:"rights"`
		}
		if err := c.do(ctx, "GET", prefix+item.kind+"/acl.json", q, nil, &r); err != nil {
			return b, err
		}
		if string(r.Revision) != b.Revision || validateRights(r.Rights) != nil {
			return b, errors.New("ACL snapshot revision or rights differ")
		}
		*item.dst = r.Rights
	}
	customize, rev2, err := c.readCustomization(ctx, id, preview)
	if err != nil {
		return b, err
	}
	if rev2 != b.Revision {
		return b, errors.New("customization snapshot revision differs")
	}
	b.Customize = customize
	// Catch interleaved edits across the separate GETs.
	end, err := c.settings(ctx, id, preview)
	if err != nil {
		return b, err
	}
	if string(end.Revision) != b.Revision {
		return b, errors.New("app snapshot changed during read")
	}
	return b, nil
}
func canonicalValue(v any) []byte { b, _ := json.Marshal(v); return b }
func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return bytes.Equal(canonicalValue(x), canonicalValue(y))
}
func sameRawMap(a, b map[string]json.RawMessage) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if !sameJSON(v, b[k]) {
			return false
		}
	}
	return true
}

// sameSettings leaves out which field is the record title while kintone picks
// it: that follows from the form and changes when a field is added.
func sameSettings(a, b map[string]json.RawMessage) bool {
	return sameRawMap(withoutAutoTitle(a), withoutAutoTitle(b))
}
func withoutAutoTitle(settings map[string]json.RawMessage) map[string]json.RawMessage {
	var title struct {
		Mode string `json:"selectionMode"`
	}
	if json.Unmarshal(settings["titleField"], &title) != nil || title.Mode != "AUTO" {
		return settings
	}
	out := cloneRawMap(settings)
	out["titleField"] = canonicalValue(title)
	return out
}
func cloneRawMap(a map[string]json.RawMessage) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for k, v := range a {
		out[k] = v
	}
	return out
}
func expectedSettings(base AppBaseline, s ManagedAppSpec) map[string]json.RawMessage {
	out := cloneRawMap(base.Settings)
	out["name"] = canonicalValue(s.Name)
	out["description"] = canonicalValue(s.Description)
	return out
}
func equalACL(kind string, a, b json.RawMessage) bool {
	if kind == "app" {
		return EqualAppRights(a, b)
	}
	x, e := NormalizeManagedACL(kind, a)
	y, e2 := NormalizeManagedACL(kind, b)
	return e == nil && e2 == nil && bytes.Equal(x, y)
}

// InitialMutationPlan is a pure ordered plan from the recorded baseline.
// A configured field must be new; baseline settings are preserved.
func InitialMutationPlan(base AppBaseline, s ManagedAppSpec) ([]string, error) {
	if err := ValidateManagedAppSpec(s); err != nil {
		return nil, err
	}
	if !revisionPattern.MatchString(base.Revision) || base.Settings == nil || base.Fields == nil || validateRights(base.AppACL) != nil || validateRights(base.RecordACL) != nil || validateRights(base.FieldACL) != nil {
		return nil, errors.New("invalid recorded app baseline")
	}
	// A unique key is mandatory for idempotent recovery of synthetic records.
	if len(s.Records) > 0 && uniqueRosterKey(s) == "" {
		return nil, errors.New("managed recovery requires a unique text field on every initial record")
	}
	var steps []string
	if len(s.Fields) > 0 {
		for _, f := range s.Fields {
			if _, exists := base.Fields[f.Code]; exists {
				return nil, errors.New("configured field overlaps an existing baseline field")
			}
		}
		steps = append(steps, "fields_added")
	}
	if !sameSettings(base.Settings, expectedSettings(base, s)) {
		steps = append(steps, "settings_saved")
	}
	if !equalACL("app", base.AppACL, s.Rights) {
		steps = append(steps, "app_acl_saved")
	}
	if !equalACL("record", base.RecordACL, canonicalValue(s.RecordRights)) {
		steps = append(steps, "record_acl_saved")
	}
	if !equalACL("field", base.FieldACL, canonicalValue(s.FieldRights)) {
		steps = append(steps, "field_acl_saved")
	}
	if !sameCustomization(base.Customize, desiredCustomization(s.Scripts)) {
		steps = append(steps, "javascript_saved")
	}
	return steps, nil
}
func revisionOffset(base, current string) (int, error) {
	a, e := strconv.ParseUint(base, 10, 64)
	b, e2 := strconv.ParseUint(current, 10, 64)
	if e != nil || e2 != nil || b < a || b-a > 100 {
		return 0, errors.New("app revision cannot be matched to initial plan")
	}
	return int(b - a), nil
}
func matchConfiguredField(raw json.RawMessage, f FormField) bool {
	var v struct {
		Type     string `json:"type"`
		Code     string `json:"code"`
		Label    string `json:"label"`
		Required *bool  `json:"required"`
		Unique   *bool  `json:"unique"`
		Options  map[string]struct {
			Label string       `json:"label"`
			Index numberString `json:"index"`
		} `json:"options"`
	}
	if json.Unmarshal(raw, &v) != nil || v.Type != f.Type || v.Code != f.Code || v.Label != f.Label || !requiredMatches(v.Required, f) {
		return false
	}
	if f.Type == "SINGLE_LINE_TEXT" {
		return v.Unique != nil && *v.Unique == f.Unique
	}
	if len(v.Options) != len(f.Options) {
		return false
	}
	for i, o := range f.Options {
		a, ok := v.Options[o]
		if !ok || a.Label != o || string(a.Index) != strconv.Itoa(i) {
			return false
		}
	}
	return true
}
func matchFields(base, got map[string]json.RawMessage, added []FormField) bool {
	if len(got) != len(base)+len(added) {
		return false
	}
	for k, v := range base {
		if !sameJSON(v, got[k]) {
			return false
		}
	}
	for _, f := range added {
		if !matchConfiguredField(got[f.Code], f) {
			return false
		}
	}
	return true
}

// MatchInitialPrefix is conservative: it accepts only the observed revision
// prefix of our planned, single-revision writes and exact managed contents.
// If the service revisions do not follow this contract or an unrelated edit
// appears, stop rather than publishing unknown pending settings.
func MatchInitialPrefix(base, got AppBaseline, s ManagedAppSpec, steps []string, pending bool) (int, error) {
	n, err := revisionOffset(base.Revision, got.Revision)
	if err != nil {
		return 0, err
	}
	if pending {
		n--
		if s.Pending == nil || n != len(steps) {
			return 0, errors.New("unexpected pending revision")
		}
	}
	if n < 0 || n > len(steps) {
		return 0, errors.New("unexpected app revision outside known initialization")
	}
	applied := map[string]bool{}
	for _, step := range steps[:n] {
		applied[step] = true
	}
	fields := []FormField{}
	if applied["fields_added"] {
		fields = s.Fields
	}
	if !matchFields(base.Fields, got.Fields, fields) {
		return 0, errors.New("preview fields differ from initialization prefix")
	}
	settings := base.Settings
	if applied["settings_saved"] {
		settings = expectedSettings(base, s)
	}
	if !sameSettings(settings, got.Settings) {
		return 0, errors.New("preview settings differ from initialization prefix")
	}
	a, r, f := base.AppACL, base.RecordACL, base.FieldACL
	if applied["app_acl_saved"] {
		a = s.Rights
	}
	if applied["record_acl_saved"] {
		r = canonicalValue(s.RecordRights)
	}
	if applied["field_acl_saved"] {
		f = canonicalValue(s.FieldRights)
	}
	if pending {
		if s.Pending.Kind == "record" {
			r = s.Pending.Rights
		} else {
			f = s.Pending.Rights
		}
	}
	if !equalACL("app", a, got.AppACL) || !equalACL("record", r, got.RecordACL) || !equalACL("field", f, got.FieldACL) {
		return 0, errors.New("preview ACLs differ from initialization prefix")
	}
	customize := base.Customize
	if applied["javascript_saved"] {
		customize = desiredCustomization(s.Scripts)
	}
	if !sameCustomization(customize, got.Customize) {
		return 0, errors.New("preview JavaScript differs from initialization prefix")
	}
	return n, nil
}
func structuredNotVisible(err error) bool {
	var api *APIError
	return errors.As(err, &api) && api.StatusCode == http.StatusNotFound && api.Code != ""
}
func (c *Client) deployStatus(ctx context.Context, id string) (string, error) {
	var r struct {
		Apps []struct {
			App    numberString `json:"app"`
			Status string       `json:"status"`
		} `json:"apps"`
	}
	if err := c.do(ctx, "GET", "/k/v1/preview/app/deploy.json", url.Values{"apps[0]": {id}}, nil, &r); err != nil {
		return "", err
	}
	if len(r.Apps) == 0 {
		return "", nil
	}
	if len(r.Apps) != 1 || string(r.Apps[0].App) != id {
		return "", errors.New("deployment status did not identify the app")
	}
	switch r.Apps[0].Status {
	case "PROCESSING", "SUCCESS", "FAIL", "CANCEL":
		return r.Apps[0].Status, nil
	}
	return "", errors.New("unrecognized deployment status")
}

// waitDeploymentIdle returns once no deployment of the app is running. What the
// finished one achieved is read from the app itself, not from this status.
func (c *Client) waitDeploymentIdle(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, c.deployTimeout)
	defer cancel()
	for {
		status, err := c.deployStatus(ctx, id)
		if err != nil || status != "PROCESSING" {
			return err
		}
		timer := time.NewTimer(c.pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
func uniqueRosterKey(s ManagedAppSpec) string {
	for _, f := range s.Fields {
		if f.Type != "SINGLE_LINE_TEXT" || !f.Unique {
			continue
		}
		present := len(s.Records) > 0
		for _, r := range s.Records {
			var v string
			if val, ok := r[f.Code]; !ok || json.Unmarshal(val.Value, &v) != nil || v == "" {
				present = false
				break
			}
		}
		if present {
			return f.Code
		}
	}
	return ""
}

// EnsureOwnedApp configures an already-created identity, never creates another
// app. The configuration resource may be replaced after a failed Create; it
// re-derives the known prefix from the space-owned baseline and remote state.
func (c *Client) EnsureOwnedApp(ctx context.Context, ref OwnedApp, s ManagedAppSpec, checkpoint func(ManagedProgress) error) error {
	if ref.Space != s.Space || validID(ref.AppID) != nil || checkpoint == nil {
		return errors.New("invalid owned app reference")
	}
	if err := c.VerifyManagedSpace(ctx, ref.Space); err != nil {
		return err
	}
	steps, err := InitialMutationPlan(ref.Baseline, s)
	if err != nil {
		return err
	}
	id := ref.AppID
	p := ManagedProgress{AppID: id, RecordIDs: []string{}, Stage: "identity_recorded"}
	save := func(stage string) error {
		p.Stage = stage
		cp := p
		cp.RecordIDs = append([]string{}, p.RecordIDs...)
		return checkpoint(cp)
	}
	preview, err := c.readAppSnapshot(ctx, id, true)
	if err != nil {
		return err
	}
	p.Revision = preview.Revision
	if err = save("identity_recorded"); err != nil {
		return err
	}
	live, liveErr := c.readAppSnapshot(ctx, id, false)
	if liveErr != nil && !structuredNotVisible(liveErr) {
		return liveErr
	}
	alreadyPending := false
	if liveErr == nil {
		if err = c.VerifyManagedApp(ctx, id, s.Space); err != nil {
			return err
		}
		n, e := MatchInitialPrefix(ref.Baseline, live, s, steps, false)
		if e != nil || n != len(steps) {
			return errors.New("deployed settings do not match the initial plan; explicit restoration is required")
		}
		n, e = MatchInitialPrefix(ref.Baseline, preview, s, steps, false)
		if e != nil || n != len(steps) {
			n, e = MatchInitialPrefix(ref.Baseline, preview, s, steps, true)
			if e != nil || n != len(steps) {
				return errors.New("unexpected pending edits; no deployment")
			}
			alreadyPending = true
		}
	} else {
		n, e := MatchInitialPrefix(ref.Baseline, preview, s, steps, false)
		if e != nil {
			return e
		}
		for _, step := range steps[n:] {
			var rev string
			switch step {
			case "fields_added":
				rev, err = c.writeRevision(ctx, "POST", "/k/v1/preview/app/form/fields.json", id, p.Revision, "properties", fieldProperties(s.Fields))
			case "settings_saved":
				rev, err = c.writeManagedSettings(ctx, id, p.Revision, s)
			case "app_acl_saved":
				rev, err = c.writeRevision(ctx, "PUT", "/k/v1/preview/app/acl.json", id, p.Revision, "rights", s.Rights)
			case "record_acl_saved":
				rev, err = c.writeRevision(ctx, "PUT", "/k/v1/preview/record/acl.json", id, p.Revision, "rights", s.RecordRights)
			case "field_acl_saved":
				rev, err = c.writeRevision(ctx, "PUT", "/k/v1/preview/field/acl.json", id, p.Revision, "rights", s.FieldRights)
			case "javascript_saved":
				rev, err = c.writeScripts(ctx, id, p.Revision, s.Scripts)
			default:
				return errors.New("unknown initialization step")
			}
			if err != nil {
				return err
			}
			offset, e := revisionOffset(p.Revision, rev)
			if e != nil || offset != 1 {
				return errors.New("unexpected revision increment; inspect app before retrying")
			}
			p.Revision = rev
			preview, err = c.readAppSnapshot(ctx, id, true)
			if err != nil {
				return err
			}
			n++
			observed, e := MatchInitialPrefix(ref.Baseline, preview, s, steps, false)
			if e != nil || observed != n {
				return errors.New("initialization write readback not confirmed")
			}
			if err = save(step); err != nil {
				return err
			}
		}
		// An earlier run may have submitted the deployment and lost the answer.
		if err = c.waitDeploymentIdle(ctx, id); err != nil {
			return err
		}
		if _, err = c.settings(ctx, id, false); structuredNotVisible(err) {
			// Nothing is running and the app is not live. The preview was just
			// read back as exactly the initial plan, and the request names its
			// revision, so submitting again cannot publish anything else.
			if err = save("deployment_submitting"); err != nil {
				return err
			}
			err = c.deployAtRevision(ctx, id, p.Revision)
		}
		if err != nil {
			return err
		}
		if err = c.VerifyManagedApp(ctx, id, s.Space); err != nil {
			return err
		}
		live, err = c.readAppSnapshot(ctx, id, false)
		if err != nil {
			return err
		}
		n, e = MatchInitialPrefix(ref.Baseline, live, s, steps, false)
		if e != nil || n != len(steps) {
			return errors.New("deployment readback did not match initialized app")
		}
	}
	if err = save("deployed"); err != nil {
		return err
	}
	if len(s.Records) > 0 {
		ids, empty, e := c.observeInitialRoster(ctx, id, s)
		if e != nil {
			return e
		}
		if empty {
			if alreadyPending {
				return errors.New("roster missing after completed pending ACL; explicit restoration required")
			}
			if err = save("records_submitting"); err != nil {
				return err
			}
			ids, err = c.addManagedRecords(ctx, id, s.Records)
			if err != nil {
				return err
			}
		}
		p.RecordIDs = ids
		if err = save("records_created"); err != nil {
			return err
		}
		if err = c.verifyManagedRecords(ctx, id, p.RecordIDs, s); err != nil {
			return err
		}
		if err = save("records_verified"); err != nil {
			return err
		}
	}
	if s.Pending != nil && !alreadyPending {
		preview, err = c.readAppSnapshot(ctx, id, true)
		if err != nil {
			return err
		}
		n, e := MatchInitialPrefix(ref.Baseline, preview, s, steps, false)
		if e != nil || n != len(steps) || preview.Revision != live.Revision {
			return errors.New("unexpected preview revision before pending ACL")
		}
		normalized, e := NormalizeManagedACL(s.Pending.Kind, s.Pending.Rights)
		if e != nil {
			return e
		}
		rev, e := c.writeRevision(ctx, "PUT", "/k/v1/preview/"+s.Pending.Kind+"/acl.json", id, preview.Revision, "rights", normalized)
		if e != nil {
			return e
		}
		offset, e := revisionOffset(preview.Revision, rev)
		if e != nil || offset != 1 {
			return errors.New("unexpected pending revision increment")
		}
		p.Revision = rev
		if err = save("pending_acl_saved"); err != nil {
			return err
		}
	}
	if err = c.verifyManagedDefinition(ctx, id, s, true); err != nil {
		return err
	}
	return save("complete")
}
func (c *Client) observeInitialRoster(ctx context.Context, id string, s ManagedAppSpec) ([]string, bool, error) {
	key := uniqueRosterKey(s)
	if key == "" {
		return nil, false, errors.New("initial roster requires unique key")
	}
	// Positive exact matches are accepted; an empty visible set may attempt one
	// atomic insertion. The verified unique field prevents duplicate keys even
	// if existing rows are not visible. Partial/unmatched data is refused.
	var r struct {
		Records []map[string]struct {
			Type  string          `json:"type"`
			Value json.RawMessage `json:"value"`
		} `json:"records"`
	}
	q := url.Values{"app": {id}, "query": {"limit " + strconv.Itoa(len(s.Records)+1)}}
	q.Set("fields[0]", "$id")
	for i, f := range s.Fields {
		q.Set("fields["+strconv.Itoa(i+1)+"]", f.Code)
	}
	if err := c.do(ctx, "GET", "/k/v1/records.json", q, nil, &r); err != nil {
		return nil, false, err
	}
	if r.Records == nil {
		return nil, false, errors.New("roster response missing records")
	}
	if len(r.Records) == 0 {
		return nil, true, nil
	}
	ids, err := c.recoverManagedRecordIDs(ctx, id, s)
	return ids, false, err
}

// Space inventory is deliberately only a veto on positively observed foreign
// apps, not an assertion that unpublished apps are visible in attachedApps.
func (c *Client) checkSpaceAppInventory(ctx context.Context, ref ManagedSpace, allowedApp string) error {
	if err := c.VerifyManagedSpace(ctx, ref); err != nil {
		return err
	}
	var r struct {
		AttachedApps []struct {
			AppID numberString `json:"appId"`
		} `json:"attachedApps"`
	}
	if err := c.do(ctx, "GET", "/k/v1/space.json", url.Values{"id": {ref.Identity.ID}}, nil, &r); err != nil {
		return err
	}
	if r.AttachedApps == nil {
		return errors.New("space app inventory unavailable")
	}
	for _, a := range r.AttachedApps {
		if string(a.AppID) != allowedApp || allowedApp == "" {
			return errors.New("space contains an unrelated visible app")
		}
	}
	return nil
}

func (c *Client) VerifyOwnedAppSpace(ctx context.Context, ref OwnedApp) error {
	return c.VerifyManagedSpace(ctx, ref.Space)
}
func (c *Client) CheckOwnedAppCleanup(ctx context.Context, ref ManagedSpace, id string) error {
	return c.checkSpaceAppInventory(ctx, ref, id)
}
func (c *Client) ConfirmOwnedAppAbsent(ctx context.Context, id string) error {
	if err := validID(id); err != nil {
		return err
	}
	_, err := c.settings(ctx, id, false)
	if !structuredNotVisible(err) {
		return fmt.Errorf("app %s live absence not confirmed", id)
	}
	_, err = c.settings(ctx, id, true)
	if !structuredNotVisible(err) {
		return fmt.Errorf("app %s preview absence not confirmed", id)
	}
	return nil
}

// BeginOwnedSpaceDelete is restricted to the explicitly owned disposable space.
// Only the space is deleted. The child app is never independently deleted.
func (c *Client) BeginOwnedSpaceDelete(ctx context.Context, ref ManagedSpace, id string, approved bool) error {
	if !approved {
		return errors.New("owned space deletion requires explicit approval")
	}
	if err := validID(id); err != nil {
		return err
	}
	if err := c.checkSpaceAppInventory(ctx, ref, id); err != nil {
		return err
	}
	if err := c.VerifyManagedApp(ctx, id, ref); err != nil && !structuredNotVisible(err) {
		return err
	}
	return c.request(ctx, "DELETE", "/k/v1/space.json", nil, struct {
		ID string `json:"id"`
	}{ref.Identity.ID}, nil)
}

// FinishOwnedSpaceDelete is callable only after an acknowledged delete stored
// in the owning resource's state. Confirm both space and known app scopes.
func (c *Client) FinishOwnedSpaceDelete(ctx context.Context, ref ManagedSpace, id string) error {
	if err := c.checkManagedSpace(ref); err != nil {
		return err
	}
	_, err := c.ReadSpace(ctx, ref.Identity.ID)
	if !errors.Is(err, ErrSpaceNotFound) {
		return fmt.Errorf("space %s disappearance not confirmed", ref.Identity.ID)
	}
	return c.ConfirmOwnedAppAbsent(ctx, id)
}
