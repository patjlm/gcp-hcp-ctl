package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/platformapi"

	gcpnetwork "github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/networking"

	tea "charm.land/bubbletea/v2"

	gcpv1 "github.com/openshift-online/gecko/platform-api/api/public/v1"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/discovery"
	installationspkg "github.com/openshift-online/gcp-hcp-ctl/pkg/infra/installations"
)

// sectionErr keys one failing backend section; the tree still renders and the
// failing pane explains itself.
type sectionErr map[string]error

// refreshMsg carries one full reload round.
type refreshMsg struct {
	gen               int
	clusters          []*gcpv1.Cluster
	nodePools         []*gcpv1.NodePool
	roles             []*gcpv1.Role
	bindings          []*gcpv1.RoleBinding
	platformRoles     []*gcpv1.PlatformRole
	installations     []installation
	regions           []string
	regionsErr        error
	discoveryProblems []string
	errs              sectionErr
}

// targetedClusterMsg carries a single-cluster refresh (used by auto-refresh);
// unrelated sections (roles, installations, …) are left untouched.
type targetedClusterMsg struct {
	gen       int
	name      string            // cluster targeted
	cluster   *gcpv1.Cluster    // fresh object, or nil on failure
	nodePools []*gcpv1.NodePool // this cluster's pools; nil when list failed or not applicable
	err       error             // non-nil on any failure; partial results are still applied
}

// targetedNodePoolMsg carries a single-nodepool refresh.
type targetedNodePoolMsg struct {
	gen  int
	name string
	pool *gcpv1.NodePool
	err  error
}

// actionMsg reports the outcome of a mutation; triggers a refresh on success.
type actionMsg struct {
	action string
	detail string
	err    error
}

type networkStateMsg struct {
	kind   string // network | subnet | router | verify
	id     string
	detail string
	err    error
}

const loadTimeout = 45 * time.Second

// targetedClusterCmd refreshes just one cluster and the nodepools that belong
// to it. Pool deletions/creations under the target cluster are detected via
// one List of the namespace; all other clusters' pools are discarded client-side.
func targetedClusterCmd(rt *runtime, clusterName string, gen int) tea.Cmd {
	return func() tea.Msg {
		msg := targetedClusterMsg{gen: gen, name: clusterName}
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		if rt.api == nil {
			buildAPIClient(ctx, rt)
		}
		if rt.api == nil {
			msg.err = rt.apiErr
			return msg
		}
		cluster, err := rt.api.Clusters().Get(ctx, rt.api.Namespace(), clusterName)
		if err != nil {
			msg.err = err
			return msg
		}
		msg.cluster = cluster
		pools, err := rt.api.NodePools().List(ctx, rt.api.Namespace())
		if err != nil {
			msg.err = fmt.Errorf("list nodepools: %w", err)
			return msg
		}
		mine := []*gcpv1.NodePool{}
		for i := range pools.Items {
			if pools.Items[i].Spec.ClusterID != clusterName {
				continue
			}
			p := pools.Items[i]
			mine = append(mine, &p)
		}
		sort.Slice(mine, func(i, j int) bool { return mine[i].Name < mine[j].Name })
		msg.nodePools = mine
		return msg
	}
}

// targetedNodePoolCmd refreshes just one nodepool.
func targetedNodePoolCmd(rt *runtime, poolName string, gen int) tea.Cmd {
	return func() tea.Msg {
		msg := targetedNodePoolMsg{gen: gen, name: poolName}
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		if rt.api == nil {
			buildAPIClient(ctx, rt)
		}
		if rt.api == nil {
			msg.err = rt.apiErr
			return msg
		}
		pool, err := rt.api.NodePools().Get(ctx, rt.api.Namespace(), poolName)
		if err != nil {
			msg.err = err
			return msg
		}
		msg.pool = pool
		return msg
	}
}

// refreshCmd loads everything the sidebar needs, tolerating per-section failures.
// loadClustersSection fills the regional platform API section: clusters,
// nodepools and the PlatformRole catalog. Clusters and nodepools need the
// regional platform API authorization the catalog does not; a denied
// cluster list still yields the catalog.
func loadClustersSection(ctx context.Context, rt *runtime) (clusters []*gcpv1.Cluster, nodePools []*gcpv1.NodePool, platformRoles []*gcpv1.PlatformRole, errs sectionErr) {
	errs = sectionErr{}
	if rt.api == nil {
		errs["api"] = rt.apiErr
		errs["platformroles"] = rt.apiErr
		return nil, nil, nil, errs
	}
	if clusterList, err := rt.api.Clusters().List(ctx, rt.api.Namespace()); err != nil {
		errs["api"] = err
	} else {
		clusters = clusterPtrs(clusterList.Items)
		sort.Slice(clusters, func(i, j int) bool { return clusters[i].Name < clusters[j].Name })
		if pools, err := rt.api.NodePools().List(ctx, rt.api.Namespace()); err != nil {
			errs["nodepools"] = err
		} else {
			nodePools = nodePoolPtrs(pools.Items)
		}
	}
	if pr, err := rt.api.PlatformRoles().List(ctx); err != nil {
		errs["platformroles"] = err
	} else {
		platformRoles = platformRolePtrs(pr.Items)
		sort.Slice(platformRoles, func(i, j int) bool { return platformRoles[i].Name < platformRoles[j].Name })
	}
	return clusters, nodePools, platformRoles, errs
}

// loadRBACSection fills the authorization section: custom Roles and
// RoleBindings, via the global authorization endpoint.
func loadRBACSection(ctx context.Context, rt *runtime) (roles []*gcpv1.Role, bindings []*gcpv1.RoleBinding, errs sectionErr) {
	errs = sectionErr{}
	authAPI := rt.authClient()
	if authAPI == nil {
		errs["roles"] = rt.authAPIErr
		errs["bindings"] = rt.authAPIErr
		return nil, nil, errs
	}
	if r, err := authAPI.Roles().List(ctx, authAPI.Namespace()); err != nil {
		errs["roles"] = err
	} else {
		roles = rolePtrs(r.Items)
		sort.Slice(roles, func(i, j int) bool { return roles[i].Name < roles[j].Name })
	}
	if b, err := authAPI.RoleBindings().List(ctx, authAPI.Namespace()); err != nil {
		errs["bindings"] = err
	} else {
		bindings = bindingPtrs(b.Items)
		sort.Slice(bindings, func(i, j int) bool { return bindings[i].Name < bindings[j].Name })
	}
	return roles, bindings, errs
}

// discoverInstallations probes the project for installation artifacts
// (guest IAM stamps, WIF pools, custom roles, networks, subnets, routers)
// and for clusters known to the platform API. All probing is regionless:
// subnets and routers are discovered via aggregated lists, and the region
// is read from the artifacts that carry it.
func discoverInstallations(ctx context.Context, rt *runtime, clusters []*gcpv1.Cluster) ([]installation, []string) {
	result := installationspkg.Discover(ctx, installationspkg.NewProbeInput(
		func() (installationspkg.Client, error) { return rt.gcpClient(ctx) },
		func() (installationspkg.NetworkClient, error) {
			return gcpnetwork.NewProjectClient(ctx, rt.project)
		},
		clusters,
	))
	return result.Installations, result.Problems
}

// mergeSectionErrs replaces the errs keys a section owns with the fresh
// values; keys not owned are kept.
func mergeSectionErrs(cur sectionErr, owned []string, fresh sectionErr) sectionErr {
	out := sectionErr{}
	for k, v := range cur {
		if !slices.Contains(owned, k) {
			out[k] = v
		}
	}
	for k, v := range fresh {
		out[k] = v
	}
	return out
}

func refreshCmd(rt *runtime, gen int) tea.Cmd {
	return func() tea.Msg {
		msg := refreshMsg{gen: gen, errs: sectionErr{}}
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()

		if rt.api == nil || rt.authAPI == nil {
			buildAPIClient(ctx, rt)
		}
		msg.regions, msg.regionsErr = fetchRegions(ctx, rt)

		clusters, nodePools, platformRoles, sections := loadClustersSection(ctx, rt)
		msg.clusters, msg.nodePools, msg.platformRoles = clusters, nodePools, platformRoles
		msg.errs = mergeSectionErrs(msg.errs, []string{"api", "nodepools", "platformroles"}, sections)

		roles, bindings, rbacErrs := loadRBACSection(ctx, rt)
		msg.roles, msg.bindings = roles, bindings
		msg.errs = mergeSectionErrs(msg.errs, []string{"roles", "bindings"}, rbacErrs)

		msg.installations, msg.discoveryProblems = discoverInstallations(ctx, rt, msg.clusters)
		return msg
	}
}

type refreshClustersMsg struct {
	gen           int
	clusters      []*gcpv1.Cluster
	nodePools     []*gcpv1.NodePool
	platformRoles []*gcpv1.PlatformRole
	errs          sectionErr
}
type refreshRBACMsg struct {
	gen           int
	roles         []*gcpv1.Role
	bindings      []*gcpv1.RoleBinding
	platformRoles []*gcpv1.PlatformRole
	errs          sectionErr
}
type refreshInstallationsMsg struct {
	gen           int
	installations []installation
	problems      []string
}

// refreshClustersCmd reloads just the regional platform API section for F.
func refreshClustersCmd(rt *runtime, gen int) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		if rt.api == nil {
			buildAPIClient(ctx, rt)
		}
		clusters, nodePools, platformRoles, errs := loadClustersSection(ctx, rt)
		return refreshClustersMsg{gen: gen, clusters: clusters, nodePools: nodePools, platformRoles: platformRoles, errs: errs}
	}
}

// refreshRBACCmd reloads the authorization section (Roles/RoleBindings) and
// the read-only PlatformRole catalog for F.
func refreshRBACCmd(rt *runtime, gen int) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		if rt.authAPI == nil {
			buildAPIClient(ctx, rt)
		}
		roles, bindings, errs := loadRBACSection(ctx, rt)
		msg := refreshRBACMsg{gen: gen, roles: roles, bindings: bindings, errs: errs}
		if rt.api == nil {
			msg.errs["platformroles"] = rt.apiErr
		} else if pr, err := rt.api.PlatformRoles().List(ctx); err != nil {
			msg.errs["platformroles"] = err
		} else {
			msg.platformRoles = platformRolePtrs(pr.Items)
			sort.Slice(msg.platformRoles, func(i, j int) bool { return msg.platformRoles[i].Name < msg.platformRoles[j].Name })
		}
		return msg
	}
}

// refreshInstallationsCmd re-runs installation discovery for F.
func refreshInstallationsCmd(rt *runtime, clusters []*gcpv1.Cluster, gen int) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
		defer cancel()
		installations, problems := discoverInstallations(ctx, rt, clusters)
		return refreshInstallationsMsg{gen: gen, installations: installations, problems: problems}
	}
}

// fetchRegions loads the discovery manifest's region names for the picker.
func fetchRegions(ctx context.Context, rt *runtime) ([]string, error) {
	env := strings.TrimSpace(rt.cfg.Environment)
	if env == "" {
		return nil, fmt.Errorf("no environment configured to locate the discovery manifest")
	}
	manifest, err := discovery.NewResolver().FetchManifest(ctx, env)
	if err != nil {
		return nil, err
	}
	regions := make([]string, 0, len(manifest.Regions))
	for name := range manifest.Regions {
		regions = append(regions, name)
	}
	sort.Strings(regions)
	return regions, nil
}

// isNotFoundError reports a 404 from the platform API (via platformapi.HTTPError).
func isNotFoundError(err error) bool {
	var httpErr *platformapi.HTTPError
	if errors.As(err, &httpErr) {
		return httpErr.StatusCode() == 404
	}
	return false
}

// removeClusterByName drops the named cluster; returns the untouched slice when absent.
func removeClusterByName(clusters []*gcpv1.Cluster, name string) []*gcpv1.Cluster {
	out := make([]*gcpv1.Cluster, 0, len(clusters))
	for _, c := range clusters {
		if c == nil || c.Name == name {
			continue
		}
		out = append(out, c)
	}
	return out
}

// removeClusterPools drops every nodepool belonging to the cluster.
func removeClusterPools(pools []*gcpv1.NodePool, clusterName string) []*gcpv1.NodePool {
	out := make([]*gcpv1.NodePool, 0, len(pools))
	for _, p := range pools {
		if p == nil || p.Spec.ClusterID == clusterName {
			continue
		}
		out = append(out, p)
	}
	return out
}

// removeNodePoolByName drops the named nodepool.
func removeNodePoolByName(pools []*gcpv1.NodePool, name string) []*gcpv1.NodePool {
	out := make([]*gcpv1.NodePool, 0, len(pools))
	for _, p := range pools {
		if p == nil || p.Name == name {
			continue
		}
		out = append(out, p)
	}
	return out
}

// replaceClusterByName splices a freshly fetched cluster into the slice.
// The cluster cannot be new (targeted refresh of an existing view); append
// covers deletions of other rows handled elsewhere by the full refresh.
func replaceClusterByName(clusters []*gcpv1.Cluster, fresh *gcpv1.Cluster) []*gcpv1.Cluster {
	for i, c := range clusters {
		if c.Name == fresh.Name {
			clusters[i] = fresh
			return clusters
		}
	}
	return append(clusters, fresh)
}

// replaceClusterPools drops the target cluster's existing pools and inserts
// the fresh set, leaving other clusters' pools untouched.
func replaceClusterPools(pools []*gcpv1.NodePool, clusterName string, fresh []*gcpv1.NodePool) []*gcpv1.NodePool {
	kept := make([]*gcpv1.NodePool, 0, len(pools)+len(fresh))
	for _, p := range pools {
		if p.Spec.ClusterID == clusterName {
			continue
		}
		kept = append(kept, p)
	}
	return append(kept, fresh...)
}

// replaceNodePoolByName splices a freshly fetched nodepool into the slice.
func replaceNodePoolByName(pools []*gcpv1.NodePool, fresh *gcpv1.NodePool) []*gcpv1.NodePool {
	for i, p := range pools {
		if p.Name == fresh.Name {
			pools[i] = fresh
			return pools
		}
	}
	return append(pools, fresh)
}

// groupNodePools groups pools by their owning cluster name.
func groupNodePools(pools []*gcpv1.NodePool) map[string][]*gcpv1.NodePool {
	byCluster := map[string][]*gcpv1.NodePool{}
	for _, np := range pools {
		byCluster[np.Spec.ClusterID] = append(byCluster[np.Spec.ClusterID], np)
	}
	for k := range byCluster {
		list := byCluster[k]
		sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
		byCluster[k] = list
	}
	return byCluster
}

func clusterPtrs(in []gcpv1.Cluster) []*gcpv1.Cluster {
	out := make([]*gcpv1.Cluster, len(in))
	for i := range in {
		out[i] = &in[i]
	}
	return out
}

func nodePoolPtrs(in []gcpv1.NodePool) []*gcpv1.NodePool {
	out := make([]*gcpv1.NodePool, len(in))
	for i := range in {
		out[i] = &in[i]
	}
	return out
}

func rolePtrs(in []gcpv1.Role) []*gcpv1.Role {
	out := make([]*gcpv1.Role, len(in))
	for i := range in {
		out[i] = &in[i]
	}
	return out
}

func bindingPtrs(in []gcpv1.RoleBinding) []*gcpv1.RoleBinding {
	out := make([]*gcpv1.RoleBinding, len(in))
	for i := range in {
		out[i] = &in[i]
	}
	return out
}

func platformRolePtrs(in []gcpv1.PlatformRole) []*gcpv1.PlatformRole {
	out := make([]*gcpv1.PlatformRole, len(in))
	for i := range in {
		out[i] = &in[i]
	}
	return out
}
