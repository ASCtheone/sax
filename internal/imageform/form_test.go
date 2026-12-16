package imageform

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asc/sax/internal/agentimage"
)

// press sends keys to f: "enter", "up", "down", "space", "esc",
// "backspace", "ctrl+c", or text to type.
func press(t *testing.T, f *Form, keys ...string) {
	t.Helper()
	for _, k := range keys {
		var msg tea.KeyMsg
		switch k {
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		case "up":
			msg = tea.KeyMsg{Type: tea.KeyUp}
		case "down":
			msg = tea.KeyMsg{Type: tea.KeyDown}
		case "space":
			msg = tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}}
		case "esc":
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		case "backspace":
			msg = tea.KeyMsg{Type: tea.KeyBackspace}
		case "ctrl+c":
			msg = tea.KeyMsg{Type: tea.KeyCtrlC}
		default:
			for _, r := range k {
				f.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
			}
			continue
		}
		f.Update(msg)
	}
}

// pick moves to the line called name on a list screen and picks it.
func pick(t *testing.T, f *Form, names ...string) {
	t.Helper()
	for _, name := range names {
		found := false
		for i, o := range f.options() {
			if o.value == name {
				for f.cursor != i {
					press(t, f, "down")
				}
				press(t, f, "space")
				found = true
			}
		}
		if !found {
			t.Fatalf("no %s on screen %d", name, f.step)
		}
	}
}

func TestFormBuildsARecipe(t *testing.T) {
	f := New(agentimage.Recipe{})
	press(t, f, "web", "enter")  // name
	press(t, f, "down", "enter") // ubuntu
	press(t, f, "down", "enter") // mise
	pick(t, f, "node", "python")
	press(t, f, "enter")
	// versions: node (lts), python (latest): python to 3.13
	press(t, f, "down", "backspace", "backspace", "backspace", "backspace", "backspace", "backspace", "3.13", "enter")
	pick(t, f, "gh", "ripgrep")
	press(t, f, "enter")
	pick(t, f, "codex", "claude-code")
	press(t, f, "enter")
	press(t, f, "down", "enter") // sudo: yes
	if f.step != stepSummary {
		t.Fatalf("step = %d, want the summary", f.step)
	}
	view := f.View()
	for _, w := range []string{"sax-agent/web", "ubuntu-24.04", "mise", "node lts, python 3.13", "gh, ripgrep", "claude-code, codex", "about ", "anthropic"} {
		if !strings.Contains(view, w) {
			t.Errorf("summary lacks %q:\n%s", w, view)
		}
	}
	press(t, f, "enter") // save and build
	r, action := f.Result()
	if action != Build {
		t.Fatalf("action = %v", action)
	}
	want := agentimage.Recipe{Name: "web", Base: agentimage.Ubuntu24, Versions: agentimage.Mise, Sudo: true,
		Languages: map[string]string{"node": "lts", "python": "3.13"},
		Tools:     []string{"gh", "ripgrep"}, Agents: []string{"claude-code", "codex"}}
	if a, b := mustDockerfile(t, r), mustDockerfile(t, want); a != b {
		t.Errorf("recipe = %+v, want %+v", r, want)
	}
}

func mustDockerfile(t *testing.T, r agentimage.Recipe) string {
	t.Helper()
	d, err := r.Dockerfile()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestFormRejectsABadName(t *testing.T) {
	f := New(agentimage.Recipe{})
	press(t, f, "My Image", "enter")
	if f.step != stepName || !strings.Contains(f.View(), "lowercase") {
		t.Errorf("step %d, view:\n%s", f.step, f.View())
	}
	for range "My Image" {
		press(t, f, "backspace")
	}
	press(t, f, "ok", "enter")
	if f.step != stepBase {
		t.Errorf("step = %d after a good name", f.step)
	}
}

func TestFormSkipsVersionsWithoutLanguages(t *testing.T) {
	f := New(agentimage.Recipe{})
	press(t, f, "a", "enter", "enter", "enter", "enter") // no language
	if f.step != stepTools {
		t.Fatalf("step = %d, want tools", f.step)
	}
	press(t, f, "esc")
	if f.step != stepLanguages {
		t.Errorf("back went to %d, want languages", f.step)
	}
}

func TestFormRejectsABadVersion(t *testing.T) {
	f := New(agentimage.Recipe{})
	press(t, f, "a", "enter", "enter", "enter")
	pick(t, f, "go")
	press(t, f, "enter", "; rm", "enter")
	if f.step != stepVersions || !strings.Contains(f.View(), "version") {
		t.Errorf("step %d, view:\n%s", f.step, f.View())
	}
}

func TestFormSummaryNeedsSomething(t *testing.T) {
	f := New(agentimage.Recipe{})
	press(t, f, "a", "enter", "enter", "enter", "enter", "enter", "enter", "enter")
	if f.step != stepSummary {
		t.Fatalf("step = %d", f.step)
	}
	press(t, f, "enter") // build: nothing picked
	if f.done || !strings.Contains(f.View(), "picks nothing") {
		t.Errorf("done %v, view:\n%s", f.done, f.View())
	}
	press(t, f, "down", "down", "enter") // cancel still works
	if _, a := f.Result(); a != Cancel || !f.done {
		t.Errorf("cancel: %v %v", a, f.done)
	}
}

func TestFormAddsDependencies(t *testing.T) {
	f := New(agentimage.Recipe{})
	press(t, f, "a", "enter", "enter", "enter", "enter", "enter")
	pick(t, f, "gemini")
	press(t, f, "enter", "enter")
	if !strings.Contains(f.View(), "adds") || !strings.Contains(f.View(), "node") {
		t.Errorf("summary:\n%s", f.View())
	}
}

func TestFormFromRecipe(t *testing.T) {
	r := agentimage.Recipe{Name: "old", Versions: agentimage.NativePyenv, Languages: map[string]string{"python": "3.12"}, Agents: []string{"codex"}}
	f := New(r)
	press(t, f, "enter") // the name is kept
	if f.step != stepBase {
		t.Fatalf("step %d", f.step)
	}
	press(t, f, "enter")
	if f.cursor != 2 { // the style screen starts on the recipe's style
		t.Errorf("style cursor = %d", f.cursor)
	}
	press(t, f, "enter", "enter", "enter", "enter", "enter", "enter")
	press(t, f, "down", "enter") // save only
	got, action := f.Result()
	if action != Save || got.Name != "old" || got.Languages["python"] != "3.12" || got.Versions != agentimage.NativePyenv || strings.Join(got.Agents, ",") != "codex" {
		t.Errorf("%v %+v", action, got)
	}
}

func TestFormCtrlCCancels(t *testing.T) {
	f := New(agentimage.Recipe{})
	press(t, f, "abc", "ctrl+c")
	if r, a := f.Result(); a != Cancel || r.Name != "abc" && !f.done {
		t.Errorf("ctrl+c: %v", a)
	}
	if f.View() != "" {
		t.Error("a finished form still draws")
	}
}

func TestFormPicksToggleAndBackKeepsAnswers(t *testing.T) {
	f := New(agentimage.Recipe{})
	press(t, f, "a", "enter", "enter", "enter")
	pick(t, f, "rust", "rust") // twice: off again
	if f.picked["rust"] {
		t.Error("space twice left rust picked")
	}
	pick(t, f, "rust")
	press(t, f, "enter", "esc", "esc")
	if f.step != stepStyle || !f.picked["rust"] {
		t.Errorf("step %d, rust %v", f.step, f.picked["rust"])
	}
	if !strings.Contains(f.View(), "Version managers") {
		t.Errorf("view:\n%s", f.View())
	}
}

func TestFormViewsEveryScreen(t *testing.T) {
	f := New(agentimage.Recipe{Name: "a", Languages: map[string]string{"node": "lts"}})
	for s := stepName; s <= stepSummary; s++ {
		if v := f.View(); !strings.Contains(v, screens[f.step][0]) {
			t.Errorf("screen %d:\n%s", f.step, v)
		}
		press(t, f, "enter")
		if f.done {
			break
		}
	}
}
