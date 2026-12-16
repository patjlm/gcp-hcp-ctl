package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/charmbracelet/x/ansi"

	gcpv1 "github.com/openshift-online/gecko/platform-api/api/public/v1"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/config"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/infra/iam"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/preflight"
)

// busyStartMsg opens the wait-wheel popup; paired with busyDoneMsg by withBusy.
type busyStartMsg struct{ label string }
type busyDoneMsg struct {
	label string
	inner tea.Msg
}

// withBusy runs a tea.Cmd that calls a remote system (gcloud, gecko, …) behind
// a small wait-wheel popup. The popup opens before the command starts and
// closes when it completes. Esc dismisses the popup; the action continues in
// the background and its result message is still processed. Do not wrap
// background/auto-refresh calls — they must not flash the popup.
func withBusy(label string, cmd tea.Cmd) tea.Cmd {
	return tea.Sequence(
		func() tea.Msg { return busyStartMsg{label: label} },
		func() tea.Msg {
			inner := cmd()
			return busyDoneMsg{label: label, inner: inner}
		},
	)
}

// autoRefreshInterval is how often the per-cluster view refreshes when
// auto-refresh is enabled with the "a" key on a cluster or nodepool page.
const autoRefreshInterval = 10 * time.Second

// autoRefreshTickMsg is the periodic timer that drives the per-cluster
// auto-refresh. It re-arms itself in the Update handler.
type autoRefreshTickMsg struct{}

func autoRefreshTickCmd() tea.Cmd {
	return tea.Tick(autoRefreshInterval, func(time.Time) tea.Msg { return autoRefreshTickMsg{} })
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.vp.SetWidth(m.contentWidth())
		m.vp.SetHeight(m.bodyHeight() - 1) // pane bar occupies one line
		m.execVP.SetWidth(m.execPopupWidth() - 8)
		m.execVP.SetHeight(m.execPopupHeight() - 4)
		m.reclampTreeOffset()
		m.syncContent()
		return m, nil

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		if m.busy > 0 && !m.busyHidden {
			return m, tea.Batch(cmd, m.spinner.Tick)
		}
		return m, cmd

	case busyStartMsg:
		m.busy++
		m.busyLabel = msg.label
		m.busyHidden = false // a new action re-shows the popup
		if m.mode == modeNormal {
			m.mode = modeWait
		}
		return m, m.spinner.Tick

	case busyDoneMsg:
		if m.busy > 0 {
			m.busy--
		}
		if m.busy == 0 {
			m.busyHidden = false
			m.busyLabel = ""
			if m.mode == modeWait {
				m.mode = modeNormal
			}
		}
		if msg.inner != nil {
			return m, func() tea.Msg { return msg.inner }
		}
		return m, nil

	case autoRefreshTickMsg:
		// The user may have toggled auto-refresh off since the tick was
		// scheduled; honor the flag and stop the chain if so.
		if !m.autoRefresh {
			return m, nil
		}
		// Skip overlapping refreshes; the in-flight refresh continues.
		if m.loading {
			return m, autoRefreshTickCmd()
		}
		// Refresh only what the user is looking at; roles, IAM discovery
		// and the rest of the UI are untouched on auto-refresh.
		var cmd tea.Cmd
		n := m.selectedNode()
		switch {
		case n != nil && n.kind == kindCluster:
			cmd = targetedClusterCmd(m.rt, n.cluster.Name, m.refreshGen)
		case n != nil && n.kind == kindNodePool:
			cmd = targetedNodePoolCmd(m.rt, n.nodePool.Name, m.refreshGen)
		default:
			// Not on a cluster or nodepool page; keep the timer alive but
			// do nothing heavy this tick.
			return m, autoRefreshTickCmd()
		}
		m.loading = true
		return m, tea.Batch(cmd, m.spinner.Tick, autoRefreshTickCmd())

	case targetedClusterMsg:
		if msg.gen != m.refreshGen {
			return m, nil
		}
		m.loading = false
		m.lastRefresh = time.Now()
		if msg.cluster != nil {
			m.clusters = replaceClusterByName(m.clusters, msg.cluster)
		}
		if msg.nodePools != nil {
			m.nodePools = replaceClusterPools(m.nodePools, msg.name, msg.nodePools)
			m.poolsByCluster = groupNodePools(m.nodePools)
		}
		if msg.err != nil && isNotFoundError(msg.err) && msg.cluster == nil {
			m.clusters = removeClusterByName(m.clusters, msg.name)
			m.nodePools = removeClusterPools(m.nodePools, msg.name)
			m.poolsByCluster = groupNodePools(m.nodePools)
			m.errs = mergeSectionErrs(m.errs, []string{"api", "nodepools"}, sectionErr{})
			m.rebuildTree()
			m.syncContent()
			return m, m.noteStatus("cluster "+msg.name+" no longer exists; removed", true)
		}
		m.rebuildTree()
		m.syncContent()
		if msg.err != nil {
			return m, m.noteStatus("auto-refresh failed: "+msg.err.Error(), true)
		}
		return m, nil

	case targetedNodePoolMsg:
		if msg.gen != m.refreshGen {
			return m, nil
		}
		m.loading = false
		m.lastRefresh = time.Now()
		if msg.pool != nil {
			m.nodePools = replaceNodePoolByName(m.nodePools, msg.pool)
			m.poolsByCluster = groupNodePools(m.nodePools)
		}
		if msg.err != nil && isNotFoundError(msg.err) && msg.pool == nil {
			m.nodePools = removeNodePoolByName(m.nodePools, msg.name)
			m.poolsByCluster = groupNodePools(m.nodePools)
			m.errs = mergeSectionErrs(m.errs, []string{"nodepools"}, sectionErr{})
			m.rebuildTree()
			m.syncContent()
			return m, m.noteStatus("nodepool "+msg.name+" no longer exists; removed", true)
		}
		m.rebuildTree()
		m.syncContent()
		if msg.err != nil {
			return m, m.noteStatus("auto-refresh failed: "+msg.err.Error(), true)
		}
		return m, nil

	case refreshMsg:
		if msg.gen != m.refreshGen {
			return m, nil
		}
		m.loading = false
		m.lastRefresh = time.Now()
		m.clusters = msg.clusters
		m.nodePools = msg.nodePools
		m.poolsByCluster = groupNodePools(msg.nodePools)
		m.roles = msg.roles
		m.bindings = msg.bindings
		m.platformRoles = msg.platformRoles
		m.installations = msg.installations
		m.regions = msg.regions
		m.regionsErr = msg.regionsErr
		m.discoveryProblems = msg.discoveryProblems
		m.errs = msg.errs
		m.ownership = map[string]*iam.TeardownManifest{}
		m.ownershipErr = map[string]error{}
		m.ownershipInflight = map[string]bool{}
		m.sainfo = map[string][]string{}
		m.sainfoErr = map[string]error{}
		m.netInfo = map[string]netInfoState{}
		m.netInfoErr = map[string]error{}
		m.netInfoInflight = map[string]bool{}
		m.rebuildTree()
		m.syncContent()
		return m, m.maybeLoadInstallationDetails()

	case refreshClustersMsg:
		if msg.gen != m.refreshGen {
			return m, nil
		}
		m.loading = false
		m.lastRefresh = time.Now()
		if msg.clusters != nil {
			m.clusters = msg.clusters
		}
		if msg.nodePools != nil {
			m.nodePools = msg.nodePools
		}
		m.poolsByCluster = groupNodePools(m.nodePools)
		if msg.platformRoles != nil {
			m.platformRoles = msg.platformRoles
		}
		m.errs = mergeSectionErrs(m.errs, []string{"api", "nodepools", "platformroles"}, msg.errs)
		m.rebuildTree()
		m.syncContent()
		if msg.errs["api"] != nil {
			return m, m.noteStatus("refresh: clusters unavailable", true)
		}
		return m, m.noteStatus("clusters refreshed", false)

	case refreshRBACMsg:
		if msg.gen != m.refreshGen {
			return m, nil
		}
		m.loading = false
		m.lastRefresh = time.Now()
		if msg.roles != nil {
			m.roles = msg.roles
		}
		if msg.bindings != nil {
			m.bindings = msg.bindings
		}
		if msg.platformRoles != nil {
			m.platformRoles = msg.platformRoles
		}
		m.errs = mergeSectionErrs(m.errs, []string{"roles", "bindings", "platformroles"}, msg.errs)
		m.rebuildTree()
		m.syncContent()
		if msg.errs["roles"] != nil || msg.errs["bindings"] != nil {
			return m, m.noteStatus("refresh: permission sections unavailable", true)
		}
		return m, m.noteStatus("permissions refreshed", false)

	case refreshInstallationsMsg:
		if msg.gen != m.refreshGen {
			return m, nil
		}
		m.loading = false
		m.lastRefresh = time.Now()
		m.installations = msg.installations
		m.discoveryProblems = msg.problems
		m.rebuildTree()
		m.syncContent()
		return m, m.noteStatus("installations refreshed", false)

	case contextSwitchMsg:
		m.applyContext(msg.project, msg.region)
		return m, tea.Batch(withBusy("switching project context…", refreshCmd(m.rt, m.refreshGen)), m.spinner.Tick)

	case preflightStartedMsg:
		m.preflightRunning = true
		m.loading = true
		return m, m.noteStatus("running preflight…", false)

	case nodepoolLookupMsg:
		// Apply only while the same nodepool form is still open.
		if msg.seq == 0 || msg.seq != m.form.seq || m.mode != modeForm ||
			!strings.HasPrefix(m.form.title, "Create nodepool in ") {
			return m, nil
		}
		notes := []string{}
		for i := range m.form.fields {
			f := &m.form.fields[i]
			switch f.label {
			case "Zone":
				if msg.zoneErr != nil {
					notes = append(notes, "zones: "+msg.zoneErr.Error())
					convertZoneToTextField(f, msg.region, "zone lookup failed (type manually)")
					continue
				}
				if len(msg.zones) == 0 {
					notes = append(notes, "zones: no zones returned")
					convertZoneToTextField(f, msg.region, "no usable zones found (type manually)")
					continue
				}
				f.options = msg.zones
				f.index = 0
			case "Subnet":
				if msg.subnetErr != nil {
					notes = append(notes, "subnets: "+msg.subnetErr.Error())
					f.input.Placeholder = "subnet lookup failed (type manually)"
					continue
				}
				switch len(msg.subnets) {
				case 0:
					f.input.Placeholder = "no subnet found in the cluster VPC"
				case 1:
					f.input.SetValue(msg.subnets[0])
				default:
					f.input.SetSuggestions(msg.subnets)
					f.input.ShowSuggestions = true
					f.input.KeyMap.AcceptSuggestion = key.NewBinding(key.WithKeys("ctrl+y"))
					f.input.Placeholder = "one of: " + strings.Join(msg.subnets, ", ")
				}
				if m.form.subnetOpts != nil {
					*m.form.subnetOpts = msg.subnets
				}
			}
		}
		if len(notes) > 0 {
			return m, m.noteStatus("lookup failed: "+strings.Join(notes, "; ")+" (type manually)", true)
		}
		return m, nil

	case preflightMsg:
		if msg.gen != m.refreshGen {
			return m, nil
		}
		m.loading = false
		m.preflightRunning = false
		m.preflightIAMNetwork = msg.opts.IAMConfigFile != ""
		var cmd tea.Cmd
		if msg.report != nil && msg.err == nil {
			status := msg.report.ComputeStatus()
			cmd = m.noteStatus("preflight: "+status, status != "READY")
		} else if msg.err != nil {
			cmd = m.noteStatus("preflight: "+msg.err.Error(), true)
		} else {
			cmd = m.noteStatus("preflight failed", true)
		}
		m.preflightReport = msg.report
		m.preflightErr = msg.err
		m.syncContent()
		return m, cmd

	case actionMsg:
		m.loading = true
		if msg.err != nil {
			m.loading = false
			m.syncContent()
			return m, tea.Batch(m.spinner.Tick, m.noteStatus(fmt.Sprintf("%s: %v", msg.action, msg.err), true))
		}
		return m, tea.Batch(refreshCmd(m.rt, m.refreshGen), m.noteStatus(msg.action+": done", false))

	case execOpenMsg:
		m.mode = modeExecOutput
		m.execRunning = true
		m.execTitle = msg.title
		m.execLog = nil
		m.execErr = nil
		m.execFollow = true
		m.execVP = viewport.New()
		m.execVP.SetWidth(m.execPopupWidth() - 8)
		m.execVP.SetHeight(m.execPopupHeight() - 4)
		m.execVP.SetContentLines(nil)
		m.execVP.GotoBottom()
		m.loading = true
		return m, tea.Tick(80*time.Millisecond, func(time.Time) tea.Msg { return execTickMsg{} })

	case execTickMsg:
		if lines := m.rt.drainExecLines(); lines != nil {
			m.execLog = append(m.execLog, lines...)
			m.execVP.SetContentLines(m.execLog)
			if m.execFollow {
				m.execVP.GotoBottom()
			}
			m.execVP.SetWidth(m.execPopupWidth() - 8)
			m.execVP.SetHeight(m.execPopupHeight() - 4)
		}
		if m.execRunning {
			return m, tea.Tick(80*time.Millisecond, func(time.Time) tea.Msg { return execTickMsg{} })
		}
		return m, nil

	case execDoneMsg:
		if lines := m.rt.drainExecLines(); lines != nil {
			m.execLog = append(m.execLog, lines...)
			m.execVP.SetContentLines(m.execLog)
			if m.execFollow {
				m.execVP.GotoBottom()
			}
		}
		m.loading = false
		m.execRunning = false
		m.execErr = msg.err
		var note tea.Cmd
		if msg.err != nil {
			note = m.noteStatus(fmt.Sprintf("%s: failed: %v", msg.action, msg.err), true)
		} else {
			note = m.noteStatus(msg.action+": done", false)
		}
		// Keep the popup open so the output can be read at leisure; refresh the
		// underlying lists in the background.
		return m, tea.Batch(refreshCmd(m.rt, m.refreshGen), note)

	case noteMsg:
		return m, m.noteStatus(msg.text, false)

	case statusExpiredMsg:
		if msg.seq == m.statusSeq {
			m.status = ""
			m.statusErr = false
		}
		return m, nil

	case ownershipMsg:
		m.ownershipInflight[msg.id] = false
		var note tea.Cmd
		if msg.err != nil {
			m.ownershipErr[msg.id] = msg.err
			delete(m.ownership, msg.id)
			note = m.noteStatus(fmt.Sprintf("ownership discovery failed: %v", msg.err), true)
		} else {
			m.ownership[msg.id] = msg.manifest
			delete(m.ownershipErr, msg.id)
			note = m.noteStatus("ownership loaded for "+msg.id, false)
		}
		m.syncContent()
		return m, note

	case netInfoMsg:
		m.netInfoInflight[msg.id] = false
		if msg.err != nil {
			m.netInfoErr[msg.id] = msg.err
			delete(m.netInfo, msg.id)
		} else {
			m.netInfo[msg.id] = msg.state
			delete(m.netInfoErr, msg.id)
		}
		m.syncContent()
		return m, nil

	case netStateMsg:
		key := "net/" + msg.id
		var note tea.Cmd
		if msg.err != nil {
			m.sainfoErr[key] = fmt.Errorf("%s: %w", msg.kind, msg.err)
			delete(m.sainfo, key)
			note = m.noteStatus(fmt.Sprintf("network %s failed: %v", msg.kind, msg.err), true)
		} else {
			m.sainfo[key] = msg.lines
			delete(m.sainfoErr, key)
			note = m.noteStatus(fmt.Sprintf("network %s ok", msg.kind), false)
		}
		m.syncContent()
		return m, note

	case tea.MouseWheelMsg:
		return m.handleWheel(msg)

	case tea.MouseClickMsg:
		return m.handleClick(msg)

	case tea.MouseMotionMsg:
		if msg.Button == 0 { // plain hover; no button held
			return m.handleHover(msg)
		}
		return m.handleResizeDrag(msg)

	case tea.MouseReleaseMsg:
		m.resizing = false
		return m, nil

	case tea.PasteMsg:
		return m.handlePaste(msg)

	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

// wheelStep is the row step for the sidebar (content viewport uses the same).
const wheelStep = 3

// cycleDetailView rotates the cluster/nodepool pane between text, yaml and json.
func cycleDetailView(v string) string {
	switch v {
	case "yaml":
		return "json"
	case "json":
		return "text"
	default:
		return "yaml"
	}
}

// handleHover tracks which link the mouse is over so the renderer can
// underline just that one. Hover changes rebuild the content (cheap; only on
// transitions into or out of a link).
func (m model) handleHover(msg tea.MouseMotionMsg) (tea.Model, tea.Cmd) {
	url, ok := m.linkAt(msg.X, msg.Y)
	if !ok {
		url = ""
	}
	if url == m.hoverLink {
		return m, nil
	}
	m.hoverLink = url
	m.syncContent()
	return m, nil
}

// handleResizeDrag resizes the sidebar while the divider is being dragged.
// Cell-motion mouse mode only reports motion while a button is held, so this
// never changes the width outside a drag.
func (m model) handleResizeDrag(msg tea.MouseMotionMsg) (tea.Model, tea.Cmd) {
	if !m.resizing || msg.Button != tea.MouseLeft {
		return m, nil
	}
	m.sidebarW = clampSidebarWidth(msg.X, m.width)
	m.vp.SetWidth(m.contentWidth())
	m.vp.SetHeight(m.bodyHeight() - 1) // pane bar occupies one line
	m.reclampTreeOffset()
	m.syncContent()
	return m, nil
}

// handleWheel routes the mouse wheel to whatever pane is under the cursor.
// Sidebar: move the selection by wheelStep rows (selection-coupled, like
// arrows). Content pane: scroll the viewport. Exec popup: scroll it, and
// follow the tail only while the view sits at the bottom.
func (m model) handleWheel(msg tea.MouseWheelMsg) (tea.Model, tea.Cmd) {
	x := msg.Mouse().X
	up := msg.Button == tea.MouseWheelUp
	switch m.mode {
	case modeExecOutput:
		if up {
			m.execVP.ScrollUp(wheelStep)
		} else {
			m.execVP.ScrollDown(wheelStep)
		}
		m.execFollow = m.execVP.AtBottom()
		return m, nil
	case modeNormal:
	default:
		// Modals and forms ignore the wheel.
		return m, nil
	}
	if x < m.sidebarWidth() {
		if up {
			m.moveSelection(-wheelStep)
		} else {
			m.moveSelection(wheelStep)
		}
		m.syncContent()
		return m, m.maybeLoadInstallationDetails()
	}
	if up {
		m.vp.ScrollUp(wheelStep)
	} else {
		m.vp.ScrollDown(wheelStep)
	}
	return m, nil
}

// handleClick selects the sidebar row under the left-button cursor — expanding
// or collapsing a group — or focuses the content pane when the click lands in
// it. Clicks are ignored while a popup is open.
func (m model) handleClick(msg tea.MouseClickMsg) (tea.Model, tea.Cmd) {
	if msg.Button != tea.MouseLeft || m.mode != modeNormal {
		return m, nil
	}
	// The pane bar strip is the first body row: clicking it focuses the
	// pane it heads, without selecting a row.
	if msg.Y == headerHeight {
		if msg.X >= m.sidebarWidth() {
			m.focus = focusContent
			return m, nil
		}
		m.focus = focusSidebar
		return m, nil
	}
	// The content pane's left border is the draggable divider.
	if msg.X == m.sidebarWidth() {
		m.resizing = true
		m.focus = focusSidebar
		return m, nil
	}
	if msg.X >= m.sidebarWidth() {
		if url, ok := m.linkAt(msg.X, msg.Y); ok {
			return m, linkClipboard(&m, url, msg.Mod.Contains(tea.ModCtrl))
		}
		m.focus = focusContent
		return m, nil
	}
	m.focus = focusSidebar
	rows := walkVisible(m.tree)
	idx := m.treeOffset + (msg.Y - headerHeight - 1)
	if idx < 0 || idx >= len(rows) {
		// Clicked the empty part of the sidebar or the header: just focus it.
		return m, nil
	}
	m.selected = idx
	if n := rows[idx]; n.expand {
		n.open = !n.open
		m.reclampTreeOffset()
	}
	m.syncContent()
	return m, m.maybeLoadInstallationDetails()
}

// handlePaste inserts bracketed-paste text into the focused form field or the
// typed confirmation prompt. Elsewhere there is no text input to paste into.
func (m model) handlePaste(msg tea.PasteMsg) (tea.Model, tea.Cmd) {
	switch m.mode {
	case modeForm:
		if m.form.focus >= 0 && m.form.focus < len(m.form.fields) {
			var cmd tea.Cmd
			m.form.fields[m.form.focus].input, cmd = m.form.fields[m.form.focus].input.Update(msg)
			return m, cmd
		}
		return m, nil
	case modeConfirm:
		if m.confirm.requireTyped != "" {
			m.confirm.typed += msg.Content
		}
		return m, nil
	}
	return m, nil
}

func (m model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch m.mode {
	case modeWait:
		// Only esc dismisses the popup; everything else is ignored while it is up.
		if key == "esc" {
			m.busyHidden = true
			if m.mode == modeWait {
				m.mode = modeNormal
			}
		}
		return m, nil
	case modeHelp:
		switch key {
		case "esc", "?", "enter", "q":
			m.mode = modeNormal
		}
		return m, nil
	case modeExecOutput:
		switch key {
		case "up", "k":
			m.execVP.ScrollUp(1)
			m.execFollow = false
		case "down", "j":
			m.execVP.ScrollDown(1)
			m.execFollow = m.execVP.AtBottom()
		case "pgup", "ctrl+u":
			m.execVP.HalfPageUp()
			m.execFollow = false
		case "pgdown", "ctrl+d":
			m.execVP.HalfPageDown()
			m.execFollow = m.execVP.AtBottom()
		case "home", "g":
			m.execVP.GotoTop()
			m.execFollow = false
		case "end", "G":
			m.execVP.GotoBottom()
			m.execFollow = true
		case "y":
			if len(m.execLog) > 0 {
				return m, writeClipboard(strings.Join(m.execLog, "\n"))
			}
			return m, nil
		case "ctrl+c":
			if m.execRunning {
				m.rt.cancelExec()
				return m, m.noteStatus("cancelling…", false)
			}
			m.closeExec()
		case "esc", "enter", "q":
			if !m.execRunning {
				m.closeExec()
			}
		}
		return m, nil
	case modeRegions:
		switch key {
		case "esc", "q":
			m.mode = modeNormal
		case "up", "k":
			if m.regionSel > 0 {
				m.regionSel--
			}
		case "down", "j":
			if m.regionSel < len(m.regions) { // extra row for "unset" (index 0), regions shifted by 1
				m.regionSel++
			}
		case "enter":
			if m.regionSel == 0 {
				m.mode = modeNormal
				return m, func() tea.Msg { return contextSwitchMsg{project: m.cfg.Project, region: ""} }
			}
			if idx := m.regionSel - 1; idx >= 0 && idx < len(m.regions) {
				region := m.regions[idx]
				m.mode = modeNormal
				return m, func() tea.Msg { return contextSwitchMsg{project: m.cfg.Project, region: region} }
			}
		}
		return m, nil
	case modeConfirm:
		updated, cmd, close := handleConfirmKey(m.confirm, msg)
		m.confirm = updated
		if close {
			m.mode = modeNormal
			if cmd != nil {
				m.loading = true
				return m, tea.Batch(cmd, m.spinner.Tick, m.noteStatus(m.confirm.title+": running…", false))
			}
		}
		return m, cmd
	case modeForm:
		var cmd tea.Cmd
		form, cmd, close := handleFormKey(m.form, msg)
		m.form = form
		if close {
			m.mode = modeNormal
			if cmd != nil {
				m.loading = true
				return m, tea.Batch(cmd, m.spinner.Tick, m.noteStatus("working…", false))
			}
			return m, nil
		}
		return m, cmd
	default:
		return m.handleNormalKey(msg)
	}
}

func (m model) handleNormalKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "?", "f1":
		m.mode = modeHelp
		return m, nil
	case "tab":
		if m.focus == focusSidebar {
			m.focus = focusContent
		} else {
			m.focus = focusSidebar
		}
		return m, nil
	case "r":
		return m.openRegionPicker()
	case "R":
		m.loading = true
		return m, tea.Batch(withBusy("refreshing everything…", refreshCmd(m.rt, m.refreshGen)), m.spinner.Tick, m.noteStatus("refreshing…", false))
	case "F":
		return m, m.refreshView()
	case "p":
		openProjectForm(&m)
		return m, nil
	case "up", "k":
		if m.focus == focusSidebar {
			m.moveSelection(-1)
			m.syncContent()
			return m, m.maybeLoadInstallationDetails()
		}
		m.vp.ScrollUp(1)
		return m, nil
	case "down", "j":
		if m.focus == focusSidebar {
			m.moveSelection(1)
			m.syncContent()
			return m, m.maybeLoadInstallationDetails()
		}
		m.vp.ScrollDown(1)
		return m, nil
	case "pgup", "ctrl+u":
		if m.focus == focusSidebar {
			m.moveSelection(-max(1, m.bodyHeight()/2))
			m.syncContent()
			return m, m.maybeLoadInstallationDetails()
		}
		m.vp.HalfPageUp()
		return m, nil
	case "pgdown", "ctrl+d":
		if m.focus == focusSidebar {
			m.moveSelection(max(1, m.bodyHeight()/2))
			m.syncContent()
			return m, m.maybeLoadInstallationDetails()
		}
		m.vp.HalfPageDown()
		return m, nil
	case "left", "h":
		if m.focus == focusSidebar {
			m.collapseSelected()
			m.syncContent()
			return m, m.maybeLoadInstallationDetails()
		}
		return m, nil
	case "right", "l":
		if m.focus == focusSidebar {
			m.expandSelected()
			m.syncContent()
			return m, m.maybeLoadInstallationDetails()
		}
		return m, nil
	case "home", "g":
		if m.focus == focusSidebar {
			m.selected = 0
			m.reclampTreeOffset()
			m.syncContent()
			return m, m.maybeLoadInstallationDetails()
		}
		m.vp.GotoTop()
		return m, nil
	case "end", "G":
		if m.focus == focusSidebar {
			rows := walkVisible(m.tree)
			m.selected = len(rows) - 1
			m.reclampTreeOffset()
			m.syncContent()
			return m, m.maybeLoadInstallationDetails()
		}
		m.vp.GotoBottom()
		return m, nil
	case "enter":
		n := m.selectedNode()
		if n != nil && n.expand {
			n.open = !n.open
			m.reclampTreeOffset()
			m.syncContent()
		}
		return m, nil
	case "y":
		plain := ansi.Strip(renderContent(m, m.selectedNode()))
		if n := m.selectedNode(); n != nil && m.detailView != "text" && (n.kind == kindCluster || n.kind == kindNodePool) {
			obj := interface{}(n.cluster)
			if n.kind == kindNodePool {
				obj = n.nodePool
			}
			if raw, err := rawObjectView(m, obj); err == nil {
				plain = raw
			}
		}
		return m, writeClipboard(plain)
	}
	return m.handleActionKey(key)
}

// handleActionKey dispatches the context-sensitive keys (e, c, d, …).
func (m model) handleActionKey(key string) (tea.Model, tea.Cmd) {
	n := m.selectedNode()
	if n == nil {
		return m, nil
	}
	switch n.kind {
	case kindOverview:
		if key == "x" {
			return enableAPIsOrNote(&m)
		}
		if key == "P" {
			if m.preflightRunning {
				return m, nil
			}
			return m, tea.Batch(tea.Sequence(func() tea.Msg { return preflightStartedMsg{} }, withBusy("running preflight checks…", runPreflightCmd(m.rt, preflight.Options{}, m.refreshGen))), m.spinner.Tick, m.noteStatus("running preflight…", false))
		}
	case kindClustersGroup:
		if key == "c" {
			openClusterCreateForm(&m)
			return m, nil
		}
	case kindCluster:
		switch key {
		case "a":
			m.autoRefresh = !m.autoRefresh
			if m.autoRefresh {
				return m, tea.Batch(autoRefreshTickCmd(), m.noteStatus("auto-refresh on (10s)", false))
			}
			return m, m.noteStatus("auto-refresh off", false)
		case "v":
			m.detailView = cycleDetailView(m.detailView)
			m.syncContent()
			return m, m.noteStatus("view: "+m.detailView, false)
		case "e":
			openClusterEditor(&m, n.cluster)
		case "n":
			openNodePoolCreateForm(&m, n.cluster)
			return m, nodepoolLookupCmd(m.rt, n.cluster, m.form.seq)
		case "u":
			openClusterUpgradeForm(&m, n.cluster)
		case "U":
			openUpgradePolicyForm(&m, n.cluster)
		case "D":
			openClearUpgradePolicyConfirm(&m, n.cluster)
		case "d":
			openClusterDeleteConfirm(&m, n.cluster)
		default:
			return m, nil
		}
		return m, nil
	case kindNodePool:
		switch key {
		case "a":
			m.autoRefresh = !m.autoRefresh
			if m.autoRefresh {
				return m, tea.Batch(autoRefreshTickCmd(), m.noteStatus("auto-refresh on (10s)", false))
			}
			return m, m.noteStatus("auto-refresh off", false)
		case "v":
			m.detailView = cycleDetailView(m.detailView)
			m.syncContent()
			return m, m.noteStatus("view: "+m.detailView, false)
		case "e":
			openNodePoolEditor(&m, n.nodePool)
		case "d":
			openNodePoolDeleteConfirm(&m, n.nodePool)
		default:
			return m, nil
		}
		return m, nil
	case kindPermissionsGroup:
		return m, nil
	case kindInfra:
		switch key {
		case "i":
			openIAMCreateForm(&m, "")
		case "n":
			openNetworkCreateForm(&m, "")
		}
		return m, nil
	case kindRolesGroup:
		if key == "c" {
			openRoleCreateForm(&m)
		}
		return m, nil
	case kindRole:
		switch key {
		case "c":
			openBindingCreateForm(&m, "Role", n.role.Name)
		case "e":
			openRoleUpdateForm(&m, n.role)
		case "d":
			openRoleDeleteConfirm(&m, n.role)
		}
		return m, nil
	case kindPlatformRole:
		if key == "c" {
			openBindingCreateForm(&m, "PlatformRole", n.pRole.Name)
			return m, nil
		}
		return m, nil
	case kindRoleBindingsGroup:
		if key == "c" {
			openBindingCreateForm(&m, "", "")
		}
		return m, nil
	case kindRoleBinding:
		switch key {
		case "e":
			openBindingUpdateForm(&m, n.binding)
		case "d":
			openBindingDeleteConfirm(&m, n.binding)
		}
		return m, nil
	case kindInstallation:
		switch key {
		case "i":
			if n.inst != nil && !hasInstallationSource(n.inst, "iam:") {
				openIAMCreateForm(&m, n.inst.ID)
			}
		case "n":
			if n.inst != nil && !hasInstallationSource(n.inst, "network:") {
				openNetworkCreateForm(&m, n.inst.ID)
			}
		case "x":
			return enableAPIsOrNote(&m)
		case "P":
			if m.preflightRunning {
				return m, nil
			}
			openInstallationPreflightForm(&m, n.inst)
		case "c":
			openClusterFromInfraForm(&m, n.inst)
		case "E":
			openIAMExportForm(&m, n.inst)
		case "W":
			openNetworkExportForm(&m, n.inst)
		case "I":
			openIAMDestroyConfirm(&m, n.inst)
		case "N":
			openNetworkDestroyConfirm(&m, n.inst)
		case "v":
			// Network verify is direct and fast; IAM verification requires a
			// cluster pinning the contract, run as a suspended subprocess there.
			cmds := []tea.Cmd{withBusy("verifying network "+n.inst.ID, verifyNetworkCmd(m.rt, n.inst.ID, n.inst.Region))}
			if note, args := iamVerifyArgs(n.inst); args == nil {
				cmds = append(cmds, func() tea.Msg { return noteMsg{note} })
			} else {
				cmds = append(cmds, execOsd(m.rt, args...))
			}
			return m, tea.Batch(append(cmds, m.noteStatus("verifying…", false))...)
		}
		return m, nil
	}
	return m, nil
}

// refreshView refreshes only what the current view shows: a targeted reload
// per section, falling back to a full refresh on the overview.
func (m *model) refreshView() tea.Cmd {
	n := m.selectedNode()
	if n == nil {
		return nil
	}
	freshNote := func(s string) tea.Cmd { return m.noteStatus(s, false) }
	switch n.kind {
	case kindOverview:
		return tea.Batch(withBusy("refreshing everything…", refreshCmd(m.rt, m.refreshGen)), m.spinner.Tick, m.noteStatus("refreshing…", false))
	case kindCluster:
		return tea.Batch(withBusy("refreshing "+n.cluster.Name+"…", targetedClusterCmd(m.rt, n.cluster.Name, m.refreshGen)), m.spinner.Tick)
	case kindNodePool:
		return tea.Batch(withBusy("refreshing "+n.nodePool.Name+"…", targetedNodePoolCmd(m.rt, n.nodePool.Name, m.refreshGen)), m.spinner.Tick)
	case kindClustersGroup:
		return tea.Batch(withBusy("refreshing clusters…", refreshClustersCmd(m.rt, m.refreshGen)), m.spinner.Tick)
	case kindPermissionsGroup, kindPlatformGroup, kindRolesGroup, kindRole, kindRoleBindingsGroup, kindRoleBinding, kindPlatformRolesGroup, kindPlatformRole:
		return tea.Batch(withBusy("refreshing permissions…", refreshRBACCmd(m.rt, m.refreshGen)), m.spinner.Tick)
	case kindInfra, kindInstallation:
		if n.inst != nil {
			id := n.inst.ID
			delete(m.ownership, id)
			delete(m.ownershipErr, id)
			delete(m.netInfo, id)
			delete(m.netInfoErr, id)
			m.ownershipInflight[id] = false
			m.netInfoInflight[id] = false
		}
		return tea.Batch(withBusy("refreshing installations…", refreshInstallationsCmd(m.rt, m.clusters, m.refreshGen)), m.spinner.Tick, freshNote("installations refreshed"), m.maybeLoadInstallationDetails())
	default:
		return nil
	}
}

// expandSelected opens the selected expandable row, or moves the selection
// to its first child when it is already open.
func (m *model) expandSelected() {
	n := m.selectedNode()
	if n == nil || !n.expand {
		return
	}
	if !n.open {
		n.open = true
		return
	}
	rows := walkVisible(m.tree)
	for i, row := range rows {
		if row == n && i+1 < len(rows) {
			m.selected = i + 1
			m.reclampTreeOffset()
			return
		}
	}
}

// collapseSelected collapses the selected expandable row; otherwise the
// selection jumps to the nearest expandable ancestor.
func (m *model) collapseSelected() {
	n := m.selectedNode()
	if n == nil {
		return
	}
	if n.expand && n.open {
		n.open = false
		return
	}
	anc := expandableAncestorOf(m.tree, n)
	if anc == nil {
		return
	}
	rows := walkVisible(m.tree)
	for i, row := range rows {
		if row == anc {
			m.selected = i
			m.reclampTreeOffset()
			return
		}
	}
}

func (m *model) moveSelection(delta int) {
	rows := walkVisible(m.tree)
	if len(rows) == 0 {
		return
	}
	m.selected += delta
	if m.selected < 0 {
		m.selected = 0
	}
	if m.selected >= len(rows) {
		m.selected = len(rows) - 1
	}
	m.reclampTreeOffset()
}

// maybeLoadNetInfo fires a background subnet lookup for the selected
// installation when its details are neither cached, errored nor in flight.
func (m *model) maybeLoadNetInfo() tea.Cmd {
	n := m.selectedNode()
	if n == nil || n.kind != kindInstallation || n.inst == nil {
		return nil
	}
	id := n.inst.ID
	if _, ok := m.netInfo[id]; ok {
		return nil
	}
	if _, ok := m.netInfoErr[id]; ok {
		return nil
	}
	if m.netInfoInflight[id] {
		return nil
	}
	m.netInfoInflight[id] = true
	return netInfoCmd(m.rt, id, n.inst.Region)
}

// maybeLoadInstallationDetails fires background loads for both live halves
// of the selected installation (ownership manifest and subnet info).
func (m *model) maybeLoadInstallationDetails() tea.Cmd {
	own := m.maybeLoadOwnership()
	net := m.maybeLoadNetInfo()
	switch {
	case own != nil && net != nil:
		return tea.Batch(own, net)
	case own != nil:
		return own
	default:
		return net
	}
}

// maybeLoadOwnership fires a background DiscoverTeardown for the selected
// installation when its manifest is neither cached, errored nor in flight.
// The result lands as ownershipMsg; nothing blocks the UI.
func (m *model) maybeLoadOwnership() tea.Cmd {
	n := m.selectedNode()
	if n == nil || n.kind != kindInstallation || n.inst == nil {
		return nil
	}
	id := n.inst.ID
	if _, ok := m.ownership[id]; ok {
		return nil
	}
	if _, ok := m.ownershipErr[id]; ok {
		return nil
	}
	if m.ownershipInflight[id] {
		return nil
	}
	m.ownershipInflight[id] = true
	return tea.Batch(m.noteStatus("discovering ownership…", false), loadOwnershipCmd(m.rt, id))
}

// syncContent re-renders the detail panel and restores scroll position bounds.
func (m *model) syncContent() {
	content := renderContent(*m, m.selectedNode())
	m.links = computeLinks(content)
	m.vp.SetContent(content)
}

func (m model) contentWidth() int {
	w := m.width - m.sidebarWidth() - 3
	if w < 20 {
		w = 20
	}
	return w
}

// View renders the whole screen.
func (m model) View() tea.View {
	if m.width == 0 {
		v := tea.NewView(m.spinner.View() + " loading…")
		v.AltScreen = true
		return v
	}
	header := m.renderHeader()

	body := lipgloss.JoinHorizontal(lipgloss.Top, m.renderSidebar(), m.renderContentPane())
	footer := m.renderFooter()
	screen := lipgloss.JoinVertical(lipgloss.Left, header, body, footer)

	switch m.mode {
	case modeWait:
		return altView(overlay(m.renderBusyPopup(), m.width, m.height), m.windowTitle())
	case modeHelp:
		return altView(overlay(m.renderHelp(), m.width, m.height), m.windowTitle())
	case modeConfirm:
		return altView(overlay(m.confirm.view(m.width), m.width, m.height), m.windowTitle())
	case modeForm:
		return altView(overlay(m.form.view(m.width), m.width, m.height), m.windowTitle())
	case modeRegions:
		return altView(overlay(m.renderRegions(), m.width, m.height), m.windowTitle())
	case modeExecOutput:
		return altView(overlay(m.renderExecPopup(), m.width, m.height), m.windowTitle())
	}
	return altView(screen, m.windowTitle())
}

func altView(content string, title string) tea.View {
	v := tea.NewView(content)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeAllMotion // hover detection needs motion without a button held
	v.WindowTitle = title
	return v
}

// windowTitle names the terminal window: environment (non-production only),
// project and region. Kept in sync with the header by construction.
func (m model) windowTitle() string {
	t := "osd"
	if env := strings.TrimSpace(m.cfg.Environment); env != "" && !config.IsProductionEnvironment(env) {
		t += " (" + env + ")"
	}
	return fmt.Sprintf("%s | (p)roject:%s - (r)egion:%s", t, valueOr(m.cfg.Project, "<none>"), valueOr(m.cfg.Region, "<none>"))
}

func (m model) renderContentPane() string {
	inner := m.vp.View()
	pane := lipgloss.NewStyle().
		Width(m.contentWidth()).
		Height(m.bodyHeight()-1).
		BorderLeft(true).
		BorderStyle(lipgloss.NormalBorder()).
		BorderForeground(lipgloss.Color("240")).
		Padding(0, 1).
		Render(inner)
	bar := paneLine(m.focus == focusContent, m.contentWidth())
	return lipgloss.JoinVertical(lipgloss.Left, bar, pane)
}

func overlay(modal string, width, height int) string {
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, modal)
}

// statusExpiredMsg fires after the transient-status TTL; the handler clears
// the status only if no newer status was set in the meantime.
type statusExpiredMsg struct{ seq int }

const statusTTL = 5 * time.Second

// noteStatus sets a transient status that fades after the TTL. The newest
// status wins; stale expiry ticks are ignored.
func (m *model) noteStatus(s string, isErr bool) tea.Cmd {
	m.status = s
	m.statusErr = isErr
	m.statusSeq++
	seq := m.statusSeq
	return tea.Tick(statusTTL, func(time.Time) tea.Msg { return statusExpiredMsg{seq} })
}

// preflightStartedMsg marks the start of an engine run so the panel can switch to a progress state.
type preflightStartedMsg struct{}

// noteMsg surfaces a one-line note in the status bar (e.g. verification skipped).
type noteMsg struct{ text string }

// contextSwitchMsg requests a context switch (project/region) with a full reload.
type contextSwitchMsg struct {
	project string
	region  string
}

// applyContext switches project/region in the runtime and drops the cached
// state; the caller schedules the reload.
func (m *model) applyContext(project, region string) {
	m.refreshGen++
	m.rt.setContext(project, region)
	m.clusters = nil
	m.nodePools = nil
	m.poolsByCluster = map[string][]*gcpv1.NodePool{}
	m.roles = nil
	m.bindings = nil
	m.platformRoles = nil
	m.installations = nil
	m.sainfo = map[string][]string{}
	m.sainfoErr = map[string]error{}
	m.ownership = map[string]*iam.TeardownManifest{}
	m.ownershipErr = map[string]error{}
	m.ownershipInflight = map[string]bool{}
	m.netInfo = map[string]netInfoState{}
	m.netInfoErr = map[string]error{}
	m.netInfoInflight = map[string]bool{}
	m.errs = sectionErr{}
	m.discoveryProblems = nil
	m.preflightReport = nil
	m.preflightErr = nil
	m.preflightIAMNetwork = false
	m.loading = true
	m.status = fmt.Sprintf("context: project %q · region %q", project, region)
	m.statusErr = false
	m.statusSeq++
	m.rebuildTree()
	m.syncContent()
}

// openRegionPicker opens the manifest-backed region picker, or explains why not.
func (m model) openRegionPicker() (tea.Model, tea.Cmd) {
	// Always open: the "unset" row must be selectable even when regions cannot be listed.
	// Region row 0 is "unset"; known regions follow at indexes 1..N.
	m.regionSel = 0
	if m.cfg.Region != "" {
		for i, r := range m.regions {
			if r == m.cfg.Region {
				m.regionSel = i + 1
				break
			}
		}
	}
	m.mode = modeRegions
	return m, nil
}

// enableAPIsOrNote opens the API-enable confirmation when the last preflight
// report found disabled required services; otherwise reports why not.
func enableAPIsOrNote(m *model) (tea.Model, tea.Cmd) {
	if m.preflightRunning {
		return *m, nil
	}
	r := m.preflightReport
	if r == nil || r.Readiness == nil {
		return *m, m.noteStatus("no readiness data — press P to run preflight first", true)
	}
	names := missingRequiredServices(r.Readiness)
	if len(names) == 0 {
		return *m, m.noteStatus("required APIs already enabled", false)
	}
	openEnableAPIsConfirm(m, names)
	return *m, nil
}
