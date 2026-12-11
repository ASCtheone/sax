package containers

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/errs"
)

const psEF = `UID          PID    PPID  C STIME TTY          TIME CMD
root           1       0  0 10:00 ?        00:00:01 /sbin/init
root        4242     900  0 10:01 ?        00:00:00 sleep  300
root        4243    4242  0 10:01 pts/0    00:00:00 sh -c echo	hi
root        5000       1  0 10:02 ?        00:00:00 containerd
`

func TestParsePS(t *testing.T) {
	got, err := parsePS([]byte(psEF), []int{4242, 4243})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"UID", "PID", "PPID", "C", "STIME", "TTY", "TIME", "CMD"}; !reflect.DeepEqual(got.Titles, want) {
		t.Fatalf("titles = %v", got.Titles)
	}
	want := [][]string{
		{"root", "4242", "900", "0", "10:01", "?", "00:00:00", "sleep 300"},
		{"root", "4243", "4242", "0", "10:01", "pts/0", "00:00:00", "sh -c echo hi"},
	}
	if !reflect.DeepEqual(got.Processes, want) {
		t.Fatalf("processes = %q", got.Processes)
	}

	// ps -m: thread rows ("-") follow the process they belong to
	threads := "PID TTY TIME CMD\n4242 ? 00:00:00 sleep\n- - 00:00:00 -\n5000 ? 00:00:00 other\n- - 00:00:00 -\n"
	if got, _ := parsePS([]byte(threads), []int{4242}); len(got.Processes) != 2 {
		t.Fatalf("threads = %q", got.Processes)
	}
	// none of ours: an empty list, not null
	if got, _ := parsePS([]byte(psEF), []int{7}); got.Processes == nil || len(got.Processes) != 0 {
		t.Fatalf("none = %#v", got.Processes)
	}
	// a row shorter than the header is padded
	if got, _ := parsePS([]byte("PID TTY CMD\n7 ?\n"), []int{7}); len(got.Processes[0]) != 3 {
		t.Fatalf("short row = %q", got.Processes)
	}
	for _, bad := range []string{"USER COMMAND\nroot sh\n", "PID CMD\nx sh\n"} {
		if _, err := parsePS([]byte(bad), []int{1}); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestValidatePSArgs(t *testing.T) {
	for args, ok := range map[string]bool{"-ef": true, "aux": true, "-o pid,comm": true, "-o pid= PID": true, "-o comm= PIDX": false} {
		if err := validatePSArgs(args); (err == nil) != ok {
			t.Errorf("%q: %v", args, err)
		}
	}
}

func TestContainerTop(t *testing.T) {
	var gotArgs []string
	old := runPS
	runPS = func(_ context.Context, args []string) ([]byte, error) {
		gotArgs = args
		if args[0] == "boom" {
			return nil, errors.New("error running ps: exit status 1")
		}
		return []byte(psEF), nil
	}
	t.Cleanup(func() { runPS = old })
	rt := newFakeRuntime()
	m, _ := newTestManager(t, rt)
	ctx := context.Background()
	create(t, m, "web", container.Config{}, container.HostConfig{})
	if _, err := m.ContainerTop(ctx, "web", ""); errs.Status(err) != 409 {
		t.Fatalf("top created = %v", err)
	}
	if _, err := m.ContainerTop(ctx, "nope", ""); !errs.IsNotFound(err) {
		t.Fatalf("top missing = %v", err)
	}
	_ = m.StartContainer(ctx, "web") // fake pids 4242 and 4243
	top, err := m.ContainerTop(ctx, "web", "")
	if err != nil || len(top.Processes) != 2 || strings.Join(gotArgs, " ") != "-ef" {
		t.Fatalf("top = %+v %v (args %q)", top, err, gotArgs)
	}
	if _, _ = m.ContainerTop(ctx, "web", "-o pid,comm"); strings.Join(gotArgs, "|") != "-o|pid,comm" {
		t.Fatalf("ps args = %q", gotArgs)
	}
	if _, err := m.ContainerTop(ctx, "web", "boom"); err == nil {
		t.Fatal("ps failure hidden")
	}
	if _, err := m.ContainerTop(ctx, "web", "-o comm= PIDX"); errs.Status(err) != 400 {
		t.Fatalf("renamed PID = %v", err)
	}
	_ = m.PauseContainer(ctx, "web") // top works on a paused container
	if top, err := m.ContainerTop(ctx, "web", ""); err != nil || len(top.Processes) != 2 {
		t.Fatalf("top paused = %v", err)
	}
}
