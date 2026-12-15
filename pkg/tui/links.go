package tui

import (
	"fmt"
	"os/exec"
	"regexp"
	goruntime "runtime"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/charmbracelet/x/ansi"
)

// linkPlacement is one URL occurrence in the rendered content, in content
// coordinates: the index of the line it appears on and the cell range [x0,x1).
// The viewport maps screen cells onto content cells via its offsets, so
// placements stay valid while the view scrolls.
type linkPlacement struct {
	line   int
	x0, x1 int
	url    string
}

var urlPattern = regexp.MustCompile(`https?://[^\s<>"')\]]+`)

// computeLinks scans rendered content for URLs. ANSI escape sequences are
// stripped before scanning; cell columns are computed on the plain text.
func computeLinks(content string) []linkPlacement {
	var out []linkPlacement
	for li, raw := range strings.Split(content, "\n") {
		plain := ansi.Strip(raw)
		for _, match := range urlPattern.FindAllStringSubmatchIndex(plain, -1) {
			u := plain[match[0]:match[1]]
			trimmed := strings.TrimRight(u, ".,;:)]\">'")
			start := ansi.StringWidth(plain[:match[0]])
			out = append(out, linkPlacement{line: li, x0: start, x1: start + ansi.StringWidth(trimmed), url: trimmed})
		}
	}
	return out
}

// linkAt maps a screen coordinate to a link, if any, accounting for the
// viewport's scroll offsets. Returns ok=false anywhere off-link.
func (m model) linkAt(x, y int) (string, bool) {
	if y <= headerHeight || y >= headerHeight+m.bodyHeight() {
		return "", false
	}
	line := m.vp.YOffset() + (y - headerHeight - 1)  // pane bar is one line
	col := x - m.sidebarWidth() - 2 + m.vp.XOffset() // border (1) + padding (1)
	if col < 0 {
		return "", false
	}
	for _, l := range m.links {
		if l.line == line && col >= l.x0 && col < l.x1 {
			return l.url, true
		}
	}
	return "", false
}

// openURLCmd opens the URL in the system browser, detached. Failures surface
// as a note rather than a crash; the command never waits for the browser.
func openURLCmd(url string) tea.Cmd {
	return func() tea.Msg {
		opener, args := "", []string{}
		switch goruntime.GOOS {
		case "darwin":
			opener, args = "open", []string{url}
		case "windows":
			opener, args = "rundll32", []string{"url.dll,FileProtocolHandler", url}
		default:
			opener, args = "xdg-open", []string{url}
		}
		if opener == "" {
			return noteMsg{fmt.Sprintf("no browser opener on %s; copy the link instead", goruntime.GOOS)}
		}
		cmd := exec.Command(opener, args...) // #nosec G204 -- fixed binary, URL is the only argument
		if err := cmd.Start(); err != nil {
			return noteMsg{fmt.Sprintf("cannot open browser: %v", err)}
		}
		return noteMsg{"opened " + url + " in your browser"}
	}
}

// linkClipboard returns the click action for a clicked link: ctrl copies the
// URL, a plain click opens it. Both are confined to this process — nothing
// leaves it except the system browser or the system clipboard.
func linkClipboard(m *model, url string, ctrl bool) tea.Cmd {
	if ctrl {
		return writeClipboard(url)
	}
	return tea.Batch(openURLCmd(url), m.noteStatus("opening "+url+" …", false))
}
