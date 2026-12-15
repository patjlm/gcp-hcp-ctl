package tui

import (
	"os/exec"
	goruntime "runtime"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// clipboardTool is one system clipboard binary on PATH.
type clipboardTool struct {
	name string
	args []string
}

// clipboardTools lists the platform's native clipboard writers, best first.
func clipboardTools() []clipboardTool {
	switch goruntime.GOOS {
	case "darwin":
		return []clipboardTool{{name: "pbcopy"}}
	case "linux":
		return []clipboardTool{
			{name: "wl-copy"},
			{name: "xclip", args: []string{"-selection", "clipboard"}},
			{name: "xsel", args: []string{"--clipboard", "--input"}},
		}
	case "windows":
		return []clipboardTool{{name: "clip"}}
	default:
		return nil
	}
}

// writeClipboard copies text to the system clipboard via the platform's
// native tool; falls back to OSC 52 (through bubbletea's SetClipboard) when no
// tool is available. Returns a noteMsg describing the outcome.
func writeClipboard(text string) tea.Cmd {
	return func() tea.Msg {
		for _, tool := range clipboardTools() {
			path, err := exec.LookPath(tool.name)
			if err != nil {
				continue
			}
			cmd := exec.Command(path, tool.args...) // #nosec G204 -- fixed binary names
			cmd.Stdin = strings.NewReader(text)
			if err := cmd.Run(); err == nil {
				return noteMsg{"copied to clipboard"}
			}
		}
		// No native tool: emit the OSC 52 sequence via bubbletea, and still
		// surface a note — unlike the tool path we cannot confirm it landed.
		return tea.Batch(
			tea.SetClipboard(text),
			func() tea.Msg { return noteMsg{"copied to clipboard (OSC 52)"} },
		)()
	}
}
