//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	tea "github.com/charmbracelet/bubbletea"
	"golang.org/x/term"

	"github.com/asc/sax/internal/agentimage"
	"github.com/asc/sax/internal/imageform"
)

// runImageForm runs the builder's form from r on the terminal; tests
// replace it.
var runImageForm = func(r agentimage.Recipe) (agentimage.Recipe, imageform.Action, error) {
	f := imageform.New(r)
	if _, err := tea.NewProgram(f).Run(); err != nil {
		return agentimage.Recipe{}, imageform.Cancel, err
	}
	out, action := f.Result()
	return out, action, nil
}

// imageTerminal reports whether the builder can ask: stdin and stdout are
// a terminal. Tests replace it.
var imageTerminal = func() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

// recipeHeader starts a saved recipe.
const recipeHeader = "# An agent image's recipe: sax cm image build -f %s\n# (sax cm image new --from %s to change it with the builder)\n"

// cmImageNew is sax cm image new: the form, then the recipe saved, and
// built if asked.
func cmImageNew(args []string, out, errOut io.Writer, build func([]string) int) int {
	fs := flag.NewFlagSet("new", flag.ContinueOnError)
	fs.SetOutput(errOut)
	from := fs.String("from", "", "start from this recipe, and save it there")
	file := fs.String("o", "", "where to save the recipe (default sax-image.yaml, or --from's file)")
	force := fs.Bool("force", false, "overwrite the recipe file")
	tag := fs.String("t", "", "the image's tag (default sax-agent/NAME)")
	machine := fs.String("machine", "default", "the machine to build on")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintln(errOut, says("cm", "sax cm image new: "+err.Error()))
		return 1
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(errOut, says("cm", fmt.Sprintf("sax cm image new: unexpected %q", fs.Arg(0))))
		return 2
	}
	if !imageTerminal() {
		return fail(errors.New("the builder needs a terminal: write a recipe and run sax cm image build -f FILE (sax cm image help shows one)"))
	}
	start := agentimage.Recipe{}
	if *from != "" {
		r, err := readRecipe(*from)
		if err != nil {
			return fail(err)
		}
		start = r
	}
	target := *file
	if target == "" {
		target = *from
	}
	if target == "" {
		target = agentimage.RecipeFile
	}
	if target != *from && !*force {
		if _, err := os.Stat(target); err == nil {
			return fail(fmt.Errorf("%s exists: change it with --from %s, save elsewhere with -o, or --force", target, target))
		}
	}
	r, action, err := runImageForm(start)
	if err != nil {
		return fail(err)
	}
	if action == imageform.Cancel {
		fmt.Fprintln(out, "cancelled: nothing saved")
		return 1
	}
	data, err := r.Marshal()
	if err != nil {
		return fail(err)
	}
	header := fmt.Sprintf(recipeHeader, target, target)
	if err := os.WriteFile(target, append([]byte(header), data...), 0o644); err != nil {
		return fail(err)
	}
	fmt.Fprintf(out, "saved %s\n", target)
	if action != imageform.Build {
		fmt.Fprintf(out, "build it with: sax cm image build -f %s\n", target)
		return 0
	}
	buildArgs := []string{"-f", target, "--machine", *machine}
	if *tag != "" {
		buildArgs = append(buildArgs, "-t", *tag)
	}
	return cmImageBuild(buildArgs, out, errOut, build)
}
