package installations

import (
	"context"
	"strings"
	"testing"

	computev1 "google.golang.org/api/compute/v1"
	iamv1 "google.golang.org/api/iam/v1"

	gcpv1 "github.com/openshift-online/gecko/platform-api/api/public/v1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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

type fakeIAMClient struct {
	accounts []*iamv1.ServiceAccount
	pools    []*iamv1.WorkloadIdentityPool
	roles    []*iamv1.Role
}

func (f fakeIAMClient) ListServiceAccounts(ctx context.Context) ([]*iamv1.ServiceAccount, error) {
	return f.accounts, nil
}

func (f fakeIAMClient) ListWorkloadIdentityPools(ctx context.Context) ([]*iamv1.WorkloadIdentityPool, error) {
	return f.pools, nil
}

func (f fakeIAMClient) ListProjectRoles(ctx context.Context) ([]*iamv1.Role, error) {
	return f.roles, nil
}

type fakeNetworkClient struct {
	networks []*computev1.Network
	subnets  map[string][]*computev1.Subnetwork
	routers  map[string][]*computev1.Router
}

func (f fakeNetworkClient) ListNetworks(ctx context.Context) ([]*computev1.Network, error) {
	return f.networks, nil
}

func (f fakeNetworkClient) AggregatedSubnets(ctx context.Context) (map[string][]*computev1.Subnetwork, error) {
	return f.subnets, nil
}

func (f fakeNetworkClient) AggregatedRouters(ctx context.Context) (map[string][]*computev1.Router, error) {
	return f.routers, nil
}

func fixtureInput() Input {
	return Input{
		IAM: fakeIAMClient{
			accounts: []*iamv1.ServiceAccount{{Name: "projects/p/serviceAccounts/sa@p.iam.gserviceaccount.com", Email: "sa@p.iam.gserviceaccount.com", DisplayName: "HCP aaabbb-aaa control-plane"}},
			pools:    []*iamv1.WorkloadIdentityPool{{Name: "projects/p/locations/global/workloadIdentityPools/test", State: "ACTIVE", DisplayName: "Workload Identity Pool for HyperShift cluster aaabbb-aaa"}},
			roles:    []*iamv1.Role{{Name: "projects/p/roles/hcp_aaabbb-aaa_role", Title: "HCP aaabbb-aaa ingress-op"}},
		},
		Network: fakeNetworkClient{
			networks: []*computev1.Network{{Name: "aaabbb-aaa-network"}},
			subnets:  map[string][]*computev1.Subnetwork{"us-east1": {{Name: "aaabbb-aaa-subnet"}}},
			routers:  map[string][]*computev1.Router{"us-east1": {{Name: "aaabbb-aaa-router"}}},
		},
		Clusters: []*gcpv1.Cluster{{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-1"},
			Spec: gcpv1.ClusterSpec{
				InfraID:  "aaabbb-aaa",
				Platform: gcpv1.ClusterPlatformSpec{GCP: &gcpv1.GCPClusterPlatform{Region: "us-east1"}},
			},
		}},
	}
}

func TestFilterByRegion(t *testing.T) {
	mk := func(id, region string) Installation {
		return Installation{ID: id, Region: region, Sources: []string{"network:subnets"}}
	}
	base := DiscoveryResult{Installations: []Installation{mk("a", "us-east1"), mk("b", "europe-west1"), mk("c", "")}, Problems: []string{"kept"}}

	kept, hidden := FilterByRegion(base, "us-east1")
	ids := []string{}
	for _, inst := range kept.Installations {
		ids = append(ids, inst.ID)
	}
	if strings.Join(ids, ",") != "a,c" || hidden != 1 {
		t.Errorf("region filter must keep attributable region + unattributed installs, got ids=%v hidden=%d", ids, hidden)
	}
	if len(kept.Problems) != 1 {
		t.Errorf("problems must survive the filter, got %v", kept.Problems)
	}

	strict, hidden := FilterByRegion(base, "")
	if len(strict.Installations) != 3 || hidden != 0 {
		t.Errorf("empty region must be the identity, got %d installs hidden %d", len(strict.Installations), hidden)
	}

	none, hidden := FilterByRegion(base, "europe-west3")
	ids = []string{}
	for _, inst := range none.Installations {
		ids = append(ids, inst.ID)
	}
	if strings.Join(ids, ",") != "c" || hidden != 2 {
		t.Errorf("region with only unknown attribution must keep only unattributed installs, got ids=%v hidden=%d", ids, hidden)
	}
}

func resourceKinds(in []Installation) map[string][]string {
	out := map[string][]string{}
	for _, inst := range in {
		for _, r := range inst.Resources {
			out[inst.ID] = append(out[inst.ID], r.Kind)
		}
	}
	return out
}

func TestDiscoverRecordsResourcesPerInstallation(t *testing.T) {
	res := Discover(context.Background(), fixtureInput())

	kinds := resourceKinds(res.Installations)
	got := kinds["aaabbb-aaa"]
	for _, want := range []string{"cluster", "network", "subnet", "router", "service-account", "pool", "custom-role"} {
		found := false
		for _, kind := range got {
			if kind == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected resource kind %q under aaabbb-aaa, got %v", want, got)
		}
	}
	for _, inst := range res.Installations {
		if inst.Resources == nil {
			t.Errorf("installation %q must carry a non-nil resources slice so -o json prints []", inst.ID)
		}
		for _, r := range inst.Resources {
			if r.Item == nil {
				t.Errorf("resource %q under %q carries no raw object", r.Name, inst.ID)
			}
		}
	}
}

func TestDiscoverIAMExcludesNetworkResources(t *testing.T) {
	res := DiscoverIAM(context.Background(), fixtureInput())
	for _, inst := range res.Installations {
		for _, r := range inst.Resources {
			switch r.Kind {
			case "network", "subnet", "router":
				t.Errorf("DiscoverIAM recorded network resources: %+v", r)
			}
		}
	}
}

func TestDiscoverNetworkExcludesIAMResources(t *testing.T) {
	res := DiscoverNetwork(context.Background(), fixtureInput())
	for _, inst := range res.Installations {
		for _, r := range inst.Resources {
			switch r.Kind {
			case "service-account", "pool", "custom-role":
				t.Errorf("DiscoverNetwork recorded IAM resources: %+v", r)
			}
		}
	}
}

func TestDiscoverNetworkCarriesRegion(t *testing.T) {
	res := DiscoverNetwork(context.Background(), fixtureInput())
	regions := map[string]string{}
	for _, inst := range res.Installations {
		for _, r := range inst.Resources {
			regions[r.Kind] = r.Region
		}
	}
	if regions["subnet"] != "us-east1" || regions["router"] != "us-east1" {
		t.Errorf("regional artifacts must carry their region, got %v", regions)
	}
	if regions["network"] != "" {
		t.Errorf("networks are global, got region %q", regions["network"])
	}
}
