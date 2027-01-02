package kintone

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"sort"
	"strconv"
)

// RestorePlan describes only positively observed changes in a previously
// initialized, explicitly disposable app. It has no HTTP or mutation effects.
type RestorePlan struct {
	// Revert discards every unpublished change first. It is set when the
	// preview holds saved changes that the snapshots cannot account for.
	Revert        bool
	PreviewWrites []string
	Deploy        bool
	PendingWrite  bool
}

func desiredACLs(s ManagedAppSpec) (json.RawMessage, json.RawMessage, json.RawMessage) {
	return s.Rights, canonicalValue(s.RecordRights), canonicalValue(s.FieldRights)
}
func settingsWithDesired(s ManagedAppSpec, base map[string]json.RawMessage) map[string]json.RawMessage {
	out := cloneRawMap(base)
	out["name"] = canonicalValue(s.Name)
	out["description"] = canonicalValue(s.Description)
	return out
}
func otherSettings(a map[string]json.RawMessage) map[string]json.RawMessage {
	out := cloneRawMap(a)
	delete(out, "name")
	delete(out, "description")
	return out
}
func snapshotManagedDifference(a, b AppBaseline) int {
	n := 0
	if !sameSettings(a.Settings, b.Settings) {
		n++
	}
	if !equalACL("app", a.AppACL, b.AppACL) {
		n++
	}
	if !equalACL("record", a.RecordACL, b.RecordACL) {
		n++
	}
	if !equalACL("field", a.FieldACL, b.FieldACL) {
		n++
	}
	if !sameCustomization(a.Customize, b.Customize) {
		n++
	}
	return n
}
func finalPreviewACL(s ManagedAppSpec) (json.RawMessage, json.RawMessage, json.RawMessage) {
	a, r, f := desiredACLs(s)
	if s.Pending != nil {
		if s.Pending.Kind == "record" {
			r = s.Pending.Rights
		} else {
			f = s.Pending.Rights
		}
	}
	return a, r, f
}

// PlanOwnedRestore never publishes a change it did not plan. Unpublished
// changes to fields or other settings, and before a deployment any saved
// revision that the visible differences do not explain, are discarded with
// Revert; the caller then plans again from the reverted preview. Deployed
// field changes stop. Preview-only correction never publishes.
func PlanOwnedRestore(ref OwnedApp, s ManagedAppSpec, live, preview AppBaseline) (RestorePlan, error) {
	var plan RestorePlan
	if err := ValidateRestoreSpec(s); err != nil {
		return plan, err
	}
	if !matchFields(ref.Baseline.Fields, live.Fields, s.Fields) {
		return plan, errors.New("deployed field changes; restoration does not rewrite fields")
	}
	if !sameRawMap(live.Fields, preview.Fields) || !sameSettings(otherSettings(live.Settings), otherSettings(preview.Settings)) {
		return RestorePlan{Revert: true}, nil
	}
	// Already deployed unrelated settings are preserved, never overwritten.
	wantSettings := settingsWithDesired(s, live.Settings)
	a, r, f := desiredACLs(s)
	plan.Deploy = !sameSettings(live.Settings, wantSettings) || !equalACL("app", live.AppACL, a) || !equalACL("record", live.RecordACL, r) || !equalACL("field", live.FieldACL, f) || !sameCustomization(live.Customize, desiredCustomization(s.Scripts))
	targetA, targetR, targetF := a, r, f
	if !plan.Deploy {
		// Live is already desired; directly restore the intended final preview.
		// Do not publish a second deployment merely to fix a draft.
		targetA, targetR, targetF = finalPreviewACL(s)
	}
	if !sameSettings(preview.Settings, wantSettings) {
		plan.PreviewWrites = append(plan.PreviewWrites, "settings")
	}
	if !equalACL("app", preview.AppACL, targetA) {
		plan.PreviewWrites = append(plan.PreviewWrites, "app")
	}
	if !equalACL("record", preview.RecordACL, targetR) {
		plan.PreviewWrites = append(plan.PreviewWrites, "record")
	}
	if !equalACL("field", preview.FieldACL, targetF) {
		plan.PreviewWrites = append(plan.PreviewWrites, "field")
	}
	if !sameCustomization(preview.Customize, desiredCustomization(s.Scripts)) {
		plan.PreviewWrites = append(plan.PreviewWrites, "javascript")
	}
	if plan.Deploy && s.Pending != nil {
		plan.PendingWrite = true
	}
	// If no deployment and an intentional draft needs changing, defer that
	// kind to the end as well (after any roster restoration).
	if !plan.Deploy && s.Pending != nil {
		w := plan.PreviewWrites[:0]
		for _, step := range plan.PreviewWrites {
			if step == s.Pending.Kind {
				plan.PendingWrite = true
			} else {
				w = append(w, step)
			}
		}
		plan.PreviewWrites = w
	}
	delta, e := revisionOffset(live.Revision, preview.Revision)
	if e != nil {
		return plan, e
	}
	if plan.Deploy {
		if delta != snapshotManagedDifference(live, preview) {
			return RestorePlan{Revert: true}, nil
		}
	}
	return plan, nil
}

// ValidateRestoreSpec requires the provisioning principal to retain direct
// record permissions in the desired configuration. This does not prove
// permissions in a changed live app; actual reads must still succeed.
func ValidateRestoreSpec(s ManagedAppSpec) error {
	if err := ValidateManagedAppSpec(s); err != nil {
		return err
	}
	if len(s.Records) > 0 && uniqueRosterKey(s) == "" {
		return errors.New("roster restoration requires a unique text field on every record")
	}
	var appRights []struct {
		Entity          Entity `json:"entity"`
		RecordViewable  bool   `json:"recordViewable"`
		RecordEditable  bool   `json:"recordEditable"`
		RecordDeletable bool   `json:"recordDeletable"`
	}
	if json.Unmarshal(s.Rights, &appRights) != nil || len(appRights) == 0 || !appRights[0].RecordViewable || !appRights[0].RecordEditable || !appRights[0].RecordDeletable {
		return errors.New("creator needs explicit record view/edit/delete rights for roster restoration")
	}
	// If record ACLs are configured, every rule and the all-record fallback
	// must keep the same direct provisioning user's access.
	fallback := len(s.RecordRights) == 0
	for _, r := range s.RecordRights {
		if r.FilterCond == "" {
			fallback = true
		}
		if len(r.Entities) == 0 {
			return errors.New("roster restoration needs direct creator record permissions")
		}
		e := r.Entities[0]
		if e.Entity.Type != "USER" || e.Entity.Code != s.Space.Identity.Creator || !e.Viewable || !e.Editable || !e.Deletable {
			return errors.New("each record ACL must preserve provisioning user's view/edit/delete access")
		}
	}
	if !fallback {
		return errors.New("record ACL must include an all-record fallback for provisioning user")
	}
	for _, r := range s.FieldRights {
		if len(r.Entities) == 0 {
			return errors.New("field ACL must preserve provisioning user write access")
		}
		e := r.Entities[0]
		if e.Entity.Type != "USER" || e.Entity.Code != s.Space.Identity.Creator || e.Accessibility != "WRITE" {
			return errors.New("each field ACL must preserve provisioning user write access")
		}
	}
	return nil
}

type CurrentRosterRecord struct {
	ID, Revision string
	Values       map[string]ManagedFieldValue
}
type RosterUpdate struct {
	ID       string                       `json:"id"`
	Revision string                       `json:"revision"`
	Record   map[string]ManagedFieldValue `json:"record"`
}
type RosterPlan struct {
	Updates                    []RosterUpdate
	Inserts                    []map[string]ManagedFieldValue
	DeleteIDs, DeleteRevisions []string
}

func (p RosterPlan) Changed() bool { return len(p.Updates)+len(p.Inserts)+len(p.DeleteIDs) != 0 }

// PlanRosterRestore compares the uniquely keyed observed roster with the
// desired records; no desired records means an empty roster. Only exact,
// bounded IDs/revisions from the verified app enter updates/deletes. Unknown
// or duplicate keys stop. A row whose other unique value changed is deleted
// and inserted again: as updates, two such rows could block each other.
func PlanRosterRestore(s ManagedAppSpec, current []CurrentRosterRecord) (RosterPlan, error) {
	var p RosterPlan
	key := uniqueRosterKey(s)
	if key == "" && len(s.Records) > 0 || len(current) > 100 {
		return p, errors.New("roster identity or count is not safely bounded")
	}
	unique := map[string]bool{}
	for _, f := range s.Fields {
		unique[f.Code] = f.Unique
	}
	rows := map[string]CurrentRosterRecord{}
	ids := map[string]bool{}
	for _, r := range current {
		if validID(r.ID) != nil || !revisionPattern.MatchString(r.Revision) || ids[r.ID] {
			return p, errors.New("unverified current roster identity")
		}
		k := r.ID
		if key != "" {
			if v, ok := r.Values[key]; !ok || json.Unmarshal(v.Value, &k) != nil || k == "" {
				return p, errors.New("unverified current roster identity")
			}
		}
		if _, exists := rows[k]; exists {
			return p, errors.New("duplicate current roster key")
		}
		ids[r.ID] = true
		rows[k] = r
	}
	for _, want := range s.Records {
		var k string
		if json.Unmarshal(want[key].Value, &k) != nil || k == "" {
			return p, errors.New("invalid expected roster key")
		}
		r, ok := rows[k]
		if !ok {
			p.Inserts = append(p.Inserts, want)
			continue
		}
		changes := map[string]ManagedFieldValue{}
		replace := false
		for code, v := range want {
			actual, ok := r.Values[code]
			if !ok {
				return p, errors.New("record field not visible")
			}
			if !sameJSON(actual.Value, v.Value) {
				changes[code] = v
				replace = replace || unique[code]
			}
		}
		if replace {
			p.Inserts = append(p.Inserts, want)
			continue
		}
		delete(rows, k)
		if len(changes) > 0 {
			p.Updates = append(p.Updates, RosterUpdate{ID: r.ID, Revision: r.Revision, Record: changes})
		}
	}
	keys := make([]string, 0, len(rows))
	for k := range rows {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		p.DeleteIDs = append(p.DeleteIDs, rows[k].ID)
		p.DeleteRevisions = append(p.DeleteRevisions, rows[k].Revision)
	}
	return p, nil
}
func (c *Client) readOwnedRoster(ctx context.Context, id string, s ManagedAppSpec) ([]CurrentRosterRecord, error) {
	var r struct {
		Records []map[string]struct {
			Type  string          `json:"type"`
			Value json.RawMessage `json:"value"`
		} `json:"records"`
		Total numberString `json:"totalCount"`
	}
	q := url.Values{"app": {id}, "query": {"limit 101"}, "totalCount": {"true"}}
	q.Set("fields[0]", "$id")
	q.Set("fields[1]", "$revision")
	for i, f := range s.Fields {
		q.Set("fields["+strconv.Itoa(i+2)+"]", f.Code)
	}
	if err := c.do(ctx, "GET", "/k/v1/records.json", q, nil, &r); err != nil {
		return nil, err
	}
	total, e := strconv.Atoi(string(r.Total))
	if e != nil || r.Records == nil || total != len(r.Records) || total > 100 {
		return nil, errors.New("full visible roster count not established")
	}
	out := []CurrentRosterRecord{}
	for _, row := range r.Records {
		var record CurrentRosterRecord
		if json.Unmarshal(row["$id"].Value, &record.ID) != nil || json.Unmarshal(row["$revision"].Value, &record.Revision) != nil {
			return nil, errors.New("record identity/revision unavailable")
		}
		record.Values = map[string]ManagedFieldValue{}
		for _, f := range s.Fields {
			v, ok := row[f.Code]
			if !ok || v.Type != f.Type || v.Value == nil {
				return nil, errors.New("configured record field is not visible")
			}
			record.Values[f.Code] = ManagedFieldValue{Value: v.Value}
		}
		out = append(out, record)
	}
	return out, nil
}

type OwnedDrift struct {
	OwnershipVerified bool
	ParentVerified    bool
	Definition        RestorePlan
	Roster            RosterPlan
}

func (d OwnedDrift) Labels() []string {
	labels := []string{}
	if d.Definition.Deploy {
		labels = append(labels, "deployed_settings")
	}
	if d.Definition.Revert || len(d.Definition.PreviewWrites) > 0 || d.Definition.PendingWrite {
		labels = append(labels, "preview_settings")
	}
	if d.Roster.Changed() {
		labels = append(labels, "roster")
	}
	return labels
}
func (c *Client) ObserveOwnedDrift(ctx context.Context, ref OwnedApp, s ManagedAppSpec) (OwnedDrift, error) {
	var d OwnedDrift
	if ref.Space != s.Space || validID(ref.AppID) != nil {
		return d, errors.New("invalid owned app reference")
	}
	if err := c.VerifyManagedSpace(ctx, ref.Space); err != nil {
		return d, err
	}
	d.ParentVerified = true
	if err := c.VerifyManagedApp(ctx, ref.AppID, ref.Space); err != nil {
		if structuredNotVisible(err) {
			return d, ErrOwnedAppNotVisible
		}
		return d, err
	}
	d.OwnershipVerified = true
	live, err := c.readAppSnapshot(ctx, ref.AppID, false)
	if err != nil {
		return d, err
	}
	preview, err := c.readAppSnapshot(ctx, ref.AppID, true)
	if err != nil {
		return d, err
	}
	d.Definition, err = PlanOwnedRestore(ref, s, live, preview)
	if err != nil {
		return d, err
	}
	records, err := c.readOwnedRoster(ctx, ref.AppID, s)
	if err != nil {
		return d, err
	}
	d.Roster, err = PlanRosterRestore(s, records)
	return d, err
}

func (c *Client) RestoreOwnedApp(ctx context.Context, ref OwnedApp, s ManagedAppSpec, prior ManagedProgress, checkpoint func(ManagedProgress) error) error {
	if checkpoint == nil || ref.Space != s.Space || validID(ref.AppID) != nil {
		return errors.New("invalid owned restoration")
	}
	if err := c.VerifyManagedApp(ctx, ref.AppID, ref.Space); err != nil {
		return err
	}
	// Check the entire initial desired scope before any write.
	if err := ValidateRestoreSpec(s); err != nil {
		return err
	}
	id := ref.AppID
	resuming := prior.Stage == "restore_deploy_submitting"
	if resuming {
		if prior.AppID != id || !revisionPattern.MatchString(prior.Revision) {
			return errors.New("invalid recorded deployment checkpoint")
		}
		if err := c.waitDeploymentIdle(ctx, id); err != nil {
			return err
		}
	}
	live, err := c.readAppSnapshot(ctx, id, false)
	if err != nil {
		return err
	}
	preview, err := c.readAppSnapshot(ctx, id, true)
	if err != nil {
		return err
	}
	var plan RestorePlan
	if resuming {
		a, r, f := desiredACLs(s)
		matches := func(x AppBaseline) bool {
			return x.Revision == prior.Revision && sameSettings(x.Settings, settingsWithDesired(s, live.Settings)) && matchFields(ref.Baseline.Fields, x.Fields, s.Fields) && equalACL("app", x.AppACL, a) && equalACL("record", x.RecordACL, r) && equalACL("field", x.FieldACL, f) && sameCustomization(x.Customize, desiredCustomization(s.Scripts))
		}
		// Submitting the recorded revision again is safe only while the preview
		// is exactly what was submitted and the live app is still behind it.
		if resuming = matches(preview); resuming {
			plan = RestorePlan{Deploy: !matches(live), PendingWrite: s.Pending != nil}
		}
	}
	if !resuming {
		plan, err = PlanOwnedRestore(ref, s, live, preview)
		if err != nil {
			return err
		}
		if plan.Revert {
			if preview, err = c.revertPreview(ctx, id, preview.Revision, live); err != nil {
				return err
			}
			// The preview now equals the live app, whatever its revision is.
			clean := preview
			clean.Revision = live.Revision
			if plan, err = PlanOwnedRestore(ref, s, live, clean); err != nil {
				return err
			}
		}
	}
	p := ManagedProgress{AppID: id, Revision: preview.Revision, RecordIDs: []string{}}
	save := func(stage string) error {
		p.Stage = stage
		cp := p
		cp.RecordIDs = append([]string{}, p.RecordIDs...)
		return checkpoint(cp)
	}
	if err = save("restoring"); err != nil {
		return err
	}
	a, r, f := desiredACLs(s)
	if !plan.Deploy {
		a, r, f = finalPreviewACL(s)
	}
	for _, step := range plan.PreviewWrites {
		var rev string
		switch step {
		case "settings":
			rev, err = c.writeManagedSettings(ctx, id, p.Revision, s)
		case "app":
			rev, err = c.writeRevision(ctx, "PUT", "/k/v1/preview/app/acl.json", id, p.Revision, "rights", a)
		case "record":
			rev, err = c.writeRevision(ctx, "PUT", "/k/v1/preview/record/acl.json", id, p.Revision, "rights", r)
		case "field":
			rev, err = c.writeRevision(ctx, "PUT", "/k/v1/preview/field/acl.json", id, p.Revision, "rights", f)
		case "javascript":
			rev, err = c.writeScripts(ctx, id, p.Revision, s.Scripts)
		default:
			return errors.New("unknown restore stage")
		}
		if err != nil {
			return err
		}
		offset, e := revisionOffset(p.Revision, rev)
		if e != nil || offset != 1 {
			return errors.New("unexpected restoration revision")
		}
		p.Revision = rev
		if err = save("restored_" + step); err != nil {
			return err
		}
	}
	if plan.Deploy {
		// Positively read back the exact intended (non-pending) settings before
		// publishing. Unrelated settings are preserved from the current live app.
		observed, e := c.readAppSnapshot(ctx, id, true)
		if e != nil {
			return e
		}
		want := settingsWithDesired(s, live.Settings)
		wa, wr, wf := desiredACLs(s)
		if observed.Revision != p.Revision || !sameSettings(observed.Settings, want) || !matchFields(ref.Baseline.Fields, observed.Fields, s.Fields) || !equalACL("app", observed.AppACL, wa) || !equalACL("record", observed.RecordACL, wr) || !equalACL("field", observed.FieldACL, wf) || !sameCustomization(observed.Customize, desiredCustomization(s.Scripts)) {
			return errors.New("restoration preview readback differs; no deploy")
		}
		if err = save("restore_deploy_submitting"); err != nil {
			return err
		}
		if err = c.deployAtRevision(ctx, id, p.Revision); err != nil {
			return err
		}
		if err = save("restore_deployed"); err != nil {
			return err
		}
	}
	// Observe the deployed target and exact revisions before any live record
	// mutation. The only record writes are typed operations in this verified
	// dedicated app, never the legacy arbitrary app path.
	live, err = c.readAppSnapshot(ctx, id, false)
	if err != nil {
		return err
	}
	wa, wr, wf := desiredACLs(s)
	if !equalACL("app", live.AppACL, wa) || !equalACL("record", live.RecordACL, wr) || !equalACL("field", live.FieldACL, wf) || !sameCustomization(live.Customize, desiredCustomization(s.Scripts)) || !sameSettings(live.Settings, settingsWithDesired(s, live.Settings)) {
		return errors.New("live restoration not confirmed")
	}
	if err = c.VerifyManagedApp(ctx, id, ref.Space); err != nil {
		return err
	}
	current, err := c.readOwnedRoster(ctx, id, s)
	if err != nil {
		return err
	}
	roster, err := PlanRosterRestore(s, current)
	if err != nil {
		return err
	}
	if err = c.applyRosterPlan(ctx, ref, roster); err != nil {
		return err
	}
	if len(s.Records) > 0 {
		p.RecordIDs, err = c.recoverManagedRecordIDs(ctx, id, s)
		if err != nil {
			return err
		}
		if err = c.verifyManagedRecords(ctx, id, p.RecordIDs, s); err != nil {
			return err
		}
	}
	if err = save("roster_restored"); err != nil {
		return err
	}
	if plan.PendingWrite && s.Pending != nil {
		snap, e := c.readAppSnapshot(ctx, id, true)
		if e != nil {
			return e
		}
		if snap.Revision != p.Revision {
			return errors.New("preview revision unexpectedly changed before pending ACL")
		}
		// Exact final draft comparison prevents overwriting other pending edits.
		finalA, finalR, finalF := finalPreviewACL(s)
		if !sameSettings(snap.Settings, settingsWithDesired(s, snap.Settings)) || !matchFields(ref.Baseline.Fields, snap.Fields, s.Fields) || !equalACL("app", snap.AppACL, finalA) || !sameCustomization(snap.Customize, desiredCustomization(s.Scripts)) || (s.Pending.Kind != "record" && !equalACL("record", snap.RecordACL, finalR)) || (s.Pending.Kind != "field" && !equalACL("field", snap.FieldACL, finalF)) {
			return errors.New("unknown preview edit before pending restoration")
		}
		normalized, e := NormalizeManagedACL(s.Pending.Kind, s.Pending.Rights)
		if e != nil {
			return e
		}
		rev, e := c.writeRevision(ctx, "PUT", "/k/v1/preview/"+s.Pending.Kind+"/acl.json", id, snap.Revision, "rights", normalized)
		if e != nil {
			return e
		}
		offset, e := revisionOffset(snap.Revision, rev)
		if e != nil || offset != 1 {
			return errors.New("pending revision unexpected")
		}
		p.Revision = rev
	}
	drift, err := c.ObserveOwnedDrift(ctx, ref, s)
	if err != nil {
		return err
	}
	if len(drift.Labels()) != 0 {
		return errors.New("restoration readback still differs")
	}
	return save("complete")
}

// revertPreview discards every unpublished change of a verified owned app and
// returns the preview once it is read back as equal to the live app.
func (c *Client) revertPreview(ctx context.Context, id, revision string, live AppBaseline) (AppBaseline, error) {
	if err := c.do(ctx, "POST", "/k/v1/preview/app/deploy.json", nil, map[string]any{"apps": []map[string]string{{"app": id, "revision": revision}}, "revert": true}, nil); err != nil {
		return AppBaseline{}, err
	}
	if err := c.waitDeploymentIdle(ctx, id); err != nil {
		return AppBaseline{}, err
	}
	preview, err := c.readAppSnapshot(ctx, id, true)
	if err != nil {
		return AppBaseline{}, err
	}
	if !sameRawMap(live.Fields, preview.Fields) || snapshotManagedDifference(live, preview) != 0 {
		return AppBaseline{}, errors.New("discarding unpublished changes was not confirmed; nothing was published")
	}
	return preview, nil
}

// Rows are removed before others are written, so that the unique values they
// hold are free. An interrupted run is completed by the next plan.
func (c *Client) applyRosterPlan(ctx context.Context, ref OwnedApp, p RosterPlan) error {
	if len(p.DeleteIDs) > 0 {
		if err := c.VerifyManagedApp(ctx, ref.AppID, ref.Space); err != nil {
			return err
		}
		if err := c.request(ctx, "DELETE", "/k/v1/records.json", nil, map[string]any{"app": ref.AppID, "ids": p.DeleteIDs, "revisions": p.DeleteRevisions}, nil); err != nil {
			return err
		}
	}
	if len(p.Updates) > 0 {
		if err := c.VerifyManagedApp(ctx, ref.AppID, ref.Space); err != nil {
			return err
		}
		var response struct {
			Records []struct {
				ID       numberString `json:"id"`
				Revision numberString `json:"revision"`
			} `json:"records"`
		}
		if err := c.request(ctx, "PUT", "/k/v1/records.json", nil, map[string]any{"app": ref.AppID, "records": p.Updates}, &response); err != nil {
			return err
		}
		if len(response.Records) != len(p.Updates) {
			return errors.New("record update response incomplete")
		}
		for i, r := range response.Records {
			if string(r.ID) != p.Updates[i].ID || !revisionPattern.MatchString(string(r.Revision)) {
				return errors.New("record update identity not confirmed")
			}
		}
	}
	if len(p.Inserts) > 0 {
		if err := c.VerifyManagedApp(ctx, ref.AppID, ref.Space); err != nil {
			return err
		}
		if _, err := c.addManagedRecords(ctx, ref.AppID, p.Inserts); err != nil {
			return err
		}
	}
	return nil
}
