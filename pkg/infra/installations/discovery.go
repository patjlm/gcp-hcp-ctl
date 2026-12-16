// Package installations discovers HyperShift installation infra IDs in a GCP
// project, read-only. It is the single implementation behind both the `osd
// tui` installations view and any CLI surface that wants the same list.
package installations

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/output"

	computev1 "google.golang.org/api/compute/v1"
	iamv1 "google.golang.org/api/iam/v1"

	gcpv1 "github.com/openshift-online/gecko/platform-api/api/public/v1"
)

// Installation is one infra ID discoverable in the project, with the sources
// that reported it (clusters via the platform API, GCP probes otherwise), the
// region (when determined from cluster spec or the subnets/routers carrying
// the infra ID) and the raw resources found for it. JSON/YAML consumers get
// the raw API objects via Resources.
type Installation struct {
	ID        string               `json:"id"`
	Region    string               `json:"region"`
	Sources   []string             `json:"sources"`
	Resources []DiscoveredResource `json:"resources"`
}

// Client is the read seam discover uses; *gcpiam.Client satisfies it.
type Client interface {
	ListServiceAccounts(ctx context.Context) ([]*iamv1.ServiceAccount, error)
	ListWorkloadIdentityPools(ctx context.Context) ([]*iamv1.WorkloadIdentityPool, error)
	ListProjectRoles(ctx context.Context) ([]*iamv1.Role, error)
}

// DiscoveredResource is one cloud resource found by a probe, with its kind,
// region (empty for global artifacts), name and the raw API object. Resources
// are always part of their parent Installation (the infra ID is the parent's
// ID), so attribution is not repeated here.
type DiscoveredResource struct {
	Kind   string      `json:"kind"` // cluster, network, subnet, router, service-account, pool, custom-role
	Region string      `json:"region,omitempty"`
	Name   string      `json:"name"`
	Item   interface{} `json:"item"`
}

// DiscoveryResult carries the found installations (each with its discovered
// resources) and the per-probe problems. A probe failure is reported, never
// hidden: an empty list never masquerades as an empty project.
type DiscoveryResult struct {
	Installations []Installation
	Problems      []string
}

// NetworkClient is the read seam for network-side probes. Networks are
// global; subnets and routers are discovered via aggregated lists, so no
// region is required to learn both whether they exist and which region they
// live in. Regional probes are gone.
type NetworkClient interface {
	ListNetworks(ctx context.Context) ([]*computev1.Network, error)
	AggregatedSubnets(ctx context.Context) (map[string][]*computev1.Subnetwork, error)
	AggregatedRouters(ctx context.Context) (map[string][]*computev1.Router, error)
}

// NewProbeInput builds the probe input by invoking the given client
// factories. nil factory means "skip this probe"; a factory returning an
// error yields a probe failure (never a typed-nil interface). Network
// probing is regionless (aggregated API) and ignores any configured region.
func NewProbeInput(iamWork func() (Client, error), netWork func() (NetworkClient, error), clusters []*gcpv1.Cluster) Input {
	in := Input{Clusters: clusters}
	if iamWork != nil {
		if client, err := iamWork(); err == nil {
			in.IAM = client
		} else {
			in.IAMErr = err
		}
	}
	if netWork != nil {
		if client, err := netWork(); err == nil {
			in.Network = client
		} else {
			in.NetworkErr = err
		}
	}
	return in
}

// Input carries everything one discovery round needs: the IAM client (may be
// nil when ADC is unavailable), the network client (may be nil) and the
// platform API cluster view.
type Input struct {
	IAM        Client
	IAMErr     error
	Network    NetworkClient
	NetworkErr error
	Clusters   []*gcpv1.Cluster
}

// Discover lists the installations attributable to this project: the clusters
// known to the platform API and every GCP artifact carrying the installation
// naming scheme or stamp (component service accounts, WIF pools, project
// custom roles, networks, subnets, routers). Every probe is read-only;
// failures degrade to whatever signals remain. Implemented as the union of
// DiscoverIAM and DiscoverNetwork.
func Discover(ctx context.Context, in Input) DiscoveryResult {
	return discover(ctx, in, true, true)
}

// DiscoverIAM lists the installations attributable to the project from the
// platform API clusters and the IAM-side GCP artifacts (component service
// accounts, WIF pools, project custom roles). Network artifacts are not
// probed.
func DiscoverIAM(ctx context.Context, in Input) DiscoveryResult {
	return discover(ctx, in, true, false)
}

// DiscoverNetwork lists the installations attributable to the project from
// the platform API clusters and the network-side GCP artifacts (networks,
// subnets and routers across all regions via aggregated lists). IAM
// artifacts are not probed.
func DiscoverNetwork(ctx context.Context, in Input) DiscoveryResult {
	return discover(ctx, in, false, true)
}

func discover(ctx context.Context, in Input, iamProbe, netProbe bool) DiscoveryResult {
	sources := map[string][]string{}
	regionSet := map[string]string{}
	var problems []string
	resources := map[string][]DiscoveredResource{}
	add := func(id, source string) {
		if !ValidInfraID(id) || containsString(sources[id], source) {
			return
		}
		sources[id] = append(sources[id], source)
	}
	setRegion := func(id, region string) {
		if region == "" {
			return
		}
		if _, ok := regionSet[id]; !ok {
			regionSet[id] = region
		}
	}
	addResource := func(kind, infraID, region, name string, item interface{}) {
		if !ValidInfraID(infraID) {
			return
		}
		resources[infraID] = append(resources[infraID], DiscoveredResource{Kind: kind, Region: region, Name: name, Item: item})
	}
	for _, c := range in.Clusters {
		add(c.Spec.InfraID, "cluster:"+c.Name)
		region := ""
		if gcp := c.Spec.Platform.GCP; gcp != nil {
			region = gcp.Region
			setRegion(c.Spec.InfraID, gcp.Region)
		}
		addResource("cluster", c.Spec.InfraID, region, c.Name, c)
	}
	if netProbe && in.Network != nil {
		if networks, err := in.Network.ListNetworks(ctx); err != nil {
			problems = append(problems, fmt.Sprintf("listing networks: %v", err))
		} else {
			for _, network := range networks {
				if id, ok := strings.CutSuffix(network.Name, "-network"); ok && ValidInfraID(id) {
					add(id, "network:networks")
					addResource("network", id, "", network.Name, network)
				}
			}
		}
		if subnets, err := in.Network.AggregatedSubnets(ctx); err != nil {
			problems = append(problems, fmt.Sprintf("listing aggregated subnets: %v", err))
		} else {
			for region, list := range subnets {
				for _, subnet := range list {
					if id, ok := strings.CutSuffix(subnet.Name, "-subnet"); ok && ValidInfraID(id) {
						add(id, "network:subnets")
						setRegion(id, region)
						addResource("subnet", id, region, subnet.Name, subnet)
					}
				}
			}
		}
		if routers, err := in.Network.AggregatedRouters(ctx); err != nil {
			problems = append(problems, fmt.Sprintf("listing aggregated routers: %v", err))
		} else {
			for region, list := range routers {
				for _, router := range list {
					if id, ok := strings.CutSuffix(router.Name, "-router"); ok && ValidInfraID(id) {
						add(id, "network:routers")
						setRegion(id, region)
						addResource("router", id, region, router.Name, router)
					}
				}
			}
		}
	} else if netProbe && in.NetworkErr != nil {
		problems = append(problems, fmt.Sprintf("network discovery unavailable: %v", in.NetworkErr))
	}

	// in.IAM == nil means the caller has no IAM client (e.g. ADC unavailable):
	// only the cluster and network signals are available, and the failure is reported.
	if iamProbe && in.IAM == nil {
		if in.IAMErr != nil {
			problems = append(problems, fmt.Sprintf("GCP IAM discovery unavailable: %v", in.IAMErr))
		} else {
			problems = append(problems, "GCP IAM discovery unavailable")
		}
	} else if iamProbe {
		cloud := in.IAM
		if accounts, err := cloud.ListServiceAccounts(ctx); err != nil {
			problems = append(problems, fmt.Sprintf("listing service accounts: %v", err))
		} else {
			for _, sa := range accounts {
				for _, id := range Stamp(sa.DisplayName, sa.Description) {
					add(id, "iam:service-accounts")
					addResource("service-account", id, "", sa.Email, sa)
				}
			}
		}
		if pools, err := cloud.ListWorkloadIdentityPools(ctx); err != nil {
			problems = append(problems, fmt.Sprintf("listing WIF pools: %v", err))
		} else {
			for _, pool := range pools {
				if pool.State == "DELETED" {
					continue
				}
				for _, id := range Stamp(pool.DisplayName, pool.Description) {
					add(id, "iam:pools")
					addResource("pool", id, "", pool.Name, pool)
				}
			}
		}
		if roles, err := cloud.ListProjectRoles(ctx); err != nil {
			problems = append(problems, fmt.Sprintf("listing custom roles: %v", err))
		} else {
			for _, role := range roles {
				if role.Deleted {
					continue
				}
				for _, id := range Stamp(role.Title, role.Description) {
					add(id, "iam:custom-roles")
					addResource("custom-role", id, "", role.Name, role)
				}
			}
		}
	}

	out := make([]Installation, 0, len(sources))
	for id, srcs := range sources {
		sort.Strings(srcs)
		res := resources[id]
		if res == nil {
			res = []DiscoveredResource{}
		}
		sort.Slice(res, func(i, j int) bool {
			if res[i].Kind != res[j].Kind {
				return res[i].Kind < res[j].Kind
			}
			return res[i].Name < res[j].Name
		})
		out = append(out, Installation{ID: id, Region: regionSet[id], Sources: srcs, Resources: res})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return DiscoveryResult{Installations: out, Problems: problems}
}

// Stamp extracts the infra ID from the stamp the installation renderer writes
// on every artifact, across the three stamp shapes in use:
//
//   - service accounts / roles: "HCP <infra-id> <component>"
//   - descriptions:             "OpenShift Hosted Control Plane installation <infra-id> component …"
//   - WIF pools and providers:  "Workload Identity Pool for HyperShift cluster <infra-id>"
func Stamp(title, description string) []string {
	var out []string
	for _, candidate := range []string{title, description} {
		candidate = strings.TrimSpace(candidate)
		var rest string
		switch {
		case strings.HasPrefix(candidate, "HCP "):
			rest = strings.TrimPrefix(candidate, "HCP ")
		case strings.Contains(candidate, " installation "):
			rest = candidate[strings.Index(candidate, " installation ")+len(" installation "):]
		case strings.HasPrefix(candidate, "Workload Identity Pool for HyperShift cluster "):
			rest = strings.TrimPrefix(candidate, "Workload Identity Pool for HyperShift cluster ")
		case strings.HasPrefix(candidate, "OIDC Provider for HyperShift cluster "):
			rest = strings.TrimPrefix(candidate, "OIDC Provider for HyperShift cluster ")
		default:
			continue
		}
		id, _, _ := strings.Cut(rest, " ")
		if id != "" && ValidInfraID(id) && !containsString(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// ValidInfraID enforces the platform API's infra-id shape.
func ValidInfraID(id string) bool {
	if id == "" || len(id) > 12 {
		return false
	}
	for i, r := range id {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
			if i == 0 {
				return false
			}
		case r == '-':
			if i == 0 || id[len(id)-1] == '-' {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func containsString(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}

// FilterByRegion keeps the installations attributed to region plus those with
// no region determinable (global network artifacts only), and drops the rest.
// Problems are preserved. The second return value is how many installations
// were hidden. With an empty region it is the identity.
func FilterByRegion(in DiscoveryResult, region string) (DiscoveryResult, int) {
	region = strings.TrimSpace(region)
	if region == "" {
		return in, 0
	}
	kept := make([]Installation, 0, len(in.Installations))
	hidden := 0
	for _, inst := range in.Installations {
		if inst.Region == "" || inst.Region == region {
			kept = append(kept, inst)
		} else {
			hidden++
		}
	}
	in.Installations = kept
	return in, hidden
}

// PrintInstallations writes the discovered installations as JSON or YAML —
// one list, each entry carrying the installation and the resources found for
// it. Text is not supported here; callers render the text table themselves.
func PrintInstallations(w io.Writer, format output.Format, installations []Installation) error {
	if format == output.FormatYAML {
		return output.PrintResourceYAML(w, installations)
	}
	return output.PrintJSON(w, installations)
}
