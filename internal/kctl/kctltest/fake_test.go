package kctltest

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
)

func TestFake(t *testing.T) {
	f := (&Fake{}).On("get pods", "list", "").On("get", "", "boom").
		OnStream("logs", func(ctx context.Context, w io.Writer) { io.WriteString(w, "line\n") })
	ctx := context.Background()
	var out, errOut bytes.Buffer
	if err := f.Run(ctx, []string{"get", "pods", "-A"}, strings.NewReader("in"), &out, &errOut); err != nil || out.String() != "list" {
		t.Fatalf("get pods: %v %q", err, out.String())
	}
	if err := f.Run(ctx, []string{"get", "nodes"}, nil, &out, &errOut); err == nil || errOut.String() != "boom" {
		t.Fatalf("get nodes: %v %q", err, errOut.String())
	}
	out.Reset()
	if err := f.Run(ctx, []string{"logs", "a"}, nil, &out, &errOut); err != nil || out.String() != "line\n" {
		t.Fatalf("logs: %v %q", err, out.String())
	}
	errOut.Reset()
	if err := f.Run(ctx, []string{"x"}, nil, &out, &errOut); err == nil || !strings.Contains(errOut.String(), "no reply for x") {
		t.Fatalf("unmatched: %v %q", err, errOut.String())
	}
	calls := f.Calls()
	if len(calls) != 4 || calls[0].Stdin != "in" || f.Lines()[1] != "get nodes" {
		t.Fatalf("calls %+v", calls)
	}
}
