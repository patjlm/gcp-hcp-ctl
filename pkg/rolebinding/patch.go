package rolebinding

import (
	"fmt"
	"strings"

	gcpv1 "github.com/openshift-online/gecko/platform-api/api/public/v1"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/platformapi"
)

// BuildRoleBindingPatch builds a typed platform API patch for updating a
// RoleBinding. Only supplied fields change; omitted fields are preserved.
// clearConditions replaces the requirement list with an empty one and is
// mutually exclusive with a non-empty conditions slice.
func BuildRoleBindingPatch(subject, roleKind, roleName string, conditions []gcpv1.RoleBindingRequirement, clearConditions bool) (platformapi.RoleBindingPatch, error) {
	var patch platformapi.RoleBindingPatch
	subjectSupplied := strings.TrimSpace(subject) != ""
	roleKindSupplied := strings.TrimSpace(roleKind) != ""
	roleNameSupplied := strings.TrimSpace(roleName) != ""
	if subjectSupplied {
		email, err := NormalizeEmail(subject)
		if err != nil {
			return patch, fmt.Errorf("invalid subject email: %w", err)
		}
		patch.Subject = &email
	}
	if roleKindSupplied || roleNameSupplied {
		if !roleKindSupplied || !roleNameSupplied {
			return patch, fmt.Errorf("role-ref needs both a kind and a name")
		}
		patch.RoleRef = &gcpv1.RoleRef{Kind: roleKind, Name: roleName, APIGroup: gcpv1.GroupVersion.Group}
	}
	switch {
	case clearConditions && len(conditions) > 0:
		return patch, fmt.Errorf("--clear-conditions and --conditions are mutually exclusive")
	case clearConditions:
		empty := make([]gcpv1.RoleBindingRequirement, 0)
		patch.Conditions = &empty
	case len(conditions) > 0:
		patch.Conditions = &conditions
	}
	if patch.Subject == nil && patch.RoleRef == nil && patch.Conditions == nil {
		return patch, fmt.Errorf("at least one update flag is required")
	}
	return patch, nil
}
