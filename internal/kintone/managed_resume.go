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

// Recover only a complete, positively matching set in a verified app. An
// explicitly unique text field must identify each synthetic record. We read
// at most one more than the expected number, never delete or reinsert anything.
func (c *Client) recoverManagedRecordIDs(ctx context.Context, id string, s ManagedAppSpec) ([]string, error) {
	key := uniqueRosterKey(s)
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
