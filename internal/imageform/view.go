package imageform

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/asc/sax/internal/agentimage"
)

var (
	titleStyle  = lipgloss.NewStyle().Bold(true)
	cursorStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	noteStyle   = lipgloss.NewStyle().Faint(true)
	errStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
)

// screens are each step's title and help line.
var screens = map[step][2]string{
	stepName:      {"Name of the image (sax-agent/NAME)", "type the name · enter: next · ctrl+c: quit"},
	stepBase:      {"Base", "↑/↓: choose · enter: next · esc: back"},
	stepStyle:     {"Version managers", "↑/↓: choose · enter: next · esc: back"},
	stepLanguages: {"Languages", "↑/↓: move · space: pick · enter: next · esc: back"},
	stepVersions:  {"Versions (lts, latest, or a version like 22 or 3.13)", "↑/↓: language · type to change · enter: next · esc: back"},
	stepTools:     {"Tools", "↑/↓: move · space: pick · enter: next · esc: back"},
	stepAgents:    {"Agent CLIs", "↑/↓: move · space: pick · enter: next · esc: back"},
	stepSudo:      {"sudo for the agent user?", "↑/↓: choose · enter: next · esc: back"},
	stepSummary:   {"Summary", "↑/↓: choose · enter: do it · esc: back"},
}

// View is tea.Model's: the current screen.
func (f *Form) View() string {
	if f.done {
		return ""
	}
	var b strings.Builder
	s := screens[f.step]
	fmt.Fprintf(&b, "%s  %s\n\n", noteStyle.Render(fmt.Sprintf("sax cm image new · %d/%d", int(f.step)+1, int(stepSummary)+1)), titleStyle.Render(s[0]))
	switch f.step {
	case stepName:
		fmt.Fprintf(&b, "  %s%s\n", string(f.name), cursorStyle.Render("█"))
	case stepVersions:
		for i, c := range f.pickedOf(agentimage.Language) {
			fmt.Fprintf(&b, "%s%-11s %s\n", pointer(i == f.cursor), c.Name, f.versionOf(c)+map[bool]string{true: cursorStyle.Render("█")}[i == f.cursor])
		}
	case stepSummary:
		b.WriteString(f.summary())
		b.WriteString("\n")
		f.list(&b, false)
	default:
		f.list(&b, f.step == stepLanguages || f.step == stepTools || f.step == stepAgents)
	}
	if f.err != "" {
		fmt.Fprintf(&b, "\n%s\n", errStyle.Render(f.err))
	}
	fmt.Fprintf(&b, "\n%s\n", noteStyle.Render(s[1]))
	return b.String()
}

func pointer(on bool) string {
	if on {
		return cursorStyle.Render("> ")
	}
	return "  "
}

// list writes the screen's options, with check boxes for a multi-select.
func (f *Form) list(b *strings.Builder, multi bool) {
	for i, o := range f.options() {
		box := ""
		if multi {
			box = "[ ] "
			if f.picked[o.value] {
				box = "[x] "
			}
		}
		line := fmt.Sprintf("%s%s%-16s", pointer(i == f.cursor), box, o.label)
		if o.note != "" {
			line += " " + noteStyle.Render(o.note)
		}
		b.WriteString(strings.TrimRight(line, " ") + "\n")
	}
}

// summary is the recipe as it stands, what it adds, its size and the hosts
// it needs.
func (f *Form) summary() string {
	r := f.Recipe()
	var b strings.Builder
	row := func(k, v string) { fmt.Fprintf(&b, "  %-10s %s\n", k, v) }
	row("image", r.Image())
	row("base", string(r.Base))
	row("versions", string(r.Versions))
	var langs []string
	for _, c := range f.pickedOf(agentimage.Language) {
		langs = append(langs, c.Name+" "+f.versionOf(c))
	}
	row("languages", orNone(strings.Join(langs, ", ")))
	row("tools", orNone(strings.Join(r.Tools, ", ")))
	row("agents", orNone(strings.Join(r.Agents, ", ")))
	row("sudo", map[bool]string{true: "yes", false: "no"}[r.Sudo])
	if added := f.added(); len(added) > 0 {
		row("adds", strings.Join(added, ", ")+noteStyle.Render(" (needed by what you picked)"))
	}
	if r.Validate() == nil {
		row("size", fmt.Sprintf("about %.1f GB", float64(r.SizeMB())/1024))
		row("network", strings.Join(r.Presets(), ",")+noteStyle.Render(" (sandbox presets it needs)"))
	}
	return b.String()
}

func orNone(s string) string {
	if s == "" {
		return noteStyle.Render("none")
	}
	return s
}
