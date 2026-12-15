package tui

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// execOsd runs the osd binary with output captured into the TUI: the child
// does not get the terminal. Lines stream live into a blocking, scrollable
// overlay instead of suspending the program. All current child flows are
// non-interactive when given their skip flags (--yes/--confirm), which is
// how the TUI invokes them.
func execOsd(rt *runtime, args ...string) tea.Cmd {
	title := "osd " + strings.Join(args, " ")
	full := append([]string{osdBinary()}, rt.subprocessArgs(args...)...)
	return tea.Sequence(func() tea.Msg { return execOpenMsg{title: title} }, streamExec(rt, title, full))
}

// execCmd runs an arbitrary binary with output streaming into the overlay.
func execCmd(rt *runtime, title, name string, args ...string) tea.Cmd {
	full := append([]string{name}, args...)
	return tea.Sequence(func() tea.Msg { return execOpenMsg{title: title} }, streamExec(rt, title, full))
}

// execOpenMsg opens the output overlay before the child starts.
type execOpenMsg struct{ title string }

// execTickMsg is the flush ticker for buffered child output.
type execTickMsg struct{}

// execDoneMsg reports the child exited; err is nil on exit code 0.
type execDoneMsg struct {
	action string
	err    error
}

// closeExec leaves the overlay and returns to the normal TUI.
func (m *model) closeExec() {
	m.mode = modeNormal
	m.syncContent()
}

func (m *model) execPopupWidth() int {
	w := m.width - 6
	if w > 148 {
		w = 148
	}
	if w < 40 {
		w = max(24, m.width-2)
	}
	return w
}

func (m *model) execPopupHeight() int {
	h := m.bodyHeight() - 4
	if h < 5 {
		h = 5
	}
	return h
}

// renderExecPopup composes the blocking output overlay.
func (m model) renderExecPopup() string {
	width := m.execPopupWidth()

	status := statusWarn.Render("working…")
	switch {
	case !m.execRunning && m.execErr == nil:
		status = statusOK.Render("done")
	case !m.execRunning && m.execErr != nil:
		status = statusBad.Render("failed")
	}

	title := modalTitleStyle.Render(m.execTitle) + muted.Render("  "+status)
	body := m.execVP.View()

	footer := muted.Render("↑/↓ scroll · pgup/pgdn · g/G top/bottom · y copy output · ctrl+c cancel (while running) · enter/esc/q close (when done)")

	modal := lipgloss.JoinVertical(lipgloss.Left, title, body, footer)
	return modalStyle.Width(width).Render(modal)
}

// streamExec runs full (binary + args) with output captured into the TUI.
// Shared by execOsd and the combined cluster-create flow.
func streamExec(rt *runtime, title string, full []string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithCancel(context.Background())
		rt.mu.Lock()
		rt.execCancel = cancel
		rt.mu.Unlock()
		defer func() {
			rt.mu.Lock()
			rt.execCancel = nil
			rt.mu.Unlock()
		}()

		cmd := exec.CommandContext(ctx, full[0], full[1:]...) // #nosec G204 -- os.Executable() output, no shell
		cmd.Stdin = nil                                       // EOF; none of our flows read stdin
		pr, pw, err := os.Pipe()
		if err != nil {
			return execDoneMsg{action: title, err: err}
		}
		cmd.Stdout = pw
		cmd.Stderr = pw
		if err := cmd.Start(); err != nil {
			_ = pw.Close()
			_ = pr.Close()
			return execDoneMsg{action: title, err: err}
		}
		_ = pw.Close()

		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		drained := make(chan struct{})
		go func() {
			defer close(drained)
			for scanner.Scan() {
				rt.pushExecLine(scanner.Text())
			}
		}()
		waitErr := cmd.Wait()
		<-drained
		_ = pr.Close()
		if waitErr != nil {
			if errors.Is(waitErr, context.Canceled) {
				waitErr = fmt.Errorf("cancelled by user")
			}
			return execDoneMsg{action: title, err: waitErr}
		}
		return execDoneMsg{action: title}
	}
}
