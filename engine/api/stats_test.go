package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/errs"
)

// ContainerStats sends three samples when streaming, else one.
func (f *fakeContainers) ContainerStats(_ context.Context, ref string, o StatsOptions, emit func(container.StatsResponse) error) error {
	if ref == "missing" {
		return errs.NotFound("No such container: missing")
	}
	f.record(fmt.Sprintf("stats %s stream=%t one-shot=%t", ref, o.Stream, o.OneShot))
	n := 1
	if o.Stream {
		n = 3
	}
	for i := 1; i <= n; i++ {
		if err := emit(container.StatsResponse{ID: ref, PidsStats: container.PidsStats{Current: uint64(i)}}); err != nil {
			return err
		}
	}
	if ref == "late" {
		return fmt.Errorf("sampler broke")
	}
	return nil
}

func TestContainerStats(t *testing.T) {
	fc := &fakeContainers{}
	s := containersServer(fc)
	rec := do(t, s, http.MethodGet, "/containers/web/stats")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("stats = %d %v", rec.Code, rec.Header())
	}
	dec := json.NewDecoder(rec.Body)
	for i := 1; i <= 3; i++ {
		var st container.StatsResponse
		if err := dec.Decode(&st); err != nil || st.ID != "web" || st.PidsStats.Current != uint64(i) {
			t.Fatalf("frame %d = %+v %v", i, st, err)
		}
	}
	if rec := do(t, s, http.MethodGet, "/containers/web/stats?stream=false&one-shot=1"); rec.Code != 200 || strings.Count(rec.Body.String(), "\n") != 1 {
		t.Fatalf("one-shot = %d %q", rec.Code, rec.Body)
	}
	do(t, s, http.MethodGet, "/containers/web/stats?stream=0")
	if rec := do(t, s, http.MethodGet, "/containers/missing/stats"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing = %d", rec.Code)
	}
	if rec := do(t, s, http.MethodGet, "/containers/late/stats?stream=no"); rec.Code != 200 || strings.Count(rec.Body.String(), "\n") != 1 {
		t.Fatalf("error after the first frame = %d %q", rec.Code, rec.Body)
	}
	want := "stats web stream=true one-shot=false|stats web stream=false one-shot=true|stats web stream=false one-shot=false|stats late stream=false one-shot=false"
	if got := strings.Join(fc.calls, "|"); got != want {
		t.Fatalf("calls = %s\nwant    %s", got, want)
	}
}

func TestBoolOr(t *testing.T) {
	cases := []struct {
		query string
		def   bool
		want  bool
	}{
		{"", true, true}, {"", false, false},
		{"stream=", true, false}, {"stream=0", true, false}, {"stream=NO", true, false},
		{"stream=false", true, false}, {"stream=none", true, false},
		{"stream=1", false, true}, {"stream=true", false, true}, {"stream=x", false, true},
	}
	for _, c := range cases {
		q, _ := url.ParseQuery(c.query)
		if got := boolOr(q, "stream", c.def); got != c.want {
			t.Errorf("%q def %t = %t", c.query, c.def, got)
		}
	}
}
