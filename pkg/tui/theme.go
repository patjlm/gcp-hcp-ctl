package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
)

// Theme: monochrome-elegant so it reads on any terminal background. Emphasis
// comes from bold and reverse video instead of fixed foreground colors; only
// status colors are absolute (green/yellow/red read everywhere).
var (
	headerStyle = lipgloss.NewStyle().Bold(true).Reverse(true)

	paneBarActiveStyle   = lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("214")).Foreground(lipgloss.Color("232"))
	paneBarInactiveStyle = lipgloss.NewStyle().Faint(true)

	sidebarStyle = lipgloss.NewStyle().Padding(0, 1)

	selectedRowStyle = lipgloss.NewStyle().Bold(true).Reverse(true)
	groupRowStyle    = lipgloss.NewStyle().Bold(true)
	leafRowStyle     = lipgloss.NewStyle()
	badgeStyle       = lipgloss.NewStyle().Faint(true)
	muted            = lipgloss.NewStyle().Faint(true)

	keyStyle = lipgloss.NewStyle().Bold(true)

	underlineStyle = lipgloss.NewStyle().Underline(true)
	statusOK       = lipgloss.NewStyle().Foreground(lipgloss.Color("28"))
	statusBad      = lipgloss.NewStyle().Foreground(lipgloss.Color("160"))
	statusWarn     = lipgloss.NewStyle().Foreground(lipgloss.Color("130"))

	sectionStyle = lipgloss.NewStyle().Bold(true)
	fieldLabel   = lipgloss.NewStyle().Faint(true)
	fieldValue   = lipgloss.NewStyle()

	readyStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("28")).Bold(true)
	warningStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("130")).Bold(true)
	errorInline  = lipgloss.NewStyle().Foreground(lipgloss.Color("160"))

	emptyStateStyle = lipgloss.NewStyle().Faint(true).Italic(true)

	modalStyle        = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(1, 2)
	modalTitleStyle   = lipgloss.NewStyle().Bold(true).Reverse(true).Padding(0, 1)
	confirmTitleStyle = modalTitleStyle
	confirmTypedStyle = lipgloss.NewStyle().Underline(true)
	errorTextStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("160"))
	mutedStyle        = lipgloss.NewStyle().Faint(true)

	cursorStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("130"))
	regionSelected = lipgloss.NewStyle().Bold(true)
	regionCurrent  = lipgloss.NewStyle().Faint(true)
)

// statusStyle colors a derived status phase.
func statusStyle(status string) lipgloss.Style {
	switch strings.ToLower(status) {
	case "ready":
		return lipgloss.NewStyle().Foreground(lipgloss.Color("28")).Bold(true)
	case "progressing", "pending":
		return lipgloss.NewStyle().Foreground(lipgloss.Color("130")).Bold(true)
	case "degraded", "deleting":
		return lipgloss.NewStyle().Foreground(lipgloss.Color("160")).Bold(true)
	default:
		return lipgloss.NewStyle().Faint(true)
	}
}

// conditionStatusStyle colors a metav1 condition status.
func conditionStatusStyle(status string) lipgloss.Style {
	switch status {
	case "True":
		return lipgloss.NewStyle().Foreground(lipgloss.Color("28"))
	case "False":
		return lipgloss.NewStyle().Foreground(lipgloss.Color("160"))
	default:
		return lipgloss.NewStyle().Foreground(lipgloss.Color("130"))
	}
}
