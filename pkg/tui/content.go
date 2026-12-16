package tui

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	computev1 "google.golang.org/api/compute/v1"

	"sigs.k8s.io/yaml"

	"charm.land/lipgloss/v2"

	"github.com/charmbracelet/x/ansi"

	iamv1 "google.golang.org/api/iam/v1"

	gcpv1 "github.com/openshift-online/gecko/platform-api/api/public/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/cluster"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/discovery"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/nodepool"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/output"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/rolebinding"
)

// renderContent produces the detail panel text for the selected node.
func renderContent(m model, n *treeNode) string {
	if n == nil {
		return "Select an entry in the sidebar.\n"
	}
	switch n.kind {
	case kindOverview:
		return renderOverview(m)
	case kindClustersGroup:
		return renderClustersList(m)
	case kindCluster:
		switch m.detailView {
		case "yaml", "json":
			return renderObjectView(m, n.cluster, "Cluster "+n.cluster.Name)
		default:
			return renderClusterDetail(m, n.cluster, m.nodePools)
		}
	case kindNodePool:
		switch m.detailView {
		case "yaml", "json":
			return renderObjectView(m, n.nodePool, "NodePool "+n.nodePool.Name)
		default:
			return renderNodePoolDetail(m, n.nodePool)
		}
	case kindPermissionsGroup:
		return section("Permissions", "Identity and access for the platform API: namespace-scoped custom Roles,\nnamed user-email RoleBindings, and the read-only PlatformRole catalog.")
	case kindInfra:
		return renderInfraSummary(m)
	case kindPlatformGroup:
		return section("Permissions · namespace", "Custom Roles and RoleBindings for the namespace (project), plus the read-only PlatformRole catalog.\nActions: c create, e update, d delete (roles/bindings); the platform catalog is read-only.")
	case kindRolesGroup:
		return renderRolesList(m)
	case kindRole:
		return renderRoleDetail(n.role)
	case kindRoleBindingsGroup:
		return renderBindingsList(m)
	case kindRoleBinding:
		return renderBindingDetail(n.binding)
	case kindPlatformRolesGroup:
		return renderPlatformRolesList(m)
	case kindPlatformRole:
		return renderPlatformRoleDetail(n.pRole)
	case kindInstallation:
		return renderInstallationDetail(m, n.inst)
	}
	return ""
}

// hyperlink renders s as an OSC 8 terminal hyperlink, underlined only when
// underline is set (the link is currently under the mouse). The TUI handles
// clicks itself (see links.go); OSC 8 still helps terminals with no mouse
// capture, where hover-driven underline is unavailable.
func hyperlink(s, url string, underline bool) string {
	text := s
	if underline {
		text = underlineStyle.Render(s)
	}
	return ansi.SetHyperlink(url) + text + ansi.ResetHyperlink()
}

// serviceAdminBindingPresent reports whether the project already has a
// service-admin RoleBinding (the onboarding completion signal).
func serviceAdminBindingPresent(bindings []*gcpv1.RoleBinding) bool {
	for _, b := range bindings {
		if b.Spec.RoleRef.Kind == "PlatformRole" && b.Spec.RoleRef.Name == "service-admin" {
			return true
		}
	}
	return false
}

// isPermissionDenied reports whether err is a permission-denied error,
// using the platform API's normalized display label.
func isPermissionDenied(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "permission denied") || strings.Contains(s, "forbidden")
}

// onboardingBlock renders the signup call-to-action for projects that have no
// service-admin RoleBinding. Shown when the bindings list loaded without one,
// or when it could not be listed because the caller has no permissions at all —
// the signature of an un-onboarded project. Hidden on inconclusive failures
// (network, 5xx) and when a service-admin binding is present.
func onboardingBlock(m model) string {
	if serviceAdminBindingPresent(m.bindings) {
		return ""
	}
	if err, failed := m.errs["bindings"]; failed && err != nil {
		// Cannot list bindings. Only an access refusal is a reliable signal
		// of "not onboarded"; anything else is inconclusive.
		if !isPermissionDenied(err) {
			return ""
		}
	} else if m.rt.authClient() == nil {
		// The authorization API was never usable (discovery/auth failure); can't tell.
		return ""
	} else if err, failed := m.errs["api"]; failed && err != nil && !isPermissionDenied(err) {
		// Cluster API outage/misconfig, not an access refusal; can't tell.
		return ""
	}
	url, err := discovery.SignupURL(m.cfg.Environment)
	if err != nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(section("Onboarding", ""))
	b.WriteString("  This project has no service-admin RoleBinding — it is not onboarded.\n")
	b.WriteString("  Request access to the HCP signup page (click to open, ctrl+click to copy):\n")
	b.WriteString("    " + hyperlink(url, url, m.hoverLink == url) + "\n")
	return b.String()
}

func renderOverview(m model) string {
	firstErr := func(cands ...error) string {
		for _, e := range cands {
			if e != nil {
				return e.Error()
			}
		}
		return "unknown error"
	}
	apiState := statusOKText("platform API: ok")
	clusterOK := m.rt.api != nil && m.errs["api"] == nil && m.errs["nodepools"] == nil && m.errs["platformroles"] == nil
	authOK := m.rt.authAPI != nil && m.errs["roles"] == nil && m.errs["bindings"] == nil
	switch {
	case clusterOK && authOK:
		// both up: keep the plain 'ok' line
	case clusterOK:
		apiState = statusOKText("cluster API: ok") + " · " + errorInline.Render("authorization API: "+firstErr(m.rt.authAPIErr, m.errs["roles"], m.errs["bindings"]))
	case authOK:
		apiState = statusOKText("authorization API: ok") + " · " + errorInline.Render("cluster API: "+firstErr(m.rt.apiErr, m.errs["api"], m.errs["nodepools"]))
	default:
		apiState = errorInline.Render(fmt.Sprintf("platform APIs unavailable (cluster: %s; authorization: %s)", firstErr(m.rt.apiErr, m.errs["api"], m.errs["nodepools"], m.errs["platformroles"]), firstErr(m.rt.authAPIErr, m.errs["bindings"], m.errs["roles"])))
	}
	var b strings.Builder
	b.WriteString(section("Overview — context", ""))
	fmt.Fprintf(&b, "Project:       %s   %s\n", valueOr(m.cfg.Project, "<unset>"), muted.Render("(p to edit)"))
	fmt.Fprintf(&b, "Region:        %s   %s\n", valueOr(m.cfg.Region, "<unset>"), muted.Render("(r to select from the manifest)"))
	fmt.Fprintf(&b, "Environment:   %s\n", valueOr(m.cfg.Environment, "default discovery"))
	fmt.Fprintf(&b, "Platform API:  %s\n", apiState)
	fmt.Fprintf(&b, "Clusters:      %d\n", len(m.clusters))
	fmt.Fprintf(&b, "NodePools:     %d\n", len(m.nodePools))
	fmt.Fprintf(&b, "Installations: %d discovered (clusters, SAs, WIF pools, custom roles)\n", len(m.installations))
	fmt.Fprintf(&b, "Caller:        osd (interactive; no --output)\n")
	if block := onboardingBlock(m); block != "" {
		b.WriteString("\n" + block)
	}
	b.WriteString("\n")
	b.WriteString(preflightSection(m))
	b.WriteString("\n")
	b.WriteString(section("Sections", ""))
	b.WriteString("Clusters    — browse, upgrade, upgrade policy, delete; create nodepools\n")
	b.WriteString("Permissions — platform API Roles / RoleBindings / PlatformRoles (catalog)\n")
	b.WriteString("Infra       — guest IAM (WIF) and network, per installation\n")
	return b.String()
}

func statusOKText(s string) string { return readyStyle.Render(s) }

func renderClustersList(m model) string {
	var b strings.Builder
	b.WriteString(section("Clusters", ""))
	if err, ok := m.errs["api"]; ok && err != nil {
		return b.String() + errorInline.Render(fmt.Sprintf("cannot list clusters: %v\n", err))
	}
	if len(m.clusters) == 0 {
		return b.String() + "No clusters found.\n"
	}
	rows := [][]string{}
	for _, c := range m.clusters {
		region := ""
		access := ""
		if c.Spec.Platform.GCP != nil {
			region = c.Spec.Platform.GCP.Region
			access = c.Spec.Platform.GCP.EndpointAccess
		}
		rows = append(rows, []string{c.Name, c.Spec.InfraID, region, cluster.ReleaseVersion(c), targetOrDash(cluster.TargetVersion(c)), access, cluster.Status(c), ageOf(c.CreationTimestamp)})
	}
	b.WriteString(table([]string{"NAME", "INFRA ID", "REGION", "VERSION", "TARGET", "ACCESS", "STATUS", "AGE"}, rows, m.contentWidth()-6))
	b.WriteString("\nSelect a cluster in the sidebar for details and actions.\n")
	return b.String()
}

// renderObjectView renders the cluster or nodepool object as YAML or JSON.
// Display lines are soft-wrapped to the panel width; 'y' copies the raw,
// unwrapped document.
func renderObjectView(m model, obj interface{}, title string) string {
	raw, err := marshalObject(m.detailView, obj)
	var b strings.Builder
	b.WriteString(section(title+" — "+m.detailView, ""))
	if err != nil {
		b.WriteString(errorInline.Render(fmt.Sprintf("cannot serialize object: %v\n", err)))
		return b.String()
	}
	width := max(20, m.contentWidth()-4)
	fmt.Fprintf(&b, "%s\n", wrapLongLines(raw, width))
	b.WriteString(muted.Render("v cycle view (text · yaml · json) · y copies the raw, unwrapped document\n"))
	return b.String()
}

// rawObjectView returns the unwrapped YAML/JSON document for the copy buffer.
func rawObjectView(m model, obj interface{}) (string, error) {
	return marshalObject(m.detailView, obj)
}

func marshalObject(kind string, obj interface{}) (string, error) {
	if kind == "json" {
		data, err := json.MarshalIndent(obj, "", "  ")
		if err != nil {
			return "", err
		}
		return string(data), nil
	}
	data, err := yaml.Marshal(obj)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// wrapLongLines soft-wraps lines longer than width, indenting continuations
// past the original line's indent. Display only; the raw document is what
// 'y' copies.
func wrapLongLines(s string, width int) string {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		for lipgloss.Width(line) > width {
			indent := len(line) - len(strings.TrimLeft(line, " "))
			contIndent := indent + 2
			if contIndent >= width-4 {
				contIndent = width / 2
			}
			// Cut at a cell boundary that fits, preferring a space.
			byteIdx, _ := splitWidth(line, width)
			cut := strings.LastIndex(line[:byteIdx], " ")
			if cut <= indent {
				cut = byteIdx
			}
			out = append(out, line[:cut])
			line = strings.Repeat(" ", contIndent) + strings.TrimLeft(line[cut:], " ")
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// splitWidth returns the byte index of the cell boundary at or before width
// cells into s, and the cell width consumed. Never splits inside a rune.
func splitWidth(s string, width int) (int, int) {
	cells := 0
	for i, r := range s {
		w := lipgloss.Width(string(r))
		if cells+w > width {
			return i, cells
		}
		cells += w
	}
	return len(s), cells
}

func renderClusterDetail(m model, c *gcpv1.Cluster, pools []*gcpv1.NodePool) string {
	var b strings.Builder
	b.WriteString(section("Cluster "+c.Name, ""))
	b.WriteString(fieldRows([][2]string{
		{"Namespace", c.Namespace},
		{"UID", string(c.UID)},
		{"Created", c.CreationTimestamp.UTC().Format(time.RFC3339)},
		{"Deletion", deletionTime(c.DeletionTimestamp)},
		{"Infra ID", c.Spec.InfraID},
		{"Status", cluster.StatusDetail(c)},
		{"Release", fmt.Sprintf("%s / %s", emptyDash(c.Spec.Release.ChannelGroup), emptyDash(c.Spec.Release.Version))},
		{"Observed version", observedVersion(c)},
		{"Target version", targetOrNone(cluster.TargetVersion(c))},
	}))
	b.WriteString(section("Platform (GCP)", ""))
	if gcp := c.Spec.Platform.GCP; gcp != nil {
		b.WriteString(fieldRows([][2]string{
			{"Project", gcp.ProjectID},
			{"Region", gcp.Region},
			{"Network", gcp.Network},
			{"Subnet", gcp.Subnet},
			{"Endpoint access", gcp.EndpointAccess},
		}))
		if len(gcp.ResourceLabels) > 0 {
			b.WriteString(kvList("Resource labels", resourceLabelPairs(gcp.ResourceLabels)))
		}
		if gcp.IAM != nil {
			fmt.Fprintf(&b, "  Worker SA:     %s\n", emptyDash(gcp.IAM.WorkerServiceAccount))
			names := []string{}
			for _, ref := range gcp.IAM.TemplateApplications {
				names = append(names, ref.Name)
			}
			fmt.Fprintf(&b, "  IAM contracts: %s\n", emptyDash(strings.Join(names, ", ")))
		}
		if w := gcp.WorkloadIdentity; w.PoolID != "" {
			fmt.Fprintf(&b, "  WIF pool:      %s (provider %s, project number %s)\n", w.PoolID, w.ProviderID, w.ProjectNumber)
		}
	} else {
		b.WriteString("  <no GCP platform spec>\n")
	}
	b.WriteString(section("Networking", ""))
	net := c.Spec.Networking
	b.WriteString(fieldRows([][2]string{{"Network type", net.NetworkType}}))
	for _, n := range net.ClusterNetwork {
		fmt.Fprintf(&b, "  Cluster network: %s/%d\n", n.CIDR, n.HostPrefix)
	}
	for _, n := range net.MachineNetwork {
		fmt.Fprintf(&b, "  Machine network: %s\n", n.CIDR)
	}
	for _, s := range net.ServiceNetwork {
		fmt.Fprintf(&b, "  Service network: %s\n", s)
	}
	if c.Spec.DNS != nil && c.Spec.DNS.BaseDomain != "" {
		fmt.Fprintf(&b, "  DNS base domain: %s\n", c.Spec.DNS.BaseDomain)
	}
	b.WriteString(section("Maintenance (upgrade policy)", ""))
	renderMaintenance(&b, c.Spec.Maintenance)

	count := 0
	for _, p := range pools {
		if p.Spec.ClusterID == c.Name {
			count++
		}
	}
	fmt.Fprintf(&b, "\n%s\n", section(fmt.Sprintf("NodePools (%d)", count), ""))
	if count > 0 {
		for _, p := range pools {
			if p.Spec.ClusterID != c.Name {
				continue
			}
			fmt.Fprintf(&b, "  %-20s x%s  %s  %s\n", p.Name, nodepool.NodeCount(p), nodepool.ObservedVersion(p), nodepool.Status(p))
		}
	} else {
		b.WriteString("  none\n")
	}
	b.WriteString(section("Conditions", ""))
	b.WriteString(renderConditions(c.Status.Conditions, m.contentWidth()-6))
	return b.String()
}

func renderMaintenance(b *strings.Builder, m *gcpv1.ClusterMaintenanceSpec) {
	if m == nil || m.Window == nil {
		b.WriteString("  <no maintenance window set>\n")
	} else {
		w := m.Window
		days := strings.Join(w.Recurrence.DaysOfWeek, ",")
		fmt.Fprintf(b, "  Weekly window: every %s, starting %s, for %ds\n", emptyDash(days), w.StartTime.UTC().Format("2006-01-02T15:04:05Z07:00"), w.DurationSeconds)
	}
	exclusions := 0
	if m != nil && m.Exclusions != nil {
		exclusions = len(*m.Exclusions)
	}
	if exclusions == 0 {
		b.WriteString("  Exclusions:    none\n")
	} else {
		for _, e := range *m.Exclusions {
			fmt.Fprintf(b, "  Exclusion:     %s  %s → %s\n", e.Name, e.StartTime.UTC().Format("2006-01-02T15:04:05Z07:00"), e.EndTime.UTC().Format("2006-01-02T15:04:05Z07:00"))
		}
	}
}

func renderNodePoolDetail(m model, np *gcpv1.NodePool) string {
	var b strings.Builder
	b.WriteString(section("NodePool "+np.Name, ""))
	b.WriteString(fieldRows([][2]string{
		{"Namespace", np.Namespace},
		{"Created", np.CreationTimestamp.UTC().Format(time.RFC3339)},
		{"Cluster", np.Spec.ClusterID},
		{"Status", nodepool.StatusDetail(np)},
		{"Replicas", nodepool.NodeCount(np)},
		{"Observed version", nodepool.ObservedVersion(np)},
		{"Target version", targetOrNone(nodepool.TargetVersion(np))},
	}))
	b.WriteString(section("Spec", ""))
	if np.Spec.Autoscaling != nil {
		fmt.Fprintf(&b, "  Autoscaling:     min %d / max %d\n", np.Spec.Autoscaling.Min, np.Spec.Autoscaling.Max)
	}
	if gcp := np.Spec.Platform.GCP; gcp != nil {
		b.WriteString(fieldRows([][2]string{
			{"Zone", gcp.Zone},
			{"Machine type", gcp.MachineType},
			{"Disk", fmt.Sprintf("%dGB %s", gcp.DiskSizeGB, emptyDash(gcp.DiskType))},
			{"Provisioning", gcp.ProvisioningModel},
			{"On host maint.", gcp.OnHostMaintenance},
			{"Subnet", gcp.Subnet},
		}))
		if len(gcp.NetworkTags) > 0 {
			fmt.Fprintf(&b, "  Network tags:    %s\n", strings.Join(gcp.NetworkTags, ", "))
		}
		if len(gcp.ResourceLabels) > 0 {
			b.WriteString(kvList("Resource labels", resourceLabelPairs(gcp.ResourceLabels)))
		}
	}
	if len(np.Spec.NodeLabels) > 0 {
		b.WriteString(kvMap("Node labels", np.Spec.NodeLabels))
	}
	if len(np.Spec.Taints) > 0 {
		for _, t := range np.Spec.Taints {
			fmt.Fprintf(&b, "  Taint:           %s=%s:%s\n", t.Key, t.Value, t.Effect)
		}
	}
	fmt.Fprintf(&b, "  Release:         %s / %s\n", emptyDash(np.Spec.Release.ChannelGroup), emptyDash(np.Spec.Release.Version))
	if np.Spec.Release.UpgradeStartTime != nil {
		fmt.Fprintf(&b, "  Upgrade at:      %s\n", np.Spec.Release.UpgradeStartTime.UTC().Format("2006-01-02T15:04:05Z07:00"))
	}
	b.WriteString(section("Conditions", ""))
	b.WriteString(renderConditions(np.Status.Conditions, m.contentWidth()-6))
	return b.String()
}

func renderRolesList(m model) string {
	var b strings.Builder
	b.WriteString(section("Custom Roles (platform API)", ""))
	if err, ok := m.errs["roles"]; ok && err != nil {
		return b.String() + errorInline.Render(fmt.Sprintf("cannot list roles: %v\n", err))
	}
	if len(m.roles) == 0 {
		return b.String() + "No custom roles.\n"
	}
	rows := [][]string{}
	for _, r := range m.roles {
		rows = append(rows, []string{r.Name, fmt.Sprintf("%d", len(r.Spec.Permissions)), ageOf(r.CreationTimestamp)})
	}
	b.WriteString(table([]string{"NAME", "PERMS", "AGE"}, rows, m.contentWidth()-6))
	b.WriteString("\nSelect a role for details.\n")
	return b.String()
}

func renderRoleDetail(r *gcpv1.Role) string {
	var b strings.Builder
	b.WriteString(section("Role "+r.Name, ""))
	b.WriteString(fieldRows([][2]string{{"Namespace", r.Namespace}, {"Created", r.CreationTimestamp.UTC().Format(time.RFC3339)}}))
	b.WriteString(section(fmt.Sprintf("Permissions (%d)", len(r.Spec.Permissions)), ""))
	for _, p := range r.Spec.Permissions {
		fmt.Fprintf(&b, "  %s\n", p)
	}
	return b.String()
}

func renderBindingsList(m model) string {
	var b strings.Builder
	b.WriteString(section("RoleBindings (platform API)", ""))
	if err, ok := m.errs["bindings"]; ok && err != nil {
		return b.String() + errorInline.Render(fmt.Sprintf("cannot list bindings: %v\n", err))
	}
	if len(m.bindings) == 0 {
		if block := onboardingBlock(m); block != "" {
			return b.String() + "No role bindings.\n\n" + block
		}
		return b.String() + "No role bindings.\n"
	}
	rows := [][]string{}
	for _, bd := range m.bindings {
		rows = append(rows, []string{bd.Name, bd.Spec.Subject, bd.Spec.RoleRef.Kind + "/" + bd.Spec.RoleRef.Name, fmt.Sprintf("%d", len(bd.Spec.Conditions)), ageOf(bd.CreationTimestamp)})
	}
	b.WriteString(table([]string{"NAME", "SUBJECT", "ROLE REF", "COND", "AGE"}, rows, m.contentWidth()-6))
	b.WriteString("\nSelect a binding for details.\n")
	if block := onboardingBlock(m); block != "" {
		b.WriteString("\n" + block)
	}
	return b.String()
}

func renderBindingDetail(bd *gcpv1.RoleBinding) string {
	var b strings.Builder
	b.WriteString(section("RoleBinding "+bd.Name, ""))
	b.WriteString(fieldRows([][2]string{
		{"Namespace", bd.Namespace},
		{"Created", bd.CreationTimestamp.UTC().Format(time.RFC3339)},
		{"Subject", bd.Spec.Subject},
		{"Role ref", fmt.Sprintf("%s %s", bd.Spec.RoleRef.Kind, bd.Spec.RoleRef.Name)},
		{"API group", emptyDash(bd.Spec.RoleRef.APIGroup)},
	}))
	b.WriteString(section(fmt.Sprintf("Conditions (%d)", len(bd.Spec.Conditions)), ""))
	if len(bd.Spec.Conditions) == 0 {
		b.WriteString("  <none — grant is unrestricted>\n")
	}
	for _, cond := range bd.Spec.Conditions {
		rendered, err := rolebinding.FormatCondition(cond)
		if err != nil {
			fmt.Fprintf(&b, "  <unrenderable condition: %v>\n", err)
			continue
		}
		fmt.Fprintf(&b, "  %s\n", rendered)
	}
	return b.String()
}

func renderPlatformRolesList(m model) string {
	var b strings.Builder
	b.WriteString(section("PlatformRoles (read-only catalog)", ""))
	if err, ok := m.errs["platformroles"]; ok && err != nil {
		return b.String() + errorInline.Render(fmt.Sprintf("cannot list platform roles: %v\n", err))
	}
	if len(m.platformRoles) == 0 {
		return b.String() + "No platform roles found.\n"
	}
	rows := [][]string{}
	for _, p := range m.platformRoles {
		rows = append(rows, []string{p.Name, fmt.Sprintf("%d", len(p.Spec.Permissions))})
	}
	b.WriteString(table([]string{"NAME", "PERMS"}, rows, m.contentWidth()-6))
	return b.String()
}

func renderPlatformRoleDetail(p *gcpv1.PlatformRole) string {
	var b strings.Builder
	b.WriteString(section("PlatformRole "+p.Name, ""))
	b.WriteString(fieldRows([][2]string{{"Namespace", p.Namespace}}))
	b.WriteString(section(fmt.Sprintf("Permissions (%d)", len(p.Spec.Permissions)), ""))
	for _, perm := range p.Spec.Permissions {
		fmt.Fprintf(&b, "  %s\n", perm)
	}
	return b.String()
}

func renderInfraSummary(m model) string {
	var b strings.Builder
	b.WriteString(section("Infra — installations (infra IDs)", ""))
	b.WriteString("Discovered directly on GCP: cluster spec.infraID (platform API), component\n")
	b.WriteString("service accounts, WIF pools, custom roles, networks, subnets, routers.\n\n")
	if len(m.discoveryProblems) > 0 {
		for _, problem := range m.discoveryProblems {
			b.WriteString(warningStyle.Render("warning: "+problem) + "\n")
		}
		b.WriteString("\n")
	}
	inRegion, otherRegions := splitInstallationsByRegion(m.installations, m.cfg.Region)
	if len(m.installations) == 0 {
		if len(m.discoveryProblems) > 0 {
			b.WriteString(errorInline.Render("Nothing discovered — the probes failed, see warnings above.\n"))
		} else {
			b.WriteString("No installations discovered in this project.\n")
		}
		return b.String()
	}
	installationTable := func(installs []installation) [][]string {
		rows := [][]string{}
		for _, inst := range installs {
			region := inst.Region
			if region == "" {
				region = "-"
			}
			rows = append(rows, []string{inst.ID, region, strings.Join(inst.Sources, ", ")})
		}
		return rows
	}
	header := []string{"INFRA ID", "REGION", "SOURCES"}
	w := m.contentWidth() - 6
	if m.cfg.Region != "" {
		fmt.Fprintf(&b, "%s\n", section("In region "+m.cfg.Region, ""))
	}
	if len(inRegion) > 0 {
		b.WriteString(table(header, installationTable(inRegion), w))
	} else {
		fmt.Fprintf(&b, "No installations in region %q.\n", valueOr(m.cfg.Region, "<none>"))
	}
	if len(otherRegions) > 0 {
		fmt.Fprintf(&b, "\n%s\n", section(fmt.Sprintf("Other regions (%d)", len(otherRegions)), ""))
		b.WriteString(table(header, installationTable(otherRegions), w))
	}
	b.WriteString("\nEach installation may carry guest IAM and/or network.\n")
	b.WriteString("i create IAM (new installation) · n create network (new installation)\n")
	return b.String()
}

// creationDate renders an API creationTimestamp as YYYY-MM-DD, or "" if absent.
func creationDate(ts string) string {
	if t, err := time.Parse(time.RFC3339, ts); err == nil {
		return t.Format("2006-01-02")
	}
	return ""
}

// natDetail renders NAT specifics for the DETAIL column: type and source ranges.
func natDetail(nat *computev1.RouterNat) string {
	sources := map[string]bool{}
	for _, sn := range nat.Subnetworks {
		for _, ipRange := range sn.SourceIpRangesToNat {
			sources[ipRange] = true
		}
	}
	srcKeys := make([]string, 0, len(sources))
	for k := range sources {
		srcKeys = append(srcKeys, k)
	}
	sort.Strings(srcKeys)
	line := nat.Type
	if len(srcKeys) > 0 {
		line += " source=" + strings.Join(srcKeys, ",")
	} else if nat.SourceSubnetworkIpRangesToNat != "" {
		line += " source=" + nat.SourceSubnetworkIpRangesToNat
	}
	if nat.NatIpAllocateOption == "MANUAL_ONLY" && len(nat.NatIps) > 0 {
		line += " ips=" + strings.Join(nat.NatIps, ",")
	}
	return strings.TrimSpace(line)
}

// regionCell picks the region cell for a regional artifact; flags a mismatch
// with the configured baseline region in red.
func regionCell(m model, region string) string {
	if region == "" {
		return "-"
	}
	cfgRegion := ""
	if m.cfg != nil {
		cfgRegion = m.cfg.Region
	}
	if cfgRegion != "" && !strings.EqualFold(region, cfgRegion) {
		return errorInline.Render(region)
	}
	return region
}

// resourceTable renders one of the two artifact tables (IAM, Network).
func resourceTable(m model, headers []string, rows [][]string) string {
	if len(rows) == 0 {
		return muted.Render("  <none>\n")
	}
	return table(headers, rows, m.contentWidth()-6)
}

// iamSection renders the discovery dataset's IAM half as a table: service
// accounts, WIF pools and custom roles with their useful fields. Everything
// shown is a resource stamped or named for this installation — nothing else.
func iamSection(m model, inst *installation, b *strings.Builder) {
	rows := [][]string{}
	for _, r := range inst.Resources {
		switch r.Kind {
		case "service-account":
			sa, ok := r.Item.(*iamv1.ServiceAccount)
			if !ok {
				continue
			}
			comp := ""
			local := sa.Email
			if at := strings.IndexByte(local, '@'); at > 0 {
				local = local[:at]
			}
			if strings.HasPrefix(local, inst.ID+"-") {
				comp = strings.TrimPrefix(local, inst.ID+"-")
			}
			rows = append(rows, []string{"service-account", sa.Email, comp})
		case "pool":
			pool, ok := r.Item.(*iamv1.WorkloadIdentityPool)
			if !ok {
				continue
			}
			id := pool.Name
			if i := strings.LastIndex(id, "/"); i >= 0 {
				id = id[i+1:]
			}
			rows = append(rows, []string{"pool", id, pool.State})
		case "custom-role":
			role, ok := r.Item.(*iamv1.Role)
			if !ok {
				continue
			}
			id := role.Name
			if i := strings.LastIndex(id, "/roles/"); i >= 0 {
				id = id[i+len("/roles/"):]
			} else if i := strings.LastIndex(id, "/"); i >= 0 {
				id = id[i+1:]
			}
			detail := fmt.Sprintf("%d permissions", len(role.IncludedPermissions))
			if role.Stage != "" {
				detail += " " + strings.ToLower(role.Stage)
			}
			rows = append(rows, []string{"custom-role", id, detail})
		}
	}
	b.WriteString(resourceTable(m, []string{"KIND", "NAME", "DETAIL"}, rows))
}

// networkSection renders the discovery dataset's network half as a table —
// the same data 'osd network list' shows, nothing else. Router and NAT rows
// appear only when egress is configured (a router with at least one NAT).
// Regions differing from the baseline context region are flagged in red.
func networkSection(m model, inst *installation, b *strings.Builder) {
	var rows [][]string
	mismatch := false
	cfgRegion := ""
	if m.cfg != nil {
		cfgRegion = m.cfg.Region
	}
	noteMismatch := func(region string) {
		if region != "" && cfgRegion != "" && !strings.EqualFold(region, cfgRegion) {
			mismatch = true
		}
	}
	var natRouters []*computev1.Router
	natRouterRegions := map[*computev1.Router]string{}
	for _, r := range inst.Resources {
		switch r.Kind {
		case "network":
			net, ok := r.Item.(*computev1.Network)
			if !ok {
				continue
			}
			detail := ""
			if d := creationDate(net.CreationTimestamp); d != "" {
				detail = "created " + d
			}
			rows = append(rows, []string{"network", net.Name, "-", detail})
		case "subnet":
			s, ok := r.Item.(*computev1.Subnetwork)
			if !ok {
				continue
			}
			region := r.Region
			if region == "" {
				region = regionFromSelfLink(s.Region)
			}
			rows = append(rows, []string{"subnet", s.Name, regionCell(m, region), s.IpCidrRange + " PrivateGoogleAccess=" + fmt.Sprintf("%v", s.PrivateIpGoogleAccess)})
			noteMismatch(region)
		case "router":
			rt, ok := r.Item.(*computev1.Router)
			if !ok {
				continue
			}
			region := r.Region
			if region == "" {
				region = regionFromSelfLink(rt.Region)
			}
			noteMismatch(region)
			natRouterRegions[rt] = region
			if len(rt.Nats) > 0 {
				natRouters = append(natRouters, rt)
			}
		}
	}
	for _, rt := range natRouters {
		row := []string{"router", rt.Name, regionCell(m, natRouterRegions[rt]), ""}
		if d := creationDate(rt.CreationTimestamp); d != "" {
			row[3] = "created " + d
		}
		rows = append(rows, row)
		for _, nat := range rt.Nats {
			rows = append(rows, []string{"nat", nat.Name, "-", natDetail(nat)})
		}
	}
	b.WriteString(resourceTable(m, []string{"KIND", "NAME", "REGION", "DETAIL"}, rows))
	if mismatch {
		b.WriteString(muted.Render(fmt.Sprintf("  note: region ≠ context region (%s)\n", cfgRegion)))
	}
}

func renderInstallationDetail(m model, inst *installation) string {
	if inst == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(section("Installation "+inst.ID, ""))
	rows := [][2]string{
		{"Infra ID", inst.ID},
		{"Region", valueOr(inst.Region, "<unknown>")},
		{"Sources", strings.Join(inst.Sources, ", ")},
	}
	missing := []string{}
	if !hasInstallationSource(inst, "iam:") {
		missing = append(missing, "IAM")
	}
	if !hasInstallationSource(inst, "network:") {
		missing = append(missing, "network")
	}
	if len(missing) > 0 {
		rows = append(rows, [2]string{"Missing", strings.Join(missing, ", ")})
	}
	b.WriteString(fieldRows(rows))

	b.WriteString("\n")
	b.WriteString(section("IAM", ""))
	iamSection(m, inst, &b)

	b.WriteString("\n")
	b.WriteString(section("Network", ""))
	networkSection(m, inst, &b)
	if state, ok := m.sainfo["net/"+inst.ID]; ok {
		b.WriteString(section("Verify (live)", ""))
		for _, line := range state {
			b.WriteString("  " + line + "\n")
		}
	} else if err, ok := m.sainfoErr["net/"+inst.ID]; ok {
		b.WriteString(errorInline.Render(fmt.Sprintf("  verify: %v\n", err)))
	}

	b.WriteString("\n")
	b.WriteString(preflightSection(m))

	return b.String()
}

// ---------- shared helpers ----------

func section(title, subtitle string) string {
	var b strings.Builder
	b.WriteString(sectionStyle.Render(title) + "\n")
	if subtitle != "" {
		b.WriteString(muted.Render(subtitle) + "\n")
	}
	return b.String()
}

func fieldRows(pairs [][2]string) string {
	var b strings.Builder
	width := 0
	for _, p := range pairs {
		if len(p[0]) > width {
			width = len(p[0])
		}
	}
	for _, p := range pairs {
		fmt.Fprintf(&b, "  %-*s  %s\n", width+1, p[0]+":", valueOr(p[1], "<none>"))
	}
	return b.String()
}

func kvList(title string, pairs [][2]string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "  %s:\n", title)
	for _, p := range pairs {
		fmt.Fprintf(&b, "    %s = %s\n", p[0], p[1])
	}
	return b.String()
}

func kvMap(title string, m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	pairs := make([][2]string, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, [2]string{k, m[k]})
	}
	return kvList(title, pairs)
}

func resourceLabelPairs(labels []gcpv1.GCPResourceLabel) [][2]string {
	out := make([][2]string, 0, len(labels))
	for _, l := range labels {
		out = append(out, [2]string{l.Key, l.Value})
	}
	return out
}

func renderConditions(conditions []metav1.Condition, maxWidth int) string {
	if len(conditions) == 0 {
		return "  <no conditions reported>\n"
	}
	rows := [][]string{}
	for _, c := range conditions {
		rows = append(rows, []string{c.Type, string(c.Status), valueOr(c.Reason, "-"), truncateCell(c.Message, 48), c.LastTransitionTime.UTC().Format(time.RFC3339)})
	}
	return table([]string{"TYPE", "STATUS", "REASON", "MESSAGE", "SINCE"}, rows, maxWidth)
}

func table(headers []string, rows [][]string, maxWidth int) string {
	widths := make([]int, len(headers))
	for i, h := range headers {
		widths[i] = lipgloss.Width(h)
	}
	for _, row := range rows {
		for i, cell := range row {
			if lipgloss.Width(cell) > widths[i] {
				widths[i] = lipgloss.Width(cell)
			}
		}
	}
	// Shrink the widest columns, one cell at a time, until the table fits the
	// pane (allowing 2 cells for the leading indent). Guaranteed to terminate.
	const minCol = 4
	budget := maxWidth - 2
	total := 0
	for _, w := range widths {
		total += w
	}
	total += 2 * (len(widths) - 1)
	for maxWidth > 0 && total > budget {
		widest := -1
		for i, w := range widths {
			if widest == -1 || w > widths[widest] {
				widest = i
			}
		}
		if widths[widest] <= minCol {
			break
		}
		widths[widest]--
		for r := range rows {
			rows[r][widest] = ansi.Truncate(rows[r][widest], widths[widest], "…")
		}
		total--
	}
	var b strings.Builder
	render := func(cells []string, header bool) string {
		parts := make([]string, len(cells))
		for i, cell := range cells {
			parts[i] = padRight(cell, widths[i])
		}
		line := "  " + strings.Join(parts, "  ")
		if header {
			return groupRowStyle.Render(line) + "\n"
		}
		return line + "\n"
	}
	b.WriteString(render(headers, true))
	for _, row := range rows {
		b.WriteString(render(row, false))
	}
	return b.String()
}

func padRight(s string, width int) string {
	w := lipgloss.Width(s)
	if w >= width {
		return s
	}
	return s + strings.Repeat(" ", width-w)
}

func truncateCell(s string, max int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max-1]) + "…"
}

func observedVersion(c *gcpv1.Cluster) string {
	if hcr := c.Status.HostedClusterResult; hcr != nil && hcr.Version != "" {
		return hcr.Version
	}
	return c.Spec.Release.Version
}

func ageOf(t metav1.Time) string {
	if t.IsZero() {
		return "-"
	}
	return output.Age(t.UTC().Format(time.RFC3339))
}

func targetOrDash(v string) string {
	if v == "" {
		return "-"
	}
	return v
}

func targetOrNone(v string) string {
	if v == "" {
		return "<none>"
	}
	return v
}

func emptyDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func valueOr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

func deletionTime(t *metav1.Time) string {
	if t == nil {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}
