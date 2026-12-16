//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asc/sax/internal/agentimage"
	"github.com/asc/sax/internal/imageform"
)

// fakeForm stands in for the terminal form: it answers with r and action,
// and records the recipe it started from.
func fakeForm(t *testing.T, r agentimage.Recipe, action imageform.Action) *agentimage.Recipe {
	t.Helper()
	var started agentimage.Recipe
	oldForm, oldTerm := runImageForm, imageTerminal
	runImageForm = func(from agentimage.Recipe) (agentimage.Recipe, imageform.Action, error) {
		started = from
		return r, action, nil
	}
	imageTerminal = func() bool { return true }
	t.Cleanup(func() { runImageForm, imageTerminal = oldForm, oldTerm })
	return &started
}

func inDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(old) })
	return dir
}

var webRecipe = agentimage.Recipe{Name: "web", Base: agentimage.Debian13, Versions: agentimage.Native,
	Languages: map[string]string{"node": "lts"}, Agents: []string{"codex"}}

func TestCMImageNewSavesAndBuilds(t *testing.T) {
	dir := inDir(t)
	fakeForm(t, webRecipe, imageform.Build)
	fb := &fakeBuild{}
	code, out, errOut := runImage(t, fb.run, "new", "-t", "me/web:1")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	data, err := os.ReadFile(filepath.Join(dir, "sax-image.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	back, err := agentimage.ParseRecipe(data)
	if err != nil || back.Name != "web" || back.Languages["node"] != "lts" {
		t.Errorf("saved %q: %v", data, err)
	}
	if !strings.HasPrefix(string(data), "# An agent image's recipe: sax cm image build -f sax-image.yaml") {
		t.Errorf("header: %q", data)
	}
	if got := strings.Join(fb.args[:len(fb.args)-1], " "); got != "--machine default -t me/web:1" {
		t.Errorf("build args = %s", got)
	}
	if !strings.Contains(out, "saved sax-image.yaml") || !strings.Contains(out, "built me/web:1") {
		t.Errorf("out = %q", out)
	}
}

func TestCMImageNewSaveOnlyAndCancel(t *testing.T) {
	inDir(t)
	fakeForm(t, webRecipe, imageform.Save)
	never := func([]string) int { t.Error("built"); return 0 }
	if code, out, _ := runImage(t, never, "new", "-o", "web.yaml"); code != 0 || !strings.Contains(out, "sax cm image build -f web.yaml") {
		t.Errorf("save: %d %q", code, out)
	}
	if _, err := os.Stat("web.yaml"); err != nil {
		t.Error(err)
	}
	fakeForm(t, webRecipe, imageform.Cancel)
	if code, out, _ := runImage(t, never, "new", "-o", "other.yaml"); code != 1 || !strings.Contains(out, "cancelled") {
		t.Errorf("cancel: %d %q", code, out)
	}
	if _, err := os.Stat("other.yaml"); !os.IsNotExist(err) {
		t.Error("cancel saved a recipe")
	}
}

func TestCMImageNewFromRecipe(t *testing.T) {
	inDir(t)
	if err := os.WriteFile("mine.yaml", []byte("name: old\nlanguages: {python: \"3.12\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	edited := webRecipe
	edited.Name = "new"
	started := fakeForm(t, edited, imageform.Save)
	if code, _, errOut := runImage(t, nil, "new", "--from", "mine.yaml"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if started.Name != "old" || started.Languages["python"] != "3.12" {
		t.Errorf("the form started from %+v", *started)
	}
	data, _ := os.ReadFile("mine.yaml")
	if !strings.Contains(string(data), "name: new") {
		t.Errorf("--from's file wasn't updated: %q", data)
	}
}

func TestCMImageNewRefuses(t *testing.T) {
	inDir(t)
	fakeForm(t, webRecipe, imageform.Save)
	if err := os.WriteFile("sax-image.yaml", []byte("name: keep\ntools: [gh]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runImage(t, nil, "new"); code != 1 || !strings.Contains(errOut, "sax-image.yaml exists") {
		t.Errorf("existing file: %d %q", code, errOut)
	}
	if data, _ := os.ReadFile("sax-image.yaml"); !strings.Contains(string(data), "keep") {
		t.Error("overwritten")
	}
	if code, _, errOut := runImage(t, nil, "new", "--force"); code != 0 {
		t.Errorf("--force: %d %q", code, errOut)
	}
	if code, _, errOut := runImage(t, nil, "new", "--from", "none.yaml"); code != 1 || !strings.Contains(errOut, "no recipe none.yaml") {
		t.Errorf("missing --from: %d %q", code, errOut)
	}
	if code, _, errOut := runImage(t, nil, "new", "extra"); code != 2 || !strings.Contains(errOut, `unexpected "extra"`) {
		t.Errorf("extra arg: %d %q", code, errOut)
	}
	imageTerminal = func() bool { return false }
	if code, _, errOut := runImage(t, nil, "new", "-o", "x.yaml"); code != 1 || !strings.Contains(errOut, "needs a terminal") {
		t.Errorf("no terminal: %d %q", code, errOut)
	}
}
