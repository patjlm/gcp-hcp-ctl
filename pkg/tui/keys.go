package tui

import "strings"

// globalKeysHelp is the full global binding reference for the ? overlay.
// Menu keys (sidebar navigation) and global actions both belong here, on the
// first line of the help and the footer.
var globalKeysHelp = [][2]string{
	{"tab", "switch sidebar / content focus"},
	{"↑/↓ or k/j", "move selection / scroll content (focus-aware)"},
	{"←/→ or h/l", "collapse / expand the selected menu item"},
	{"wheel", "scroll the pane under the cursor (sidebar moves selection; panel scrolls)"},
	{"click", "sidebar: select / expand a row · panel: focus it · divider: drag to resize · link: open it (ctrl+click: copy); hover to underline"},
	{"pgup/pgdn", "scroll the focused pane (selection in the sidebar, viewport in the panel)"},
	{"F", "refresh this view (R refreshes everything)"},
	{"p / r", "edit the project / select the region"},
	{"R", "refresh all data"},
	{"y", "copy the detail pane (exec log: the log) to the clipboard (OSC 52)"},
	{"shift+drag", "select text natively in the terminal (bypasses mouse capture)"},
	{"esc", "dismiss the wait popup; work continues in the background"},
	{"?", "toggle this help"},
	{"q / ctrl+c", "quit"},
}

// footerGlobalLine is the compact first footer line: global and menu keys.
func footerGlobalLine() string {
	return "tab pane · ↑↓ navigate · enter expand/select · pgup/pgdn · R refresh · F view · ? help · q quit"
}

// globalKeysForLine is the same list with one-word descriptions so the footer
// stays narrow; the help overlay above carries the prose.
// (kept as a comment to avoid a second literal table)

// hasInstallationSource reports whether discovery found at least one artifact
// for the given side ("iam:" or "network:") of the installation.
func hasInstallationSource(inst *installation, prefix string) bool {
	if inst == nil {
		return false
	}
	for _, src := range inst.Sources {
		if strings.HasPrefix(src, prefix) {
			return true
		}
	}
	return false
}

// viewKeys returns the view-specific keys for the selected node, shared by
// the footer's second line and the ? overlay's view section. Views without
// actions return nil. The node is passed for views whose actions depend on
// what discovery found (installations).
func viewKeys(k nodeKind, n *treeNode) [][2]string {
	switch k {
	case kindOverview:
		return [][2]string{
			{"P", "preflight"},
			{"x", "enable APIs"},
		}
	case kindClustersGroup:
		return [][2]string{{"c", "create a cluster"}}
	case kindCluster:
		return [][2]string{
			{"a", "auto-refresh"},
			{"v", "view"},
			{"e", "edit"},
			{"n", "nodepool"},
			{"u", "upgrade"},
			{"U", "policy"},
			{"D", "clear policy"},
			{"d", "delete"},
		}
	case kindNodePool:
		return [][2]string{
			{"a", "auto-refresh"},
			{"v", "view"},
			{"e", "edit"},
			{"d", "delete"},
		}
	case kindInfra:
		return [][2]string{
			{"i", "create an IAM (WIF) installation"},
			{"n", "create a network installation"},
		}
	case kindRolesGroup:
		return [][2]string{{"c", "create a custom Role"}}
	case kindRole:
		return [][2]string{
			{"c", "binding"},
			{"e", "update the Role's permissions"},
			{"d", "delete the Role"},
		}
	case kindRoleBindingsGroup:
		return [][2]string{{"c", "create a RoleBinding"}}
	case kindRoleBinding:
		return [][2]string{
			{"e", "update the RoleBinding"},
			{"d", "delete the RoleBinding"},
		}
	case kindPlatformRole:
		return [][2]string{{"c", "binding"}}
	case kindInstallation:
		rows := [][2]string{
			{"P", "preflight"},
			{"c", "create cluster"},
			{"E", "export IAM"},
			{"W", "export network"},
			{"v", "verify"},
			{"I", "destroy IAM"},
			{"N", "destroy net"},
			{"x", "enable APIs"},
		}
		if n != nil && n.inst != nil {
			if !hasInstallationSource(n.inst, "iam:") {
				rows = append(rows, [2]string{"i", "create IAM"})
			}
			if !hasInstallationSource(n.inst, "network:") {
				rows = append(rows, [2]string{"n", "create network"})
			}
		}
		return rows
	default:
		return nil
	}
}

// viewTitle names the section for the help overlay.
func viewTitle(k nodeKind) string {
	switch k {
	case kindOverview:
		return "Overview"
	case kindCluster:
		return "Cluster"
	case kindNodePool:
		return "NodePool"
	case kindClustersGroup:
		return "Clusters"
	case kindPermissionsGroup:
		return "Permissions"
	case kindInfra:
		return "Infra"
	case kindRolesGroup:
		return "Roles"
	case kindRole:
		return "Role"
	case kindRoleBindingsGroup:
		return "RoleBindings"
	case kindRoleBinding:
		return "RoleBinding"
	case kindPlatformRole, kindPlatformRolesGroup:
		return "PlatformRoles"
	case kindInstallation:
		return "Installation"
	default:
		return "View"
	}
}
