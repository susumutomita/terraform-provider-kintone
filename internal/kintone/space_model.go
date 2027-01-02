package kintone

import (
	"errors"
	"slices"
	"strings"
)

// SpaceMember is an explicitly configured space member, not an implicit user
// inherited through group or department membership.
type SpaceMember struct {
	Entity struct {
		Type string `json:"type"`
		Code string `json:"code"`
	} `json:"entity"`
	IsAdmin     bool `json:"isAdmin"`
	IncludeSubs bool `json:"includeSubs"`
}

type SpaceSettings struct {
	Name    string
	Private bool
	Members []SpaceMember
}

// NormalizeSpaceMembers returns a copy in stable order without changing the
// configured membership. Membership order is not an authorization precedence.
func NormalizeSpaceMembers(members []SpaceMember) []SpaceMember {
	out := append([]SpaceMember{}, members...)
	slices.SortFunc(out, func(a, b SpaceMember) int {
		if c := strings.Compare(a.Entity.Type, b.Entity.Type); c != 0 {
			return c
		}
		return strings.Compare(a.Entity.Code, b.Entity.Code)
	})
	return out
}

// ValidateSpaceSettings refuses a configuration that would remove the named
// provisioning user's direct administrative membership.
func ValidateSpaceSettings(s SpaceSettings, provisioningUser string) error {
	if strings.TrimSpace(s.Name) == "" {
		return errors.New("a nonempty space name is required")
	}
	seen := map[[2]string]bool{}
	admin := false
	for _, m := range s.Members {
		t, c := m.Entity.Type, m.Entity.Code
		if (t != "USER" && t != "GROUP" && t != "ORGANIZATION") || strings.TrimSpace(c) == "" {
			return errors.New("space members require a supported entity type and a nonempty code")
		}
		if seen[[2]string{t, c}] {
			return errors.New("duplicate space member")
		}
		seen[[2]string{t, c}] = true
		if m.IncludeSubs && t != "ORGANIZATION" {
			return errors.New("include_subs is valid only for organizations")
		}
		if t == "USER" && c == provisioningUser && m.IsAdmin {
			admin = true
		}
	}
	if !admin {
		return errors.New("the provisioning user must remain an explicit space administrator")
	}
	return nil
}

type SpaceChanges struct {
	Settings bool
	Members  bool
}

// PlanSpaceChanges isolates the comparison from HTTP so harmless refreshes
// and member ordering changes do not trigger writes.
func PlanSpaceChanges(current, desired SpaceSettings) SpaceChanges {
	return SpaceChanges{
		Settings: current.Name != desired.Name || current.Private != desired.Private,
		Members:  !slices.Equal(NormalizeSpaceMembers(current.Members), NormalizeSpaceMembers(desired.Members)),
	}
}
