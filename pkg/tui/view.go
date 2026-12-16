package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/charmbracelet/x/ansi"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/config"
)

const (
	headerHeight = 1
	footerHeight = 2
)

// renderHeader renders the single-line banner: current project and region.
func (m model) renderHeader() string {
	// Same naming as the terminal window title: environment only for
	// non-production, project and region as "<none>" when unset.
	left := " osd"
	if env := strings.TrimSpace(m.cfg.Environment); env != "" && !config.IsProductionEnvironment(env) {
		left += " (" + env + ")"
	}
	left += fmt.Sprintf(" | (p)roject:%s - (r)egion:%s", valueOr(m.cfg.Project, "<none>"), valueOr(m.cfg.Region, "<none>"))
	// headerStyle sets no padding; Width is exact.
	contentWidth := m.width
	state := "loaded"
	if m.loading {
		state = "loading…"
	} else if !m.lastRefresh.IsZero() {
		state = "refreshed " + m.lastRefresh.Format("15:04:05")
	}
	if m.autoRefresh {
		state += "  ⟳ 10s"
	}
	right := fmt.Sprintf("clusters: %d  nodepools: %d  %s ", len(m.clusters), len(m.nodePools), state)
	gap := contentWidth - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		// Too narrow for both halves: keep the context line, drop the counters.
		left = truncateANSI(left, contentWidth)
		return headerStyle.Width(contentWidth).Render(left)
	}
	return headerStyle.Width(contentWidth).Render(left + strings.Repeat(" ", gap) + right)
}

// paneLine renders the one-line rule on top of a pane; the active pane gets
// the accent line, the inactive pane a faint one.
func paneLine(active bool, width int) string {
	line := strings.Repeat("─", width)
	if active {
		return paneLineActiveStyle.Render(line)
	}
	return paneLineInactiveStyle.Render(line)
}

// renderSidebar renders the tree pane, clipped to the body height.
func (m model) renderSidebar() string {
	rows := m.visibleRows()
	var b strings.Builder
	end := m.treeOffset + m.bodyHeight() - 1
	if end > len(rows) {
		end = len(rows)
	}
	for i := m.treeOffset; i < end; i++ {
		n := rows[i]
		depth := depthOf(m.tree, n)
		indent := strings.Repeat("  ", depth)
		expander := "  "
		if n.expand && len(n.children) > 0 {
			if n.open {
				expander = keyStyle.Render("▾") + " "
			} else {
				expander = keyStyle.Render("▸") + " "
			}
		}
		label := n.title
		if n.badge != "" {
			label += "  " + badgeStyle.Render(n.badge)
		}
		line := indent + expander + label
		if i == m.selected {
			line = indent + expander + selectedRowStyle.Render(label)
		} else if n.expand || isGroupKind(n.kind) {
			line = indent + expander + groupRowStyle.Render(label)
		} else {
			line = indent + expander + leafRowStyle.Render(label)
		}
		if lipgloss.Width(line) > m.sidebarWidth()-2 {
			line = truncateANSI(line, m.sidebarWidth()-2)
		}
		// Pad the selected row to full width so the highlight reads as a band.
		if i == m.selected {
			line += strings.Repeat(" ", max(0, m.sidebarWidth()-2-lipgloss.Width(line)))
		}
		b.WriteString(line + "\n")
	}
	bar := paneLine(m.focus == focusSidebar, m.sidebarWidth())
	pane := sidebarStyle.Width(m.sidebarWidth()).Height(m.bodyHeight() - 1).Render(b.String())
	return lipgloss.JoinVertical(lipgloss.Left, bar, pane)
}

func isGroupKind(k nodeKind) bool {
	switch k {
	case kindOverview, kindClustersGroup, kindPermissionsGroup, kindInfra, kindPlatformGroup, kindRolesGroup, kindRoleBindingsGroup, kindPlatformRolesGroup:
		return true
	}
	return false
}

// truncateANSI shortens s to width cells without breaking ANSI sequences or
// multibyte runes. Never slice styled output by runes.
func truncateANSI(s string, width int) string {
	if width <= 0 {
		return ""
	}
	return ansi.Truncate(s, width, "…")
}

const (
	minSidebarWidth   = 16
	sidebarContentMin = 24 // cells reserved for the content pane while dragging
	defaultSidebarMin = 28
	defaultSidebarMax = 44
)

// sidebarWidth returns the dragged sidebar width when set, else the default
// auto-computed width/3 clamped to [28,44]. Always clamps to the terminal.
func (m model) sidebarWidth() int {
	if m.sidebarW > 0 {
		return clampSidebarWidth(m.sidebarW, m.width)
	}
	w := m.width / 3
	if w < defaultSidebarMin {
		w = defaultSidebarMin
	}
	if w > defaultSidebarMax {
		w = defaultSidebarMax
	}
	return w
}

func clampSidebarWidth(x, totalWidth int) int {
	maxW := totalWidth - sidebarContentMin
	if maxW < minSidebarWidth {
		maxW = minSidebarWidth
	}
	if x < minSidebarWidth {
		return minSidebarWidth
	}
	if x > maxW {
		return maxW
	}
	return x
}

// renderFooter renders the status line and the contextual key hints.
func (m model) renderFooter() string {
	status := m.status
	glyph := "●"
	style := statusOK
	switch {
	case m.statusErr:
		style = statusBad
	case status == "":
		status = footerGlobalLine()
		style = muted
		glyph = "·"
	}
	if m.loading {
		status = m.spinner.View() + " " + status
	}
	hints := m.contextHints()
	return lipgloss.JoinVertical(lipgloss.Left, style.Render(glyph+" "+status), hints)
}

// contextHints renders the second footer line: the current view's keys, or a
// muted placeholder when the view has none. Line 1 carries the global keys.
func (m model) contextHints() string {
	n := m.selectedNode()
	if n == nil {
		return muted.Render("no actions")
	}
	switch n.kind {
	case kindPlatformRolesGroup:
		return muted.Render("(read-only catalog)")
	}
	rows := viewKeys(n.kind, n)
	if len(rows) == 0 {
		switch n.kind {
		case kindPermissionsGroup:
			return muted.Render("pick a child section")
		default:
			return muted.Render("no actions")
		}
	}
	parts := make([]string, 0, len(rows))
	for _, r := range rows {
		parts = append(parts, keyStyle.Render(r[0])+muted.Render(" "+r[1]))
	}
	joined := strings.Join(parts, muted.Render(" · "))
	return truncateANSI(joined, m.width-1)
}

// renderBusyPopup renders the small wait-wheel popup shown while a
// synchronous remote action runs. Esc dismisses it; the action continues.
func (m model) renderBusyPopup() string {
	var b strings.Builder
	b.WriteString(modalTitleStyle.Render("Working…") + "\n\n")
	b.WriteString(fmt.Sprintf("  %s  %s\n", m.spinner.View(), m.busyLabel))
	if m.busy > 1 {
		fmt.Fprintf(&b, "\n  (+%d more running)\n", m.busy-1)
	}
	b.WriteString("\n" + mutedStyle.Render("esc to dismiss — the work continues in the background") + "\n")
	return modalStyle.Width(min(max(m.width-8, 24), 64)).Render(b.String())
}

// renderRegions renders the region picker overlay.
func (m model) renderRegions() string {
	var b strings.Builder
	b.WriteString(modalTitleStyle.Render("Select region") + "\n")
	b.WriteString(muted.Render("environment: "+valueOr(m.cfg.Environment, "production")) + "\n\n")
	if m.regionsErr != nil {
		b.WriteString(errorTextStyle.Render(fmt.Sprintf("cannot list regions: %v\n", m.regionsErr)))
		b.WriteString("\n")
	} else if len(m.regions) == 0 {
		b.WriteString(emptyStateStyle.Render("No regions in the discovery manifest; you can still clear the selection.\n"))
		b.WriteString("\n")
	}
	const unsetIdx = 0
	unsetLine := func() string {
		switch {
		case m.regionSel == unsetIdx && m.cfg.Region == "":
			return cursorStyle.Render("▸ ") + regionSelected.Render("none — no region selected") + "  " + regionCurrent.Render("(current)") + "\n"
		case m.regionSel == unsetIdx:
			return cursorStyle.Render("▸ ") + regionSelected.Render("none — no region selected") + "\n"
		case m.cfg.Region == "":
			return "  none — no region selected  " + regionCurrent.Render("(current)") + "\n"
		default:
			return "  none — no region selected\n"
		}
	}
	b.WriteString(unsetLine())
	for i, region := range m.regions {
		var line string
		selIdx := i + 1 // row 0 is "unset"
		switch {
		case selIdx == m.regionSel && region == m.cfg.Region:
			line = cursorStyle.Render("▸ ") + regionSelected.Render(region) + "  " + regionCurrent.Render("(current)")
		case selIdx == m.regionSel:
			line = cursorStyle.Render("▸ ") + regionSelected.Render(region)
		case region == m.cfg.Region:
			line = "  " + region + "  " + regionCurrent.Render("(current)")
		default:
			line = "  " + region
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("\n" + mutedStyle.Render("↑↓ move · enter select · esc cancel"))
	return modalStyle.Width(min(max(m.width-4, 24), 60)).Render(b.String())
}

// helpBody renders the scrollable body of the help modal: the global
// bindings plus the keys for the current view, wrapped, as a line slice.
func helpBody(m model) []string {
	modalWidth := min(max(m.width-4, 24), 76)
	const keyCol = 16                    // width of the key column (%-16s)
	const prefix = 2 + keyCol + 1        // "  " + key + trailing space
	descWidth := modalWidth - 6 - prefix // border (1+1) + horizontal padding (2+2), minus the prefix
	if descWidth < 8 {
		descWidth = 8
	}
	indent := strings.Repeat(" ", prefix)
	lines := []string{}
	renderSection := func(title string, rows [][2]string) {
		lines = append(lines, mutedStyle.Render(title))
		for _, row := range rows {
			wrapped := wrapHelpLine(row[1], descWidth)
			lines = append(lines, fmt.Sprintf("  %s %s", keyStyle.Render(fmt.Sprintf("%-16s", row[0])), wrapped[0]))
			for _, cont := range wrapped[1:] {
				lines = append(lines, indent+cont)
			}
		}
		lines = append(lines, "")
	}
	renderSection("Global", globalKeysHelp)
	if n := m.selectedNode(); n != nil {
		if rows := viewKeys(n.kind, n); len(rows) > 0 {
			renderSection(viewTitle(n.kind)+" — this view", rows)
		} else {
			lines = append(lines, mutedStyle.Render(viewTitle(n.kind)+" — no view-specific keys"))
			lines = append(lines, "")
		}
	}
	return lines
}

// helpInnerHeight is the scroll window size for the help modal: the screen
// height minus the modal chrome (rounded border 2 + vertical padding 2 +
// title 1 + the blank line after the title + the scroll indicator/footer).
// When the body fits, the modal is shorter than that bound.
func (m model) helpInnerHeight() int {
	return max(m.height-8, 2)
}

// helpMaxScroll is the largest helpScroll still showing content.
func (m model) helpMaxScroll() int {
	return max(0, len(helpBody(m))-m.helpInnerHeight())
}

// renderHelp renders the key reference overlay: the global bindings (line 1
// of the footer) plus the keys for the current view (line 2 of the footer).
// On short screens the body is clipped and scrollable with ↑↓/pgup/pgdn;
// the footer hint stays pinned to the bottom.
func (m model) renderHelp() string {
	body := helpBody(m)
	inner := m.helpInnerHeight()
	maxScroll := max(0, len(body)-inner)
	scroll := min(max(m.helpScroll, 0), maxScroll)

	modalWidth := min(max(m.width-4, 24), 76)
	var b strings.Builder
	b.WriteString(modalTitleStyle.Render("Keys") + "\n\n")
	visible := body
	if len(visible) > inner {
		visible = visible[scroll : scroll+inner]
	}
	if scroll > 0 {
		b.WriteString(mutedStyle.Render("↑") + "\n")
	}
	for _, line := range visible {
		b.WriteString(line + "\n")
	}
	switch {
	case len(body) > inner && scroll < maxScroll:
		b.WriteString(mutedStyle.Render("↓") + "\n")
		b.WriteString(mutedStyle.Render("↑↓/pgup/pgdn scroll · esc closes"))
	default:
		b.WriteString(mutedStyle.Render("esc closes"))
	}
	return modalStyle.Width(modalWidth).Render(b.String())
}

// wrapHelpLine greedily word-wraps s to width cells, breaking on spaces.
// Words longer than width are kept whole (never split mid-word).
func wrapHelpLine(s string, width int) []string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return []string{""}
	}
	lines := []string{}
	cur := ""
	for _, w := range fields {
		cand := w
		if cur != "" {
			cand = cur + " " + w
		}
		if cur != "" && lipgloss.Width(cand) > width {
			lines = append(lines, cur)
			cur = w
			continue
		}
		cur = cand
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	return lines
}
