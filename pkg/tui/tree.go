package tui

import (
	"fmt"

	gcpv1 "github.com/openshift-online/gecko/platform-api/api/public/v1"

	installationspkg "github.com/openshift-online/gcp-hcp-ctl/pkg/infra/installations"
)

// nodeKind classifies sidebar tree entries; the content panel and the
// keymap dispatch on it.
type nodeKind int

const (
	kindOverview nodeKind = iota
	kindClustersGroup
	kindCluster
	kindNodePool
	kindPermissionsGroup
	kindPlatformGroup
	kindRolesGroup
	kindRole
	kindRoleBindingsGroup
	kindRoleBinding
	kindPlatformRolesGroup
	kindPlatformRole
	kindInfra
	kindInstallation
)

// installation is an infra ID discovered in the project; the shared discovery
// package owns the shape so the CLI and the TUI see the same type.
type installation = installationspkg.Installation

// discoveredResource is one raw cloud resource found by the shared discovery;
// displayed from memory in the installation detail pane (no keybinding).
type discoveredResource = installationspkg.DiscoveredResource

// treeNode is one sidebar row. Children are rendered indented below it.
type treeNode struct {
	key      string
	kind     nodeKind
	title    string
	badge    string // right-aligned count/status hint
	expand   bool   // show expander arrow
	open     bool
	children []*treeNode

	cluster  *gcpv1.Cluster
	nodePool *gcpv1.NodePool
	role     *gcpv1.Role
	binding  *gcpv1.RoleBinding
	pRole    *gcpv1.PlatformRole
	inst     *installation
}

// walkVisible flattens the tree into the rows currently visible, honoring open state.
func walkVisible(nodes []*treeNode) []*treeNode {
	var out []*treeNode
	var walk func(ns []*treeNode, depth int)
	walk = func(ns []*treeNode, depth int) {
		for _, n := range ns {
			out = append(out, n)
			if n.expand && n.open {
				walk(n.children, depth+1)
			}
		}
	}
	walk(nodes, 0)
	return out
}

func depthOf(nodes []*treeNode, target *treeNode) int {
	var found int
	var walk func(ns []*treeNode, depth int) bool
	walk = func(ns []*treeNode, depth int) bool {
		for _, n := range ns {
			if n == target {
				found = depth
				return true
			}
			if walk(n.children, depth+1) {
				return true
			}
		}
		return false
	}
	walk(nodes, 0)
	return found
}

func countChildren(nodes []*treeNode) int {
	n := 0
	for _, c := range nodes {
		n += 1 + countChildren(c.children)
	}
	return n
}

// indexByKey finds a node by its unique key, including inside collapsed groups.
func indexByKey(nodes []*treeNode, key string) *treeNode {
	for _, n := range nodes {
		if n.key == key {
			return n
		}
		if found := indexByKey(n.children, key); found != nil {
			return found
		}
	}
	return nil
}

// expandableAncestorOf finds the nearest expandable ancestor of target
// (skipping target itself); nil when the target is a root-level entry.
func expandableAncestorOf(nodes []*treeNode, target *treeNode) *treeNode {
	var out *treeNode
	var walk func(ns []*treeNode, ancestor *treeNode) bool
	walk = func(ns []*treeNode, ancestor *treeNode) bool {
		for _, n := range ns {
			if n == target {
				out = ancestor
				return true
			}
			next := ancestor
			if n.expand {
				next = n
			}
			if walk(n.children, next) {
				return true
			}
		}
		return false
	}
	walk(nodes, nil)
	return out
}

// findParentKey computes the key of the selection to fall back to when the
// selected node disappears after a refresh (deleted resource).
func parentKeyOfSelection(nodes []*treeNode, selected *treeNode) string {
	if selected == nil {
		return "overview"
	}
	var parent *treeNode
	var search func(ns []*treeNode, p *treeNode) bool
	search = func(ns []*treeNode, p *treeNode) bool {
		for _, n := range ns {
			if n == selected {
				parent = p
				return true
			}
			if search(n.children, n) {
				return true
			}
		}
		return false
	}
	if search(nodes, nil) && parent != nil {
		return parent.key
	}
	return "overview"
}

func nodeTitleWithBadge(n *treeNode) string {
	if n.badge == "" {
		return n.title
	}
	return fmt.Sprintf("%s  %s", n.title, n.badge)
}
