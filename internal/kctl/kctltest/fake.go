// Package kctltest is a fake sax k for tests of code that uses kctl.
package kctltest

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
)

// Call is one sax k command the fake ran.
type Call struct {
	Args  []string
	Stdin string
}

// Line is the call's arguments joined by spaces.
func (c Call) Line() string { return strings.Join(c.Args, " ") }

// Reply answers the calls whose arguments start with Prefix: Out goes to
// stdout; a non-empty Err goes to stderr and fails the call. Stream, if
// set, writes stdout instead (watches) until it returns.
type Reply struct {
	Prefix []string
	Out    string
	Err    string
	Stream func(ctx context.Context, w io.Writer)
}

// Fake is a kctl.Runner that answers from its replies, first match
// first. An unmatched call fails.
type Fake struct {
	mu      sync.Mutex
	Replies []Reply
	calls   []Call
}

// On adds a reply for calls starting with prefix (words split on spaces).
func (f *Fake) On(prefix, out, errText string) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Replies = append(f.Replies, Reply{Prefix: strings.Fields(prefix), Out: out, Err: errText})
	return f
}

// OnStream adds a streaming reply for calls starting with prefix.
func (f *Fake) OnStream(prefix string, stream func(ctx context.Context, w io.Writer)) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Replies = append(f.Replies, Reply{Prefix: strings.Fields(prefix), Stream: stream})
	return f
}

// Calls are the calls made so far.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// Lines are the calls' argument lines.
func (f *Fake) Lines() []string {
	var out []string
	for _, c := range f.Calls() {
		out = append(out, c.Line())
	}
	return out
}

// Run answers a call.
func (f *Fake) Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	call := Call{Args: slices.Clone(args)}
	if stdin != nil {
		b, _ := io.ReadAll(stdin)
		call.Stdin = string(b)
	}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	r, ok := f.match(args)
	f.mu.Unlock()
	if !ok {
		_, _ = io.WriteString(stderr, "fake: no reply for "+call.Line())
		return errors.New("exit status 1")
	}
	if r.Stream != nil {
		r.Stream(ctx, stdout)
		return ctx.Err()
	}
	_, _ = io.WriteString(stdout, r.Out)
	if r.Err != "" {
		_, _ = io.WriteString(stderr, r.Err)
		return errors.New("exit status 1")
	}
	return nil
}

func (f *Fake) match(args []string) (Reply, bool) {
	for _, r := range f.Replies {
		if len(args) >= len(r.Prefix) && slices.Equal(args[:len(r.Prefix)], r.Prefix) {
			return r, true
		}
	}
	return Reply{}, false
}
