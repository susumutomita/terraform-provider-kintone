package kintone

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strconv"
)

// ManagedResumeStages deliberately excludes any unconfirmed create and
// pre-deployment checkpoint, or an ambiguous deployment submission. The
// public Get App API can only verify a deployed object's actual placement.
func ManagedResumeStages(stage string) bool {
	switch stage {
	case "records_submitting", "records_created", "records_verified", "pending_acl_saved":
		return true
	}
	return false
}

// ResumeManagedApp is an explicitly requested, post-deployment recovery. It
// never creates an app, deploys settings, or inserts a record. A missing or
// ambiguous roster, changed revision, wrong scope, or unresolved preview
// stops recovery. The caller must have inspected the recorded checkpoint.
func (c *Client) ResumeManagedApp(ctx context.Context, s ManagedAppSpec, p ManagedProgress, checkpoint func(ManagedProgress) error) error {
	if checkpoint == nil || !ManagedResumeStages(p.Stage) || validID(p.AppID) != nil || !revisionPattern.MatchString(p.Revision) {
		return errors.New("checkpoint is not eligible for confirmed post-deployment recovery")
	}
	if _, err := PlanManagedAppCreation(s); err != nil {
		return err
	}
	if err := c.VerifyManagedApp(ctx, p.AppID, s.Space); err != nil {
		return err
	}
	live, err := c.settings(ctx, p.AppID, false)
	if err != nil {
		return err
	}
	preview, err := c.settings(ctx, p.AppID, true)
	if err != nil {
		return err
	}
	alreadyPending := p.Stage == "pending_acl_saved"
	if string(preview.Revision) != p.Revision || (!alreadyPending && live.Revision != preview.Revision) || (alreadyPending && (s.Pending == nil || live.Revision == preview.Revision)) {
		return errors.New("app revision differs from checkpoint; inspect before retrying")
	}
	if err = c.verifyManagedDefinition(ctx, p.AppID, s, alreadyPending); err != nil {
		return err
	}
	save := func(stage string) error {
		p.Stage = stage
		copy := p
		copy.RecordIDs = append([]string{}, p.RecordIDs...)
		return checkpoint(copy)
	}
	if p.Stage == "records_submitting" {
		if len(p.RecordIDs) > 0 {
			return errors.New("unrecognized record submission checkpoint")
		}
		ids, e := c.recoverManagedRecordIDs(ctx, p.AppID, s)
		if e != nil {
			return e
		}
		p.RecordIDs = ids
		if err = save("records_created"); err != nil {
			return err
		}
	}
	// Verify only known returned/recovered IDs. No POST /records is permitted
	// in this recovery function even if some records are missing.
	if len(s.Records) > 0 {
		if len(p.RecordIDs) != len(s.Records) {
			return errors.New("record checkpoint is incomplete; no records inserted")
		}
		if err = c.verifyManagedRecords(ctx, p.AppID, p.RecordIDs, s); err != nil {
			return err
		}
	}
	if !alreadyPending {
		if err = save("records_verified"); err != nil {
			return err
		}
		if s.Pending != nil {
			normalized, e := NormalizeManagedACL(s.Pending.Kind, s.Pending.Rights)
			if e != nil {
				return e
			}
			rev, e := c.writeRevision(ctx, "PUT", "/k/v1/preview/"+s.Pending.Kind+"/acl.json", p.AppID, p.Revision, "rights", normalized)
			if e != nil {
				return e
			}
			p.Revision = rev
			if err = save("pending_acl_saved"); err != nil {
				return err
			}
		}
	}
	if err = c.verifyManagedDefinition(ctx, p.AppID, s, true); err != nil {
		return err
	}
	return save("complete")
}

// Recover only a complete, positively matching set in a verified app. An
// explicitly unique text field must identify each synthetic record. We read
// at most one more than the expected number, never delete or reinsert anything.
func (c *Client) recoverManagedRecordIDs(ctx context.Context, id string, s ManagedAppSpec) ([]string, error) {
	key := ""
	for _, f := range s.Fields {
		if f.Type != "SINGLE_LINE_TEXT" || !f.Unique {
			continue
		}
		present := len(s.Records) > 0
		for _, r := range s.Records {
			var value string
			if v, ok := r[f.Code]; !ok || json.Unmarshal(v.Value, &value) != nil || value == "" {
				present = false
				break
			}
		}
		if present {
			key = f.Code
			break
		}
	}
	if key == "" {
		return nil, errors.New("a nonempty unique text key on every record is required for uncertain-submission recovery")
	}
	query := url.Values{"app": {id}, "query": {"limit " + strconv.Itoa(len(s.Records)+1)}}
	// Request only expected fields, not unrelated synthetic app data.
	query.Set("fields[0]", "$id")
	for i, f := range s.Fields {
		query.Set("fields["+strconv.Itoa(i+1)+"]", f.Code)
	}
	var response struct {
		Records []map[string]struct {
			Type  string          `json:"type"`
			Value json.RawMessage `json:"value"`
		} `json:"records"`
	}
	if err := c.do(ctx, "GET", "/k/v1/records.json", query, nil, &response); err != nil {
		return nil, err
	}
	if len(response.Records) != len(s.Records) {
		return nil, errors.New("expected roster not fully visible; do not insert or retry automatically")
	}
	types := map[string]string{}
	for _, f := range s.Fields {
		types[f.Code] = f.Type
	}
	ids := make([]string, len(s.Records))
	seen := map[string]bool{}
	for _, row := range response.Records {
		var rid, actualKey string
		if json.Unmarshal(row["$id"].Value, &rid) != nil || validID(rid) != nil || seen[rid] || json.Unmarshal(row[key].Value, &actualKey) != nil {
			return nil, errors.New("ambiguous recovered record identities")
		}
		seen[rid] = true
		i := slices.IndexFunc(s.Records, func(r map[string]ManagedFieldValue) bool {
			var val string
			return json.Unmarshal(r[key].Value, &val) == nil && val == actualKey
		})
		if i < 0 || ids[i] != "" {
			return nil, errors.New("roster does not match configured unique identities")
		}
		for code, want := range s.Records[i] {
			found, ok := row[code]
			var a, b any
			if !ok || found.Type != types[code] || json.Unmarshal(found.Value, &a) != nil || json.Unmarshal(want.Value, &b) != nil {
				return nil, errors.New("recovered record is missing a configured field")
			}
			aa, _ := json.Marshal(a)
			bb, _ := json.Marshal(b)
			if !bytes.Equal(aa, bb) {
				return nil, errors.New("recovered record differs from configured value")
			}
		}
		ids[i] = rid
	}
	return ids, nil
}
