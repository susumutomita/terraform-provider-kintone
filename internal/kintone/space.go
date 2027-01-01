package kintone

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

var ErrSpaceNotFound = errors.New("space not visible; absence is not established")

type SpaceIdentity struct {
	ID       string
	ThreadID string
	Creator  string
}

type Space struct {
	Identity SpaceIdentity
	Settings SpaceSettings
}

func (c *Client) Origin() string           { return c.baseURL }
func (c *Client) ProvisioningUser() string { return c.username }

func (c *Client) ReadSpace(ctx context.Context, id string) (Space, error) {
	var s Space
	if !idPattern.MatchString(id) {
		return s, errors.New("space ID must be a positive decimal integer")
	}
	var response struct {
		ID       numberString `json:"id"`
		ThreadID numberString `json:"defaultThread"`
		Name     string       `json:"name"`
		Private  *bool        `json:"isPrivate"`
		Guest    *bool        `json:"isGuest"`
		Creator  struct {
			Code string `json:"code"`
		} `json:"creator"`
	}
	q := url.Values{"id": {id}}
	if err := c.do(ctx, http.MethodGet, "/k/v1/space.json", q, nil, &response); err != nil {
		var api *APIError
		if errors.As(err, &api) && api.StatusCode == http.StatusNotFound && api.Code != "" {
			// A structured 404 can be either absence or lost visibility.
			// Only an acknowledged delete of a verified identity in this
			// call may use the subsequent 404 as additional evidence.
			return s, ErrSpaceNotFound
		}
		return s, err
	}
	if string(response.ID) != id || !idPattern.MatchString(string(response.ThreadID)) ||
		response.Private == nil || response.Guest == nil || *response.Guest ||
		response.Name == "" || response.Creator.Code == "" {
		return s, errors.New("space response did not identify a normal space")
	}
	s.Identity = SpaceIdentity{id, string(response.ThreadID), response.Creator.Code}
	s.Settings.Name = response.Name
	s.Settings.Private = *response.Private
	var members struct {
		Members []struct {
			SpaceMember
			Implicit bool `json:"isImplicit"`
		} `json:"members"`
	}
	if err := c.do(ctx, http.MethodGet, "/k/v1/space/members.json", q, nil, &members); err != nil {
		return Space{}, err
	}
	if members.Members == nil {
		return Space{}, errors.New("space member response omitted members")
	}
	for _, m := range members.Members {
		if !m.Implicit {
			s.Settings.Members = append(s.Settings.Members, m.SpaceMember)
		}
	}
	s.Settings.Members = NormalizeSpaceMembers(s.Settings.Members)
	return s, nil
}

func (c *Client) CreateSpace(ctx context.Context, templateID string, desired SpaceSettings) (string, error) {
	if !idPattern.MatchString(templateID) {
		return "", errors.New("space template ID must be a positive decimal integer")
	}
	if err := ValidateSpaceSettings(desired, c.username); err != nil {
		return "", err
	}
	// Only this typed creation entry point can use the documented template
	// endpoint; the original app mutation guard remains unchanged.
	var response struct {
		ID numberString `json:"id"`
	}
	body := struct {
		ID      string        `json:"id"`
		Name    string        `json:"name"`
		Private bool          `json:"isPrivate"`
		Guest   bool          `json:"isGuest"`
		Members []SpaceMember `json:"members"`
	}{templateID, desired.Name, desired.Private, false, NormalizeSpaceMembers(desired.Members)}
	if err := c.request(ctx, http.MethodPost, "/k/v1/template/space.json", nil, body, &response); err != nil {
		return "", err
	}
	if !idPattern.MatchString(string(response.ID)) {
		return "", errors.New("create response omitted a valid space ID; inspect the tenant before retrying")
	}
	return string(response.ID), nil
}

// VerifySpaceIdentity checks the remote object's durable identifiers against
// the identity recorded after successful creation. The space name may drift.
func VerifySpaceIdentity(current, recorded SpaceIdentity) error {
	if !idPattern.MatchString(recorded.ID) || !idPattern.MatchString(recorded.ThreadID) ||
		recorded.Creator == "" || current != recorded {
		return errors.New("space identity does not match the recorded resource")
	}
	return nil
}

// ManagedSpace is checkpointed only after a successful create and identity
// readback. Callers must use the exact recorded origin and identity.
type ManagedSpace struct {
	Origin   string
	Identity SpaceIdentity
	Created  bool
}

func (c *Client) checkManagedSpace(ref ManagedSpace) error {
	if !ref.Created || ref.Origin != c.baseURL || ref.Identity.Creator != c.username {
		return errors.New("space was not created by this configuration with the current tenant and provisioning user")
	}
	if err := VerifySpaceIdentity(ref.Identity, ref.Identity); err != nil {
		return err
	}
	return nil
}

func (c *Client) UpdateManagedSpace(ctx context.Context, ref ManagedSpace, desired SpaceSettings) error {
	if err := c.checkManagedSpace(ref); err != nil {
		return err
	}
	if err := ValidateSpaceSettings(desired, c.username); err != nil {
		return err
	}
	current, err := c.ReadSpace(ctx, ref.Identity.ID)
	if err != nil {
		return err
	}
	if err := VerifySpaceIdentity(current.Identity, ref.Identity); err != nil {
		return err
	}
	changes := PlanSpaceChanges(current.Settings, desired)
	if changes.Members {
		// Restore explicit administrative membership before changing privacy.
		body := struct {
			ID      string        `json:"id"`
			Members []SpaceMember `json:"members"`
		}{ref.Identity.ID, NormalizeSpaceMembers(desired.Members)}
		if err := c.request(ctx, http.MethodPut, "/k/v1/space/members.json", nil, body, nil); err != nil {
			return err
		}
	}
	if changes.Settings {
		body := struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Private bool   `json:"isPrivate"`
		}{ref.Identity.ID, desired.Name, desired.Private}
		if err := c.request(ctx, http.MethodPut, "/k/v1/space.json", nil, body, nil); err != nil {
			return err
		}
	}
	observed, err := c.ReadSpace(ctx, ref.Identity.ID)
	if err != nil {
		return err
	}
	if err := VerifySpaceIdentity(observed.Identity, ref.Identity); err != nil {
		return err
	}
	if PlanSpaceChanges(observed.Settings, desired) != (SpaceChanges{}) {
		return errors.New("space settings did not match the requested state after update")
	}
	return nil
}

// DeleteManagedSpace is limited to an explicitly approved, previously created
// space. It refuses ambiguous identity and preserves the recorded ID on error.
func (c *Client) DeleteManagedSpace(ctx context.Context, ref ManagedSpace, approved bool) error {
	if !approved {
		return errors.New("space deletion requires explicit opt-in")
	}
	if err := c.checkManagedSpace(ref); err != nil {
		return err
	}
	current, err := c.ReadSpace(ctx, ref.Identity.ID)
	if err != nil {
		return fmt.Errorf("space %s not confirmed absent: %w", ref.Identity.ID, err)
	}
	if err := VerifySpaceIdentity(current.Identity, ref.Identity); err != nil {
		return err
	}
	if err := c.request(ctx, http.MethodDelete, "/k/v1/space.json", nil, struct {
		ID string `json:"id"`
	}{ref.Identity.ID}, nil); err != nil {
		return fmt.Errorf("space %s deletion not confirmed: %w", ref.Identity.ID, err)
	}
	_, err = c.ReadSpace(ctx, ref.Identity.ID)
	if errors.Is(err, ErrSpaceNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("space %s deletion not confirmed: %w", ref.Identity.ID, err)
	}
	return fmt.Errorf("space %s still exists after deletion request", ref.Identity.ID)
}
