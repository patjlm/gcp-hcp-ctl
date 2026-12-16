package tui

import (
	"context"
	"fmt"
	"io"
	"time"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"

	gcpv1 "github.com/openshift-online/gecko/platform-api/api/public/v1"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/cluster"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/config"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/infra/iam"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/nodepool"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/preflight"
)

type mode int

const (
	modeNormal mode = iota
	modeConfirm
	modeForm
	modeHelp
	modeRegions
	modeExecOutput
	modeWait // wait-wheel popup while a synchronous remote action runs
)

// channels are the release channels offered in the picker. Production is
// fixed to the first entry.
var channels = []string{"stable", "fast", "candidate"}

// channelPickable reports whether the session may change the release channel:
// every environment except production (default).
func channelPickable(env string) bool { return !config.IsProductionEnvironment(env) }

// splitInstallationsByRegion splits discovered installations into the
// current-region bucket and the other-regions bucket. The current-region
// bucket also holds installations with no region attribution (they cannot
// contradict the selection and may live anywhere). When region is empty
// everything lands in bucket "in" and the other bucket is empty.
func splitInstallationsByRegion(installs []installation, region string) (keep, other []installation) {
	if region == "" {
		keep = append(keep, installs...)
		return keep, other
	}
	for i := range installs {
		if installs[i].Region == "" || installs[i].Region == region {
			keep = append(keep, installs[i])
		} else {
			other = append(other, installs[i])
		}
	}
	return keep, other
}

// filterInstallationsByRegion keeps only the current-region bucket (used for
// the sidebar, which lists one flat set of entries).
func filterInstallationsByRegion(installs []installation, region string) []installation {
	keep, _ := splitInstallationsByRegion(installs, region)
	return keep
}

type focusArea int

const (
	focusSidebar focusArea = iota
	focusContent
)

// model is the root bubbletea model.
type model struct {
	rt  *runtime
	cfg *config.Config

	width  int
	height int

	tree       []*treeNode
	selected   int // index into visible rows
	treeOffset int // first visible sidebar row
	focus      focusArea

	vp      viewport.Model
	spinner spinner.Model

	loading     bool
	autoRefresh bool            // kindCluster + nodepool views: re-refresh every autoRefreshInterval
	detailView  string          // cluster/nodepool panes: "text" (rich summary), "yaml", "json"
	formSeq     int             // increments per form opened; async form lookups carry it
	sidebarW    int             // user-dragged sidebar width; 0 = auto (width/3 clamped)
	resizing    bool            // true while the divider is being dragged
	busy        int             // count of in-flight wait-wrapped remote actions
	busyLabel   string          // label of the most recent action
	busyHidden  bool            // esc-dismissed the popup; actions continue in background
	links       []linkPlacement // URLs detected in the rendered content, for click/copy
	hoverLink   string          // URL of the link currently under the mouse; "" when none

	clusters       []*gcpv1.Cluster
	nodePools      []*gcpv1.NodePool
	poolsByCluster map[string][]*gcpv1.NodePool
	roles          []*gcpv1.Role
	bindings       []*gcpv1.RoleBinding
	platformRoles  []*gcpv1.PlatformRole
	installations  []installation
	errs           sectionErr
	lastRefresh    time.Time
	refreshGen     int // generation counter; async refresh results from older generations are discarded

	// installationDetails caches the on-demand live views per infra ID (network
	// verify lines and live subnet details; ownership manifests for guest IAM).
	sainfo       map[string][]string
	sainfoErr    map[string]error
	ownership    map[string]*iam.TeardownManifest
	ownershipErr map[string]error
	// ownershipInflight marks background ownership discoveries in flight
	ownershipInflight map[string]bool
	netInfo           map[string]netInfoState
	netInfoErr        map[string]error
	netInfoInflight   map[string]bool

	regions           []string
	regionsErr        error
	regionSel         int
	discoveryProblems []string

	preflightReport     *preflight.Report
	preflightErr        error
	preflightRunning    bool
	preflightIAMNetwork bool // last run used an installation IAM/network snapshot

	// exec output overlay state
	execRunning bool
	execTitle   string
	execLog     []string
	execErr     error
	execVP      viewport.Model
	execFollow  bool

	mode    mode
	confirm confirmState
	form    formState

	status    string
	statusErr bool
	statusSeq int
}

func newModel(rt *runtime, cfg *config.Config) model {
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	return model{
		rt:                rt,
		cfg:               cfg,
		vp:                viewport.New(),
		spinner:           sp,
		detailView:        "text",
		loading:           true,
		poolsByCluster:    map[string][]*gcpv1.NodePool{},
		sainfo:            map[string][]string{},
		sainfoErr:         map[string]error{},
		ownership:         map[string]*iam.TeardownManifest{},
		ownershipErr:      map[string]error{},
		ownershipInflight: map[string]bool{},
		netInfo:           map[string]netInfoState{},
		netInfoErr:        map[string]error{},
		netInfoInflight:   map[string]bool{},
	}
}

func (m model) Init() tea.Cmd {
	return tea.Batch(m.spinner.Tick, withBusy("loading project state…", refreshCmd(m.rt, m.refreshGen)))
}

func run(ctx context.Context, cfg *config.Config, stdout, stderr io.Writer) error {
	rt := newRuntime(ctx, cfg)
	m := newModel(rt, cfg)
	p := tea.NewProgram(m, tea.WithContext(ctx))
	rt.program = p
	_, err := p.Run()
	if err != nil {
		return fmt.Errorf("tui: %w", err)
	}
	return nil
}

// selectedNode returns the currently selected visible row, or nil.
func (m *model) selectedNode() *treeNode {
	rows := walkVisible(m.tree)
	if m.selected < 0 || m.selected >= len(rows) {
		return nil
	}
	return rows[m.selected]
}

// visibleRows clamps the selection into range and returns the rows.
func (m *model) visibleRows() []*treeNode {
	rows := walkVisible(m.tree)
	if m.selected >= len(rows) {
		m.selected = len(rows) - 1
	}
	if m.selected < 0 {
		m.selected = 0
	}
	return rows
}

// rebuildTree reconstructs the sidebar from the loaded data, keeping the
// selection stable across refreshes by key when possible.
func (m *model) rebuildTree() {
	previous := ""
	if rows := walkVisible(m.tree); m.selected < len(rows) && m.selected >= 0 {
		previous = rows[m.selected].key
	}
	open := map[string]bool{"clusters": true, "permissions": true, "infra": true, "overview": true}
	collectOpen(m.tree, open)

	clustersGroup := &treeNode{key: "clusters", kind: kindClustersGroup, title: "Clusters", expand: true, open: open["clusters"]}
	for _, c := range m.clusters {
		status := clusterStatusForTree(c)
		cnode := &treeNode{key: "cluster/" + c.Name, kind: kindCluster, title: c.Name, badge: status, cluster: c}
		pools := m.poolsByCluster[c.Name]
		for _, np := range pools {
			cnode.children = append(cnode.children, &treeNode{
				key:      "nodepool/" + c.Name + "/" + np.Name,
				kind:     kindNodePool,
				title:    np.Name,
				badge:    nodePoolBadge(np),
				nodePool: np,
			})
		}
		if len(cnode.children) > 0 {
			cnode.expand = true
			cnode.open = open[cnode.key]
		}
		clustersGroup.children = append(clustersGroup.children, cnode)
	}
	clustersGroup.badge = fmt.Sprintf("(%d)", len(clustersGroup.children))

	rolesChildren := &treeNode{key: "roles", kind: kindRolesGroup, title: "Roles", expand: true, open: open["roles"]}
	for _, r := range m.roles {
		rolesChildren.children = append(rolesChildren.children, &treeNode{
			key: "role/" + r.Name, kind: kindRole, title: r.Name, badge: fmt.Sprintf("%d perm", len(r.Spec.Permissions)), role: r,
		})
	}
	rolesChildren.badge = fmt.Sprintf("(%d)", len(rolesChildren.children))

	bindingsChildren := &treeNode{key: "bindings", kind: kindRoleBindingsGroup, title: "RoleBindings", expand: true, open: open["bindings"]}
	for _, b := range m.bindings {
		bindingsChildren.children = append(bindingsChildren.children, &treeNode{
			key: "binding/" + b.Name, kind: kindRoleBinding, title: b.Name, badge: b.Spec.Subject, binding: b,
		})
	}
	bindingsChildren.badge = fmt.Sprintf("(%d)", len(bindingsChildren.children))

	platformChildren := &treeNode{key: "platformroles", kind: kindPlatformRolesGroup, title: "PlatformRoles", expand: true, open: open["platformroles"]}
	for _, p := range m.platformRoles {
		platformChildren.children = append(platformChildren.children, &treeNode{
			key: "platformrole/" + p.Name, kind: kindPlatformRole, title: p.Name, pRole: p,
		})
	}
	platformChildren.badge = fmt.Sprintf("(%d)", len(platformChildren.children))

	visibleInstallations := filterInstallationsByRegion(m.installations, m.cfg.Region)
	infraGroup := &treeNode{key: "infra", kind: kindInfra, title: "Infra", expand: true, open: open["infra"], badge: fmt.Sprintf("(%d)", len(visibleInstallations))}
	for i := range visibleInstallations {
		inst := visibleInstallations[i]
		infraGroup.children = append(infraGroup.children, &treeNode{
			key: "installation/" + inst.ID, kind: kindInstallation, title: inst.ID, inst: func() *installation { c := inst; return &c }(),
		})
	}

	permissionsGroup := &treeNode{
		key: "permissions", kind: kindPermissionsGroup, title: "Permissions", expand: true, open: open["permissions"],
		children: []*treeNode{rolesChildren, bindingsChildren, platformChildren},
	}

	m.tree = []*treeNode{
		{key: "overview", kind: kindOverview, title: "Overview"},
		infraGroup,
		permissionsGroup,
		clustersGroup,
	}

	rows := walkVisible(m.tree)
	m.selected = 0
	for i, row := range rows {
		if row.key == previous {
			m.selected = i
			break
		}
	}
	if previous != "" {
		if found := indexByKey(m.tree, previous); found == nil {
			fallback := parentKeyOfSelection(m.tree, nil)
			for i, row := range rows {
				if row.key == fallback {
					m.selected = i
					break
				}
			}
		}
	}
	m.reclampTreeOffset()
}

func collectOpen(nodes []*treeNode, open map[string]bool) {
	for _, n := range nodes {
		open[n.key] = n.open
		if n.expand {
			collectOpen(n.children, open)
		}
	}
}

func clusterStatusForTree(c *gcpv1.Cluster) string { return cluster.Status(c) }

func nodePoolBadge(np *gcpv1.NodePool) string {
	return fmt.Sprintf("x%s %s", nodepool.NodeCount(np), nodepool.Status(np))
}

// reclampTreeOffset keeps the selected row inside the visible window.
func (m *model) reclampTreeOffset() {
	rows := walkVisible(m.tree)
	body := m.bodyHeight() - 1 // one line is the pane bar
	if body <= 0 {
		m.treeOffset = 0
		return
	}
	if m.selected < m.treeOffset {
		m.treeOffset = m.selected
	}
	if m.selected >= m.treeOffset+body {
		m.treeOffset = m.selected - body + 1
	}
	if m.treeOffset < 0 {
		m.treeOffset = 0
	}
	_ = rows
}

func (m model) bodyHeight() int {
	h := m.height - headerHeight - footerHeight
	if h < 3 {
		return 3
	}
	return h
}
