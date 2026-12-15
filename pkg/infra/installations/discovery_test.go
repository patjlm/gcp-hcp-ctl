package installations

import (
	"strings"
	"testing"
)

func TestInstallationStamp(t *testing.T) {
	cases := []struct {
		title, description string
		want               []string
	}{
		{"HCP myinfra01 ingress-op", "", []string{"myinfra01"}},
		{"HCP my-infra2 control-plane", "", []string{"my-infra2"}},
		{"", "OpenShift Hosted Control Plane installation myinfra01 component ingress-op", []string{"myinfra01"}},
		{"", "OpenShift Hosted Control Plane installation myinfra01 role ingress-op", []string{"myinfra01"}},
		{"", "Workload Identity Pool for HyperShift cluster myinfra01", []string{"myinfra01"}},
		{"", "OIDC Provider for HyperShift cluster myinfra01", []string{"myinfra01"}},
		{"worker@example.com", "", nil},
		{"HCP ", "", nil},
		{"HCP UPPERCASE role", "", nil},   // uppercase not allowed in infra IDs
		{"HCP abcd1234567890 x", "", nil}, // exceeds 12 chars
		{"HCP -leading x", "", nil},       // leading hyphen
		{"HCP trailing- x", "", nil},      // trailing hyphen in first token
	}
	for _, tc := range cases {
		got := Stamp(tc.title, tc.description)
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("Stamp(%q, %q) = %v, want %v", tc.title, tc.description, got, tc.want)
		}
	}
}

func TestValidInfraID(t *testing.T) {
	valid := []string{"a", "abc", "my-infra1", "a1b2c3d4e5f6"}
	for _, v := range valid {
		if !ValidInfraID(v) {
			t.Errorf("ValidInfraID(%q) = false, want true", v)
		}
	}
	invalid := []string{"", "1abc", "-abc", "abc-", "ABC", "a_b", "aaaaaaaaaaaaa"}
	for _, v := range invalid {
		if ValidInfraID(v) {
			t.Errorf("ValidInfraID(%q) = true, want false", v)
		}
	}
}
