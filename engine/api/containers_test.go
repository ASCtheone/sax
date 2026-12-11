package api

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/errs"
)

type fakeContainers struct {
	created  []CreateOptions
	calls    []string
	listOpts ContainerListOptions
	tty      bool
}

func (f *fakeContainers) record(s string) { f.calls = append(f.calls, s) }

func (f *fakeContainers) CreateContainer(_ context.Context, o CreateOptions) (container.CreateResponse, error) {
	if o.Req.Config == nil || o.Req.Image == "" {
		return container.CreateResponse{}, errs.Invalid("config without image")
	}
	if o.Req.Image == "missing" {
		return container.CreateResponse{}, errs.NotFound("No such image: missing")
	}
	f.created = append(f.created, o)
	return container.CreateResponse{ID: "c1", Warnings: []string{}}, nil
}

func (f *fakeContainers) StartContainer(_ context.Context, ref string) error {
	if ref == "running" {
		return errs.NotModified("already started")
	}
	f.record("start " + ref)
	return nil
}

func (f *fakeContainers) StopContainer(_ context.Context, ref string, o StopOptions) error {
	t := "nil"
	if o.Timeout != nil {
		t = itoa(*o.Timeout)
	}
	f.record("stop " + ref + " t=" + t + " s=" + o.Signal)
	return nil
}

func (f *fakeContainers) RestartContainer(_ context.Context, ref string, o StopOptions) error {
	f.record("restart " + ref)
	return nil
}

func (f *fakeContainers) KillContainer(_ context.Context, ref, sig string) error {
	if ref == "stopped" {
		return errs.Conflict("Container stopped is not running")
	}
	f.record("kill " + ref + " " + sig)
	return nil
}

func (f *fakeContainers) RemoveContainer(_ context.Context, ref string, o RemoveOptions) error {
	if ref == "missing" {
		return errs.NotFound("No such container: missing")
	}
	f.record("rm " + ref + map[bool]string{true: " force", false: ""}[o.Force])
	return nil
}

func (f *fakeContainers) PauseContainer(_ context.Context, ref string) error {
	f.record("pause " + ref)
	return nil
}

func (f *fakeContainers) UnpauseContainer(_ context.Context, ref string) error {
	if ref == "web" {
		return errs.Conflict("container web is not paused")
	}
	f.record("unpause " + ref)
	return nil
}

func (f *fakeContainers) ContainerTop(_ context.Context, ref, psArgs string) (container.TopResponse, error) {
	if ref == "stopped" {
		return container.TopResponse{}, errs.Conflict("container stopped is not running")
	}
	f.record("top " + ref + " " + psArgs)
	return container.TopResponse{Titles: []string{"PID", "CMD"}, Processes: [][]string{{"1", "sleep 9"}}}, nil
}

func (f *fakeContainers) RenameContainer(_ context.Context, ref, name string) error {
	f.record("rename " + ref + " " + name)
	return nil
}

func (f *fakeContainers) WaitContainer(_ context.Context, ref string, cond container.WaitCondition) (<-chan container.WaitResponse, error) {
	if ref == "missing" {
		return nil, errs.NotFound("No such container: missing")
	}
	f.record("wait " + ref + " " + string(cond))
	ch := make(chan container.WaitResponse, 1)
	ch <- container.WaitResponse{StatusCode: 3}
	return ch, nil
}

func (f *fakeContainers) ListContainers(_ context.Context, o ContainerListOptions) ([]container.Summary, error) {
	f.listOpts = o
	return []container.Summary{{ID: "c1", Names: []string{"/web"}}}, nil
}

func (f *fakeContainers) InspectContainer(_ context.Context, ref string) (container.InspectResponse, error) {
	if ref != "web" {
		return container.InspectResponse{}, errs.NotFound("No such container: " + ref)
	}
	return container.InspectResponse{ID: "c1", Name: "/web"}, nil
}

func (f *fakeContainers) ContainerLogs(_ context.Context, ref string, o LogsOptions) (LogStream, error) {
	if ref == "missing" {
		return LogStream{}, errs.NotFound("No such container: missing")
	}
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	ls := LogStream{TTY: f.tty, Entries: []LogEntry{{Stream: "stdout", Time: t0, Line: []byte("hello\n")}, {Stream: "stderr", Time: t0, Line: []byte("oops\n")}}}
	if o.Follow {
		ch := make(chan LogEntry, 1)
		ch <- LogEntry{Stream: "stdout", Time: t0, Line: []byte("later\n")}
		close(ch)
		ls.Follow = ch
		ls.Stop = func() { f.record("logs stopped") }
	}
	return ls, nil
}

func (f *fakeContainers) PruneContainers(_ context.Context, filters map[string][]string) (container.PruneReport, error) {
	return container.PruneReport{ContainersDeleted: []string{"c1"}, SpaceReclaimed: 7}, nil
}

func itoa(n int) string {
	if n < 0 {
		return "-" + itoa(-n)
	}
	if n < 10 {
		return string(rune('0' + n))
	}
	return itoa(n/10) + string(rune('0'+n%10))
}

func containersServer(fc *fakeContainers) *Server {
	return newTestServer(fakeBackend{fakeImages: &fakeImages{}, fakeContainers: fc})
}

func TestCreateContainer(t *testing.T) {
	fc := &fakeContainers{}
	s := containersServer(fc)
	rec := doBody(t, s, http.MethodPost, "/v1.56/containers/create?name=web&platform=linux/arm64",
		`{"Image":"alpine","Cmd":["sleep","9"],"HostConfig":{"AutoRemove":true}}`, map[string]string{"Content-Type": "application/json"})
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"Id":"c1"`) {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	o := fc.created[0]
	if o.Name != "web" || o.Platform != "linux/arm64" || o.Req.Cmd[0] != "sleep" || o.Req.HostConfig == nil || !o.Req.HostConfig.AutoRemove {
		t.Fatalf("create options = %+v", o)
	}
	if rec := doBody(t, s, http.MethodPost, "/containers/create", `{"Image":"missing"}`, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("missing image = %d", rec.Code)
	}
	if rec := doBody(t, s, http.MethodPost, "/containers/create", `{`, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json = %d", rec.Code)
	}
	if rec := doBody(t, s, http.MethodPost, "/containers/create", `{"Image":"alpine"}`, nil); rec.Code != http.StatusCreated || fc.created[1].Req.HostConfig == nil {
		t.Fatalf("nil HostConfig must become empty: %d %+v", rec.Code, fc.created)
	}
}

func TestContainerActions(t *testing.T) {
	fc := &fakeContainers{}
	s := containersServer(fc)
	steps := []struct {
		method, path string
		code         int
	}{
		{http.MethodPost, "/containers/web/start", http.StatusNoContent},
		{http.MethodPost, "/containers/running/start", http.StatusNotModified},
		{http.MethodPost, "/containers/web/stop?t=3&signal=SIGINT", http.StatusNoContent},
		{http.MethodPost, "/containers/web/stop?timeout=5", http.StatusNoContent},
		{http.MethodPost, "/containers/web/stop", http.StatusNoContent},
		{http.MethodPost, "/containers/web/stop?t=x", http.StatusBadRequest},
		{http.MethodPost, "/containers/web/restart", http.StatusNoContent},
		{http.MethodPost, "/containers/web/kill?signal=HUP", http.StatusNoContent},
		{http.MethodPost, "/containers/stopped/kill", http.StatusConflict},
		{http.MethodPost, "/containers/web/rename?name=front", http.StatusNoContent},
		{http.MethodPost, "/containers/db/pause", http.StatusNoContent},
		{http.MethodPost, "/containers/db/unpause", http.StatusNoContent},
		{http.MethodPost, "/containers/web/unpause", http.StatusConflict},
		{http.MethodGet, "/containers/web/top?ps_args=aux", http.StatusOK},
		{http.MethodGet, "/containers/stopped/top", http.StatusConflict},
		{http.MethodPost, "/containers/web/rename", http.StatusBadRequest},
		{http.MethodDelete, "/containers/web?force=1", http.StatusNoContent},
		{http.MethodDelete, "/containers/missing", http.StatusNotFound},
		{http.MethodPatch, "/containers/web", http.StatusNotFound},
	}
	for _, st := range steps {
		if rec := do(t, s, st.method, st.path); rec.Code != st.code {
			t.Fatalf("%s %s = %d (%s), want %d", st.method, st.path, rec.Code, rec.Body, st.code)
		}
	}
	want := "start web|stop web t=3 s=SIGINT|stop web t=5 s=|stop web t=nil s=|restart web|kill web HUP|rename web front|pause db|unpause db|top web aux|rm web force"
	if got := strings.Join(fc.calls, "|"); got != want {
		t.Fatalf("calls = %s\nwant    %s", got, want)
	}
	if rec := do(t, s, http.MethodPost, "/containers/running/start"); rec.Body.Len() != 0 {
		t.Fatal("304 must have no body")
	}
}

func TestListInspectWaitPrune(t *testing.T) {
	fc := &fakeContainers{}
	s := containersServer(fc)
	rec := do(t, s, http.MethodGet, `/containers/json?all=1&limit=3&filters=%7B%22status%22%3A%5B%22exited%22%5D%7D`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"/web"`) {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	if !fc.listOpts.All || fc.listOpts.Limit != 3 || fc.listOpts.Filters["status"][0] != "exited" {
		t.Fatalf("list options = %+v", fc.listOpts)
	}
	if rec := do(t, s, http.MethodGet, "/containers/json?filters=%7B"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad filters = %d", rec.Code)
	}
	if rec := do(t, s, http.MethodGet, "/containers/web/json"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"Name":"/web"`) {
		t.Fatalf("inspect = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, s, http.MethodGet, "/containers/nope/json"); rec.Code != http.StatusNotFound {
		t.Fatalf("inspect missing = %d", rec.Code)
	}
	rec = do(t, s, http.MethodPost, "/containers/web/wait?condition=next-exit")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"StatusCode":3`) || fc.calls[0] != "wait web next-exit" {
		t.Fatalf("wait = %d %s %v", rec.Code, rec.Body, fc.calls)
	}
	if rec := do(t, s, http.MethodPost, "/containers/web/wait?condition=bogus"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad condition = %d", rec.Code)
	}
	if rec := do(t, s, http.MethodPost, "/containers/missing/wait"); rec.Code != http.StatusNotFound {
		t.Fatalf("wait missing = %d", rec.Code)
	}
	if rec := do(t, s, http.MethodPost, "/containers/prune"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"SpaceReclaimed":7`) {
		t.Fatalf("prune = %d %s", rec.Code, rec.Body)
	}
}

func TestContainerLogs(t *testing.T) {
	fc := &fakeContainers{}
	s := containersServer(fc)
	rec := do(t, s, http.MethodGet, "/containers/web/logs?stdout=1&stderr=1&timestamps=1")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/vnd.docker.multiplexed-stream" {
		t.Fatalf("logs = %d %v", rec.Code, rec.Header())
	}
	frames := demux(t, rec.Body.Bytes())
	if len(frames) != 2 || frames[0] != "1:2026-01-02T03:04:05Z hello\n" || frames[1] != "2:2026-01-02T03:04:05Z oops\n" {
		t.Fatalf("frames = %q", frames)
	}
	fc.tty = true
	rec = do(t, s, http.MethodGet, "/containers/web/logs?stdout=1")
	if rec.Body.String() != "hello\noops\n" || rec.Header().Get("Content-Type") != "application/vnd.docker.raw-stream" {
		t.Fatalf("tty logs = %q %v", rec.Body, rec.Header())
	}
	if rec := do(t, s, http.MethodGet, "/containers/web/logs"); rec.Code != http.StatusBadRequest {
		t.Fatalf("no stream chosen = %d", rec.Code)
	}
	if rec := do(t, s, http.MethodGet, "/containers/web/logs?stdout=1&tail=x"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad tail = %d", rec.Code)
	}
	if rec := do(t, s, http.MethodGet, "/containers/missing/logs?stdout=1"); rec.Code != http.StatusNotFound {
		t.Fatalf("logs missing = %d", rec.Code)
	}
}

func TestParseLogsOptions(t *testing.T) {
	o, err := parseLogsOptions(map[string][]string{"stdout": {"1"}, "tail": {"all"}, "since": {"1700000000.5"}, "until": {"1700000100"}})
	if err != nil || o.Tail != -1 || o.Since.Unix() != 1700000000 || o.Since.Nanosecond() != 500000000 || o.Until.Unix() != 1700000100 {
		t.Fatalf("o = %+v %v", o, err)
	}
	o, err = parseLogsOptions(map[string][]string{"stderr": {"1"}, "tail": {"5"}})
	if err != nil || o.Tail != 5 || o.Stdout || !o.Stderr {
		t.Fatalf("o = %+v %v", o, err)
	}
	if _, err := parseLogsOptions(map[string][]string{"stdout": {"1"}, "since": {"yesterday"}}); err == nil {
		t.Fatal("bad since accepted")
	}
}

func demux(t *testing.T, b []byte) []string {
	t.Helper()
	var out []string
	r := bytes.NewReader(b)
	for r.Len() > 0 {
		hdr := make([]byte, 8)
		if _, err := r.Read(hdr); err != nil {
			t.Fatal(err)
		}
		n := binary.BigEndian.Uint32(hdr[4:])
		payload := make([]byte, n)
		_, _ = r.Read(payload)
		out = append(out, string(rune('0'+hdr[0]))+":"+string(payload))
	}
	return out
}

func TestContainerLogsFollow(t *testing.T) {
	fc := &fakeContainers{tty: true}
	s := containersServer(fc)
	rec := do(t, s, http.MethodGet, "/containers/web/logs?stdout=1&follow=1")
	if rec.Body.String() != "hello\noops\nlater\n" || len(fc.calls) != 1 || fc.calls[0] != "logs stopped" {
		t.Fatalf("follow = %q %v", rec.Body, fc.calls)
	}
}

func (f *fakeContainers) UpdateContainer(_ context.Context, ref string, upd container.UpdateConfig) (container.UpdateResponse, error) {
	if ref == "missing" {
		return container.UpdateResponse{}, errs.NotFound("No such container: missing")
	}
	f.record(fmt.Sprintf("update %s mem=%d restart=%s", ref, upd.Memory, upd.RestartPolicy.Name))
	return container.UpdateResponse{}, nil
}

func TestUpdateRoute(t *testing.T) {
	fc := &fakeContainers{}
	s := containersServer(fc)
	rec := doBody(t, s, http.MethodPost, "/containers/web/update", `{"Memory":67108864,"RestartPolicy":{"Name":"always"}}`, nil)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"Warnings":[]}` {
		t.Fatalf("update = %d %s", rec.Code, rec.Body)
	}
	if rec := doBody(t, s, http.MethodPost, "/containers/web/update", `{`, nil); rec.Code != 400 {
		t.Fatalf("bad json = %d", rec.Code)
	}
	if rec := doBody(t, s, http.MethodPost, "/containers/missing/update", `{}`, nil); rec.Code != 404 {
		t.Fatalf("missing = %d", rec.Code)
	}
	if got := strings.Join(fc.calls, "|"); got != "update web mem=67108864 restart=always" {
		t.Fatalf("calls = %s", got)
	}
}

func (f *fakeContainers) CommitContainer(_ context.Context, o CommitOptions) (string, error) {
	if o.Container == "missing" {
		return "", errs.NotFound("No such container: missing")
	}
	cmd := ""
	if o.Config != nil {
		cmd = strings.Join(o.Config.Cmd, " ")
	}
	f.record(fmt.Sprintf("commit %s %s:%s pause=%v changes=%s cmd=%s", o.Container, o.Repo, o.Tag, o.Pause, strings.Join(o.Changes, ";"), cmd))
	return "sha256:abc", nil
}

func (f *fakeContainers) ContainerChanges(_ context.Context, ref string) ([]container.FilesystemChange, error) {
	if ref == "missing" {
		return nil, errs.NotFound("No such container: missing")
	}
	if ref == "clean" {
		return nil, nil
	}
	return []container.FilesystemChange{{Path: "/tmp/x", Kind: container.ChangeAdd}}, nil
}

func TestCommitRoute(t *testing.T) {
	fc := &fakeContainers{}
	s := containersServer(fc)
	rec := doBody(t, s, http.MethodPost, "/commit?container=web&repo=me/app&tag=v1&changes=ENV+A%3D1&changes=CMD+x", `null`, nil)
	if rec.Code != 201 || strings.TrimSpace(rec.Body.String()) != `{"Id":"sha256:abc"}` {
		t.Fatalf("commit = %d %s", rec.Code, rec.Body)
	}
	if rec := doBody(t, s, http.MethodPost, "/commit?container=web&pause=0", `{"Cmd":["sh"]}`, nil); rec.Code != 201 {
		t.Fatalf("with config = %d %s", rec.Code, rec.Body)
	}
	if rec := doBody(t, s, http.MethodPost, "/commit?container=web", ``, nil); rec.Code != 201 {
		t.Fatalf("empty body = %d %s", rec.Code, rec.Body)
	}
	for body, want := range map[string]int{"/commit": 400, "/commit?container=missing": 404} {
		if rec := doBody(t, s, http.MethodPost, body, `{}`, nil); rec.Code != want {
			t.Fatalf("%s = %d", body, rec.Code)
		}
	}
	want := "commit web me/app:v1 pause=true changes=ENV A=1;CMD x cmd=|commit web : pause=false changes= cmd=sh|commit web : pause=true changes= cmd="
	if got := strings.Join(fc.calls, "|"); got != want {
		t.Fatalf("calls = %s", got)
	}
}

func TestChangesRoute(t *testing.T) {
	s := containersServer(&fakeContainers{})
	for path, want := range map[string]string{
		"/containers/web/changes":   `[{"Kind":1,"Path":"/tmp/x"}]`,
		"/containers/clean/changes": `[]`,
	} {
		rec := doBody(t, s, http.MethodGet, path, "", nil)
		if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != want {
			t.Fatalf("%s = %d %s", path, rec.Code, rec.Body)
		}
	}
	if rec := doBody(t, s, http.MethodGet, "/containers/missing/changes", "", nil); rec.Code != 404 {
		t.Fatalf("missing = %d", rec.Code)
	}
}
