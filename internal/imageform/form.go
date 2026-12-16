// Package imageform is sax cm image new: a terminal form, one question per
// screen, that makes an agent image's recipe (name, base, version-manager
// style, languages and their versions, tools, agent CLIs, sudo) and asks
// whether to build it.
package imageform

import (
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asc/sax/internal/agentimage"
)

// Action is what to do with the recipe once the form is done.
type Action int

const (
	// Cancel drops the recipe.
	Cancel Action = iota
	// Save writes the recipe only.
	Save
	// Build writes the recipe and builds it.
	Build
)

// step is one screen of the form.
type step int

const (
	stepName step = iota
	stepBase
	stepStyle
	stepLanguages
	stepVersions
	stepTools
	stepAgents
	stepSudo
	stepSummary
)

// option is a line of a list: what it sets and how it reads.
type option struct {
	value, label, note string
}

// Form is the builder's state; it is a tea.Model.
type Form struct {
	step   step
	cursor int
	err    string

	name     []rune
	base     agentimage.Base
	style    agentimage.Style
	picked   map[string]bool   // languages, tools and agents
	versions map[string]string // the picked languages' versions
	sudo     bool

	action Action
	done   bool
}

// New is a form starting from r (the zero Recipe for a new one).
func New(r agentimage.Recipe) *Form {
	r = r.WithDefaults()
	f := &Form{
		name:     []rune(r.Name),
		base:     r.Base,
		style:    r.Versions,
		picked:   map[string]bool{},
		versions: map[string]string{},
		sudo:     r.Sudo,
	}
	for name, v := range r.Languages {
		f.picked[name] = true
		f.versions[name] = v
	}
	for _, n := range append(append([]string(nil), r.Tools...), r.Agents...) {
		f.picked[n] = true
	}
	return f
}

// Result is the recipe and what to do with it, once the form is done.
func (f *Form) Result() (agentimage.Recipe, Action) {
	if !f.done {
		return agentimage.Recipe{}, Cancel
	}
	return f.Recipe(), f.action
}

// Recipe is the recipe the form holds now.
func (f *Form) Recipe() agentimage.Recipe {
	r := agentimage.Recipe{
		Name:     strings.TrimSpace(string(f.name)),
		Base:     f.base,
		Versions: f.style,
		Sudo:     f.sudo,
	}
	for _, c := range agentimage.Catalog() {
		if !f.picked[c.Name] {
			continue
		}
		switch c.Kind {
		case agentimage.Language:
			if r.Languages == nil {
				r.Languages = map[string]string{}
			}
			r.Languages[c.Name] = f.versionOf(c)
		case agentimage.Tool:
			r.Tools = append(r.Tools, c.Name)
		case agentimage.Agent:
			r.Agents = append(r.Agents, c.Name)
		}
	}
	return r
}

// versionOf is language c's version: as typed (even emptied), else its
// default.
func (f *Form) versionOf(c agentimage.Component) string {
	if v, ok := f.versions[c.Name]; ok {
		return v
	}
	return c.Default
}

// Init is tea.Model's: the form needs no command to start.
func (f *Form) Init() tea.Cmd { return nil }

// Update is tea.Model's: keys move, pick, type and go between screens.
func (f *Form) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	key, ok := msg.(tea.KeyMsg)
	if !ok {
		return f, nil
	}
	switch key.String() {
	case "ctrl+c":
		f.action, f.done = Cancel, true
		return f, tea.Quit
	case "esc", "shift+tab":
		f.back()
		return f, nil
	case "up", "ctrl+p":
		f.move(-1)
		return f, nil
	case "down", "ctrl+n", "tab":
		f.move(1)
		return f, nil
	case "enter":
		if f.next() {
			return f, tea.Quit
		}
		return f, nil
	}
	f.key(key)
	return f, nil
}

// key handles a key that isn't navigation: typing, or space to pick.
func (f *Form) key(key tea.KeyMsg) {
	switch f.step {
	case stepName:
		f.name = edit(f.name, key)
		f.err = ""
	case stepVersions:
		langs := f.pickedOf(agentimage.Language)
		if f.cursor < len(langs) {
			name := langs[f.cursor].Name
			f.versions[name] = string(edit([]rune(f.versionOf(langs[f.cursor])), key))
			f.err = ""
		}
	case stepLanguages, stepTools, stepAgents:
		if s := key.String(); s == "j" || s == "k" {
			f.move(map[string]int{"j": 1, "k": -1}[s])
		}
		if key.String() == " " || key.String() == "x" {
			opts := f.options()
			if f.cursor < len(opts) {
				v := opts[f.cursor].value
				f.picked[v] = !f.picked[v]
			}
		}
	default:
		if s := key.String(); s == "j" || s == "k" {
			f.move(map[string]int{"j": 1, "k": -1}[s])
		}
	}
}

// edit applies a typing key to s.
func edit(s []rune, key tea.KeyMsg) []rune {
	switch key.Type {
	case tea.KeyBackspace:
		if len(s) > 0 {
			return s[:len(s)-1]
		}
	case tea.KeyRunes, tea.KeySpace:
		return append(s, key.Runes...)
	}
	return s
}

// move moves the cursor by d, within the screen's lines.
func (f *Form) move(d int) {
	n := len(f.options())
	if f.step == stepVersions {
		n = len(f.pickedOf(agentimage.Language))
	}
	if n == 0 {
		return
	}
	f.cursor = (f.cursor + d + n) % n
}

// back goes to the previous screen (skipping versions with no language).
func (f *Form) back() {
	if f.step == stepName {
		return
	}
	f.step--
	if f.step == stepVersions && len(f.pickedOf(agentimage.Language)) == 0 {
		f.step--
	}
	f.enter()
}

// next takes the screen's answer and moves on; it reports whether the form
// is done.
func (f *Form) next() bool {
	f.err = ""
	opts := f.options()
	switch f.step {
	case stepName:
		r := agentimage.Recipe{Name: strings.TrimSpace(string(f.name))}
		if err := r.ValidateName(); err != nil {
			f.err = err.Error()
			return false
		}
	case stepBase:
		f.base = agentimage.Base(opts[f.cursor].value)
	case stepStyle:
		f.style = agentimage.Style(opts[f.cursor].value)
	case stepVersions:
		if err := f.Recipe().Validate(); err != nil && strings.Contains(err.Error(), "version") {
			f.err = err.Error()
			return false
		}
	case stepSudo:
		f.sudo = opts[f.cursor].value == "yes"
	case stepSummary:
		if err := f.Recipe().Validate(); err != nil && opts[f.cursor].value != "cancel" {
			f.err = err.Error()
			return false
		}
		f.action = map[string]Action{"build": Build, "save": Save, "cancel": Cancel}[opts[f.cursor].value]
		f.done = true
		return true
	}
	f.step++
	if f.step == stepVersions && len(f.pickedOf(agentimage.Language)) == 0 {
		f.step++
	}
	f.enter()
	return false
}

// enter puts the cursor where a screen starts: on the current choice.
func (f *Form) enter() {
	f.cursor = 0
	current := map[step]string{stepBase: string(f.base), stepStyle: string(f.style), stepSudo: map[bool]string{true: "yes", false: "no"}[f.sudo]}
	if v, ok := current[f.step]; ok {
		for i, o := range f.options() {
			if o.value == v {
				f.cursor = i
			}
		}
	}
}

// options are the lines of the current screen's list.
func (f *Form) options() []option {
	switch f.step {
	case stepBase:
		return []option{
			{string(agentimage.Debian13), "Debian 13", "slim, glibc: the default"},
			{string(agentimage.Ubuntu24), "Ubuntu 24.04", ""},
		}
	case stepStyle:
		return []option{
			{string(agentimage.Native), "native", "nvm (node), uv (python), rustup (rust), Go's tarball"},
			{string(agentimage.Mise), "mise", "mise for every language"},
			{string(agentimage.NativePyenv), "native-pyenv", "native, with pyenv for python (compiles it: slower builds)"},
		}
	case stepLanguages:
		return componentOptions(agentimage.Language)
	case stepTools:
		return componentOptions(agentimage.Tool)
	case stepAgents:
		return componentOptions(agentimage.Agent)
	case stepSudo:
		return []option{
			{"no", "no", "the agent user can't become root"},
			{"yes", "yes", "passwordless sudo for the agent user"},
		}
	case stepSummary:
		return []option{
			{"build", "Save and build", ""},
			{"save", "Save the recipe only", ""},
			{"cancel", "Cancel", ""},
		}
	}
	return nil
}

func componentOptions(kind agentimage.Kind) []option {
	var opts []option
	for _, c := range agentimage.Catalog() {
		if c.Kind == kind {
			opts = append(opts, option{c.Name, c.Name, c.Summary})
		}
	}
	return opts
}

// pickedOf are the picked components of kind, in catalog order.
func (f *Form) pickedOf(kind agentimage.Kind) []agentimage.Component {
	var out []agentimage.Component
	for _, c := range agentimage.Catalog() {
		if c.Kind == kind && f.picked[c.Name] {
			out = append(out, c)
		}
	}
	return out
}

// added are the components the recipe brings without picking them (node
// for an npm agent), sorted.
func (f *Form) added() []string {
	var out []string
	for _, in := range f.Recipe().Resolve() {
		if !in.Hidden && !f.picked[in.Name] {
			out = append(out, in.Name)
		}
	}
	sort.Strings(out)
	return out
}
