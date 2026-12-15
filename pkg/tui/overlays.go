package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
)

// confirmState is a modal asking for yes/no or a typed confirmation.
type confirmState struct {
	title        string
	body         []string
	requireTyped string // if non-empty, the user must type this exactly
	typed        string
	yesLabel     string
	action       tea.Cmd
}

func (c confirmState) view(width int) string {
	var b strings.Builder
	b.WriteString(confirmTitleStyle.Render(c.title) + "\n\n")
	for _, line := range c.body {
		b.WriteString(line + "\n")
	}
	if c.requireTyped != "" {
		fmt.Fprintf(&b, "\nType %q to confirm; anything else cancels.\n", c.requireTyped)
		b.WriteString(confirmTypedStyle.Render(c.typed) + "\n")
	} else {
		b.WriteString("\n[y] confirm   [n/esc] cancel\n")
	}
	return modalStyle.Width(min(width-4, 72)).Render(b.String())
}

func (c confirmState) ready() bool {
	if c.requireTyped == "" {
		return true
	}
	return c.typed == c.requireTyped
}

// formField is one labelled text input in a modal form. With select set, it
// renders a scrollable option list instead of a text input and up/down cycles
// options; options[0] is the empty ("(none)") choice and maps to "".
type formField struct {
	hidden      bool // internal: dropped by newForm (e.g. the channel dropdown on production)
	label       string
	placeholder string
	value       string // prefills the input; empty means unset
	input       textinput.Model
	required    bool
	validate    func(string) error
	choice      bool
	options     []string
	index       int // selected option for choice fields
}

// formState is a multi-field modal form.
type formState struct {
	title  string
	fields []formField
	focus  int
	err    string
	submit func(values map[string]string) tea.Cmd
	seq    int // assigned by the caller that needs to correlate async lookups
	// subnetOpts is a shared pointer written once the async lookup completes;
	// the field validator reads through it. The zone field is a dropdown
	// whose options the lookup fills directly.
	subnetOpts *[]string
	hint       string // extra muted line under the form (e.g. suggestion keys)
}

func newForm(title string, fields []formField, submit func(map[string]string) tea.Cmd) formState {
	// Drop internal hidden markers before building the form.
	kept := make([]formField, 0, len(fields))
	for _, field := range fields {
		if field.hidden {
			continue
		}
		kept = append(kept, field)
	}
	fields = kept
	for i := range fields {
		if fields[i].choice {
			if len(fields[i].options) == 0 {
				fields[i].options = []string{""}
			}
			if fields[i].index < 0 || fields[i].index >= len(fields[i].options) {
				fields[i].index = 0
			}
			continue
		}
		input := textinput.New()
		input.Prompt = ""
		input.Placeholder = fields[i].placeholder
		input.CharLimit = 512
		if fields[i].value != "" {
			input.SetValue(fields[i].value)
		}
		if i == 0 {
			input.Focus()
		}
		fields[i].input = input
	}
	// Focus the first text input; when the form leads with a select, leave
	// focus at index 0 so the select is usable immediately.
	form := formState{title: title, fields: fields, submit: submit}
	form.focusOnFirstVisible(&form)
	return form
}

// focusOnFirstVisible focuses the first field (text inputs get the cursor).
// Select fields need no focus target, only index navigation.
func (f *formState) focusOnFirstVisible(form *formState) {
	for i := range form.fields {
		form.fields[i].input.Blur()
	}
	for i := range form.fields {
		if !form.fields[i].choice {
			form.fields[i].input.Focus()
			return
		}
	}
}

// fieldsHasChoice reports whether any field is a dropdown.
func (f formState) fieldsHasChoice() bool {
	for _, field := range f.fields {
		if field.choice {
			return true
		}
	}
	return false
}

// selectHint renders the selected option marker; used by the view.
func renderSelectOptions(f formState, field formField, width int) []string {
	maxVisible := 6
	opts := field.options
	start := 0
	if len(opts) > maxVisible {
		start = field.index - maxVisible/2
		if start < 0 {
			start = 0
		}
		if start+maxVisible > len(opts) {
			start = len(opts) - maxVisible
		}
	}
	out := []string{}
	if start > 0 {
		out = append(out, fmt.Sprintf("    ↑ %d more", start))
	}
	for i := start; i < start+maxVisible && i < len(opts); i++ {
		marker := "    "
		text := opts[i]
		if text == "" {
			text = "(none)"
		}
		if i == field.index {
			out = append(out, "  ▸ "+keyStyle.Render(text))
		} else {
			out = append(out, marker+muted.Render(text))
		}
	}
	shown := start + maxVisible
	if shown > len(opts) {
		shown = len(opts)
	}
	if shown < len(opts) {
		out = append(out, fmt.Sprintf("    ↓ %d more", len(opts)-shown))
	}
	_ = width
	return out
}

func (f formState) values() map[string]string {
	out := map[string]string{}
	for _, field := range f.fields {
		if field.choice {
			if field.index >= 0 && field.index < len(field.options) {
				out[field.label] = field.options[field.index]
			} else {
				out[field.label] = ""
			}
			continue
		}
		out[field.label] = strings.TrimSpace(field.input.Value())
	}
	return out
}

// validateAll checks every field; returns the first error message.
func (f *formState) validateAll() string {
	for _, field := range f.fields {
		if field.choice {
			continue // selection is always a real value (or "" for none)
		}
		value := strings.TrimSpace(field.input.Value())
		if field.required && value == "" {
			return field.label + " is required"
		}
		if value != "" && field.validate != nil {
			if err := field.validate(value); err != nil {
				return err.Error()
			}
		}
	}
	return ""
}

func (f formState) view(width int) string {
	var b strings.Builder
	b.WriteString(confirmTitleStyle.Render(f.title) + "\n\n")
	for i, field := range f.fields {
		marker := "  "
		if i == f.focus {
			marker = "▸ "
		}
		required := ""
		if field.required {
			required = " *"
		}
		b.WriteString(fmt.Sprintf("%s%s%s\n", marker, field.label, required))
		if field.choice {
			for _, line := range renderSelectOptions(f, field, 0) {
				b.WriteString(line + "\n")
			}
			b.WriteString("\n")
			continue
		}
		b.WriteString("    " + field.input.View() + "\n\n")
	}
	if f.err != "" {
		b.WriteString(errorTextStyle.Render("error: "+f.err) + "\n\n")
	}
	if f.fieldsHasChoice() {
		b.WriteString(mutedStyle.Render("up/down pick an option · tab moves · enter next (last field submits) · esc cancel"))
		if f.hint != "" {
			b.WriteString("\n" + mutedStyle.Render(f.hint))
		}
		return modalStyle.Width(min(width-4, 76)).Render(b.String())
	}
	b.WriteString(mutedStyle.Render("tab/shift-tab move · enter next (last field submits) · esc cancel"))
	if f.hint != "" {
		b.WriteString("\n" + mutedStyle.Render(f.hint))
	}
	return modalStyle.Width(min(width-4, 76)).Render(b.String())
}

// handleFormKey processes keys while a form is open; returns updated state and command.
func handleFormKey(f formState, msg tea.KeyPressMsg) (formState, tea.Cmd, bool) {
	switch msg.String() {
	case "esc", "ctrl+c":
		return f, nil, true
	case "tab":
		f.focus = (f.focus + 1) % len(f.fields)
		focusFormInput(&f)
		return f, nil, false
	case "shift+tab":
		f.focus = (f.focus - 1 + len(f.fields)) % len(f.fields)
		focusFormInput(&f)
		return f, nil, false
	case "up", "down":
		cur := &f.fields[f.focus]
		if cur.choice {
			n := len(cur.options)
			if n == 0 {
				return f, nil, false
			}
			if msg.String() == "up" {
				cur.index = (cur.index - 1 + n) % n
			} else {
				cur.index = (cur.index + 1) % n
			}
			return f, nil, false
		}
		if msg.String() == "up" {
			f.focus = (f.focus - 1 + len(f.fields)) % len(f.fields)
		} else {
			f.focus = (f.focus + 1) % len(f.fields)
		}
		focusFormInput(&f)
		return f, nil, false
	case "enter":
		if f.focus < len(f.fields)-1 {
			f.focus++
			focusFormInput(&f)
			return f, nil, false
		}
		if errText := f.validateAll(); errText != "" {
			f.err = errText
			return f, nil, false
		}
		return f, f.submit(f.values()), true
	}
	cur := &f.fields[f.focus]
	if cur.choice {
		return f, nil, false // no text input to type into
	}
	var cmd tea.Cmd
	cur.input, cmd = cur.input.Update(msg)
	return f, cmd, false
}

func focusFormInput(f *formState) {
	for i := range f.fields {
		if f.fields[i].choice {
			continue
		}
		if i == f.focus {
			f.fields[i].input.Focus()
		} else {
			f.fields[i].input.Blur()
		}
	}
	f.err = ""
}

// handleConfirmKey processes keys while a confirm modal is open.
func handleConfirmKey(c confirmState, msg tea.KeyPressMsg) (confirmState, tea.Cmd, bool) {
	if c.requireTyped != "" {
		switch msg.String() {
		case "esc", "ctrl+c":
			return c, nil, true
		case "enter":
			if c.ready() {
				return c, c.action, true
			}
			return c, nil, false
		case "backspace":
			if len(c.typed) > 0 {
				c.typed = c.typed[:len(c.typed)-1]
			}
			return c, nil, false
		default:
			if msg.Text != "" {
				c.typed += msg.Text
			}
			return c, nil, false
		}
	}
	switch msg.String() {
	case "y", "Y":
		return c, c.action, true
	case "n", "N", "esc", "ctrl+c":
		return c, nil, true
	}
	return c, nil, false
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
