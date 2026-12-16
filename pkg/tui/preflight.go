package tui

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"charm.land/lipgloss/v2"

	"github.com/openshift-online/gcp-hcp-ctl/pkg/gcp/services"
	"github.com/openshift-online/gcp-hcp-ctl/pkg/preflight"
)

// preflightMsg carries the result of one in-process preflight run.
type preflightMsg struct {
	gen    int
	report *preflight.Report
	err    error
	// opts is what was actually run, so the UI can offer "run again".
	opts preflight.Options
}

// runPreflightCmd executes the shared preflight engine in-process. The report
// is returned directly (no subprocess/JSON hop), which keeps it the single
// implementation shared with the CLI.
func runPreflightCmd(rt *runtime, opts preflight.Options, gen int) tea.Cmd {
	return func() tea.Msg {
		if strings.TrimSpace(rt.cfg.Project) == "" {
			return preflightMsg{gen: gen, err: fmt.Errorf("project is required (set one first)"), opts: opts}
		}
		clients := preflight.Clients{}
		// Reuse warm ADC-backed clients when they exist; nil fields build on
		// demand from ADC / discovery, exactly like the CLI cold path.
		if rt.api != nil {
			clients.Platform = rt.api
		}
		if c, err := rt.gcpClient(context.Background()); err == nil {
			clients.IAM = c
		}
		if c, err := rt.netClient(context.Background()); err == nil {
			clients.Network = c
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		report, err := preflight.Run(ctx, rt.cfg, opts, io.Discard, clients)
		return preflightMsg{gen: gen, report: report, err: err, opts: opts}
	}
}

// openInstallationPreflightForm runs the preflight engine against a snapshot
// of the installation's live infrastructure: its IAM receipt and network
// config are exported to temp files (same converters as 'E'/'W' and 'cluster
// create from installation'), then the check runs in-process and renders
// inline. Read-only against the project.
func openInstallationPreflightForm(m *model, inst *installation) {
	m.form = newForm("Preflight — installation "+inst.ID, []formField{
		{label: "Version", placeholder: "5.0 (stable major.minor)", value: "5.0", required: true},
		channelField(m.cfg.Environment),
	}, func(values map[string]string) tea.Cmd {
		version := values["Version"]
		opts := preflight.Options{IAMConfigFile: "snapshot", NetworkConfigFile: "snapshot"}
		return tea.Sequence(
			func() tea.Msg { return preflightStartedMsg{} },
			withBusy("checking installation "+inst.ID, installationPreflightCmd(m.rt, inst, version, channelArg(values), opts, m.refreshGen)),
		)
	})
	m.mode = modeForm
}

// installationPreflightCmd exports the installation's IAM/network configs to a
// temp directory, then runs the shared engine against them. The temp files
// are removed when the run finishes; they are inputs to the check only.
func installationPreflightCmd(rt *runtime, inst *installation, version, channel string, opts preflight.Options, gen int) tea.Cmd {
	return func() tea.Msg {
		tmpDir, err := os.MkdirTemp("", "osd-preflight-*")
		if err != nil {
			return preflightMsg{gen: gen, err: fmt.Errorf("temp dir: %w", err), opts: opts}
		}
		defer func() { _ = os.RemoveAll(tmpDir) }()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		iamFile, netFile, err := exportInfraConfigs(ctx, rt, inst, tmpDir, version, channel)
		if err != nil {
			return preflightMsg{gen: gen, err: err, opts: opts}
		}
		opts.IAMConfigFile = iamFile
		opts.NetworkConfigFile = netFile
		clients := preflight.Clients{}
		if rt.api != nil {
			clients.Platform = rt.api
		}
		if c, err := rt.gcpClient(ctx); err == nil {
			clients.IAM = c
		}
		if c, err := rt.netClientFor(ctx, inst.Region); err == nil {
			clients.Network = c
		}
		report, err := preflight.Run(ctx, rt.cfg, opts, io.Discard, clients)
		return preflightMsg{gen: gen, report: report, err: err, opts: opts}
	}
}

// preflightSection renders the preflight block embedded at the bottom of
// panes (Overview and installation views). The block titles itself by what
// the last run actually checked, so it is truthful in both panes; the state
// is shared (one preflightReport slot).
func preflightSection(m model) string {
	title := "Preflight (read-only)"
	if m.preflightRunning || m.preflightErr != nil || m.preflightReport != nil {
		title = "Preflight — project readiness"
		if m.preflightIAMNetwork {
			title = "Preflight — IAM & network wiring (read-only)"
		}
	}
	var b strings.Builder
	b.WriteString(section(title, ""))

	switch {
	case m.preflightRunning:
		b.WriteString(fmt.Sprintf("%s running preflight checks (read-only)…\n", m.spinner.View()))
		b.WriteString(muted.Render("project status · billing · required APIs · quota headroom · service-account and WIF-pool usage\n"))
		return b.String()
	case m.preflightErr != nil:
		b.WriteString(errorInline.Render(fmt.Sprintf("preflight could not complete: %v\n", m.preflightErr)))
		b.WriteString(muted.Render("Fix the context (project/region) and run the check again.\n"))
		return b.String()
	case m.preflightReport == nil:
		b.WriteString(muted.Render("No report yet.\n"))
		return b.String()
	}

	r := m.preflightReport
	b.WriteString(preflightStatusLine(r.Status) + "\n\n")
	b.WriteString(fieldRows([][2]string{
		{"Project", r.Project},
		{"Region", valueOr(m.rt.region, "<unset>")},
	}))
	if r.Identity != nil {
		fmt.Fprintf(&b, "  Identity:   %s (%s)\n", valueOr(r.Identity.Member, r.Identity.Source), valueOr(r.Identity.Type, "unknown type"))
	}
	if r.IdentityWarning != "" {
		fmt.Fprintf(&b, "  %s\n", warningStyle.Render("identity: "+r.IdentityWarning))
	}
	b.WriteString("\n")

	detailMax := max(24, m.contentWidth()-46)
	// Checks at a glance.
	b.WriteString(section("Checks", ""))
	rows := [][]string{}
	for _, check := range r.Checks {
		detail := check.Detail
		if detail == "" && check.Passed {
			detail = passedDetailFallback(check.Name)
		}
		rows = append(rows, []string{check.Name, preflightStatusTag(check.Status, check.Passed), truncateCell(detail, detailMax)})
	}
	b.WriteString(table([]string{"CHECK", "STATUS", "DETAIL"}, rows, m.contentWidth()-6))

	// Readiness details (project, billing, APIs).
	if r.Readiness != nil {
		b.WriteString(section("Required Google Cloud APIs", ""))
		b.WriteString(readinessTable(m, r.Readiness, detailMax))
		if fix := r.Readiness.ServicesFix(); fix != "" {
			b.WriteString("\n")
			b.WriteString(warningStyle.Render("Enable all missing APIs with:") + "\n\n")
			for _, l := range strings.Split(wrapLongLines(fix, max(20, m.contentWidth()-8)), "\n") {
				b.WriteString("    " + l + "\n")
			}
			b.WriteString("\n")
		}
	}

	// Quotas.
	if r.Quotas != nil {
		title := "Compute quota headroom"
		if r.Quotas.Region != "" {
			title += fmt.Sprintf(" (region: %s)", r.Quotas.Region)
		}
		b.WriteString(section(title, ""))
		b.WriteString(quotaTable(m, r.Quotas.Compute, detailMax))
		b.WriteString(section("IAM and DNS usage", ""))
		b.WriteString(quotaTable(m, r.Quotas.Objects, detailMax))
	}

	// IAM verification summary lives in the Checks row already; surface drift count prominently.
	if r.IAM != nil && !r.IAM.InSync {
		fmt.Fprintf(&b, "\n%s\n", errorInline.Render(fmt.Sprintf("IAM drift: %d finding(s) require attention", r.IAM.DriftCount())))
	}
	if r.Permissions != nil && len(r.Permissions.Warnings) > 0 {
		for _, warning := range r.Permissions.Warnings {
			fmt.Fprintf(&b, "%s\n", warningStyle.Render("warning: "+warning))
		}
	}
	b.WriteString("\n")
	return b.String()
}

func readinessTable(m model, report *services.ReadinessReport, detailMax int) string {
	if report == nil {
		return "  " + emptyStateStyle.Render("no data") + "\n"
	}
	rows := [][]string{}
	add := func(c services.ReadinessCheck) {
		rows = append(rows, []string{c.Name, preflightStatusTag(c.Status, c.Status == "OK"), truncateCell(c.Detail, detailMax)})
	}
	add(report.Project)
	add(report.Billing)
	for _, check := range report.Services {
		add(check)
	}
	for _, check := range report.OptionalServices {
		add(check)
	}
	return table([]string{"CHECK", "STATUS", "DETAIL"}, rows, m.contentWidth()-6)
}

func quotaTable(m model, findings []preflight.QuotaFinding, detailMax int) string {
	if len(findings) == 0 {
		return "  " + emptyStateStyle.Render("no data") + "\n"
	}
	rows := [][]string{}
	for _, f := range findings {
		rows = append(rows, []string{f.Name, preflightStatusTag(f.Status, f.Status == "OK"), truncateCell(f.Detail, detailMax)})
	}
	return table([]string{"CHECK", "STATUS", "DETAIL"}, rows, m.contentWidth()-6)
}

func preflightStatusTag(status string, passed bool) string {
	if status == "" {
		if passed {
			return colOKBold("OK")
		}
		return colDangerBold("FAIL")
	}
	switch status {
	case "OK", "PASS":
		return colOKBold(status)
	case "WARN", "SKIP", "INFO":
		return colWarn(status)
	default:
		return colDangerBold(status)
	}
}

func preflightStatusLine(status string) string {
	switch status {
	case "READY":
		return readyStyle.Render("● READY — all required checks passed")
	case "BLOCKED":
		return errorInline.Render("● BLOCKED — at least one required check failed")
	default:
		return warningStyle.Render("● INCOMPLETE — required checks could not be verified")
	}
}

func passedDetailFallback(name string) string {
	switch name {
	case "Existing IAM":
		return "all IAM resources match the contract"
	case "IAM permission support":
		return "all custom-role permissions are supported"
	case "Existing network":
		return "VPC and subnet verified"
	default:
		return ""
	}
}

var (
	colOKBold = func(s string) string {
		return lipgloss.NewStyle().Foreground(lipgloss.Color("28")).Bold(true).Render(s)
	}
	colDangerBold = func(s string) string {
		return lipgloss.NewStyle().Foreground(lipgloss.Color("160")).Bold(true).Render(s)
	}
	colWarn = func(s string) string {
		return lipgloss.NewStyle().Foreground(lipgloss.Color("130")).Bold(true).Render(s)
	}
)

// missingRequiredServices lists the required APIs that are not enabled, in
// report order — the same list ServicesFix renders into the gcloud command.
func missingRequiredServices(r *services.ReadinessReport) []string {
	if r == nil {
		return nil
	}
	names := []string{}
	for _, check := range r.Services {
		if !check.Passed {
			names = append(names, check.Name)
		}
	}
	return names
}
