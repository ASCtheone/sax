package apiserver

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime/serializer/cbor/direct"
)

const (
	applyYAML = "application/apply-patch+yaml"
	cmsPath   = "/api/v1/namespaces/default/configmaps"
)

// apply sends a server-side apply of body to path (query included).
func apply(t *testing.T, h http.Handler, path, body string) map[string]any {
	t.Helper()
	rec := do(t, h, http.MethodPatch, path, body, "Content-Type", applyYAML)
	return decode(t, rec)
}

func cmYAML(data string) string {
	return "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\ndata:\n" + data
}

// managers is an object's managedFields as "manager/operation/subresource"
// entries.
func managers(obj map[string]any) []string {
	var out []string
	mfs, _ := dig(obj, "metadata", "managedFields").([]any)
	for _, e := range mfs {
		m := e.(map[string]any)
		s := fmt.Sprint(m["manager"], "/", m["operation"])
		if sub, ok := m["subresource"]; ok {
			s += "/" + fmt.Sprint(sub)
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

// fieldsOf is what manager owns in obj, as JSON.
func ownedBy(obj map[string]any, manager string) string {
	mfs, _ := dig(obj, "metadata", "managedFields").([]any)
	for _, e := range mfs {
		m := e.(map[string]any)
		if m["manager"] == manager {
			return string(mustJSON(m["fieldsV1"]))
		}
	}
	return ""
}

func TestApplyCreatesAndUpdates(t *testing.T) {
	_, h := testServer(t)
	rec := do(t, h, http.MethodPatch, cmsPath+"/app?fieldManager=alice", cmYAML("  a: \"1\"\n  b: \"2\"\n"), "Content-Type", applyYAML)
	got := expect(t, rec, 201, "")
	if dig(got, "data", "a") != "1" || fmt.Sprint(managers(got)) != "[alice/Apply]" {
		t.Fatalf("created: %v", got)
	}
	if f := ownedBy(got, "alice"); !strings.Contains(f, `"f:a"`) || !strings.Contains(f, `"f:b"`) {
		t.Fatalf("alice's fields: %s", f)
	}
	// the server returns managedFields on reads
	read := expect(t, do(t, h, http.MethodGet, cmsPath+"/app", nil), 200, "")
	if fmt.Sprint(managers(read)) != "[alice/Apply]" {
		t.Fatalf("read: %v", read)
	}
	// applying without b removes it: alice owned it alone
	got = apply(t, h, cmsPath+"/app?fieldManager=alice", cmYAML("  a: \"3\"\n"))
	if dig(got, "data", "a") != "3" || dig(got, "data", "b") != nil {
		t.Fatalf("updated: %v", got)
	}
	// the same apply again writes nothing
	rv := dig(got, "metadata", "resourceVersion")
	again := apply(t, h, cmsPath+"/app?fieldManager=alice", cmYAML("  a: \"3\"\n"))
	if dig(again, "metadata", "resourceVersion") != rv {
		t.Fatalf("a no-op apply made a revision: %v then %v", rv, dig(again, "metadata", "resourceVersion"))
	}
}

func TestApplyConflictAndForce(t *testing.T) {
	_, h := testServer(t)
	apply(t, h, cmsPath+"/app?fieldManager=alice", cmYAML("  a: \"1\"\n"))
	rec := do(t, h, http.MethodPatch, cmsPath+"/app?fieldManager=bob", cmYAML("  a: \"2\"\n"), "Content-Type", applyYAML)
	st := expect(t, rec, 409, "Conflict")
	causes := fmt.Sprint(dig(st, "details", "causes"))
	if !strings.Contains(causes, ".data.a") || !strings.Contains(st["message"].(string), `conflict with "alice"`) {
		t.Fatalf("conflict: %v", st)
	}
	// the same value is no conflict: both own it
	got := apply(t, h, cmsPath+"/app?fieldManager=bob", cmYAML("  a: \"1\"\n"))
	if fmt.Sprint(managers(got)) != "[alice/Apply bob/Apply]" {
		t.Fatalf("shared: %v", got)
	}
	got = apply(t, h, cmsPath+"/app?fieldManager=bob&force=true", cmYAML("  a: \"2\"\n"))
	if dig(got, "data", "a") != "2" || strings.Contains(ownedBy(got, "alice"), "f:a") {
		t.Fatalf("forced: %v", got)
	}
}

func TestApplyOptions(t *testing.T) {
	_, h := testServer(t)
	for name, c := range map[string]struct {
		path, ct, body string
		code           int
	}{
		"no manager":       {cmsPath + "/app", applyYAML, cmYAML("  a: x\n"), 422},
		"long manager":     {cmsPath + "/app?fieldManager=" + strings.Repeat("m", 129), applyYAML, cmYAML("  a: x\n"), 422},
		"force on a merge": {cmsPath + "/app?force=true", "application/merge-patch+json", `{}`, 422},
		"bad force":        {cmsPath + "/app?fieldManager=m&force=maybe", applyYAML, cmYAML("  a: x\n"), 400},
		"no kind":          {cmsPath + "/app?fieldManager=m", applyYAML, "metadata: {name: app}\n", 400},
		"other kind":       {cmsPath + "/app?fieldManager=m", applyYAML, "apiVersion: v1\nkind: Secret\nmetadata: {name: app}\n", 400},
		"not yaml":         {cmsPath + "/app?fieldManager=m", applyYAML, "a: [", 400},
		"managed fields":   {cmsPath + "/app?fieldManager=m", applyYAML, "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app, managedFields: [{manager: x}]}\n", 400},
		"bad value":        {cmsPath + "/app?fieldManager=m", applyYAML, cmYAML("  a: [1]\n"), 400},
		"other name":       {cmsPath + "/app?fieldManager=m", applyYAML, strings.Replace(cmYAML("  a: x\n"), "name: app", "name: b", 1), 400},
	} {
		if rec := do(t, h, http.MethodPatch, c.path, c.body, "Content-Type", c.ct); rec.Code != c.code {
			t.Errorf("%s: got %d %s, want %d", name, rec.Code, rec.Body.String(), c.code)
		}
	}
	long := "?fieldManager=" + strings.Repeat("m", 129)
	cm := map[string]any{"metadata": map[string]any{"name": "app"}}
	if st := expect(t, do(t, h, http.MethodPost, cmsPath+long, cm), 422, "Invalid"); dig(st, "details", "kind") != "CreateOptions" {
		t.Fatalf("create: %v", st)
	}
	if st := expect(t, do(t, h, http.MethodPut, cmsPath+"/app"+long, cm), 422, "Invalid"); dig(st, "details", "kind") != "UpdateOptions" {
		t.Fatalf("update: %v", st)
	}
}

func TestApplyFieldValidation(t *testing.T) {
	_, h := testServer(t)
	body := cmYAML("  a: x\n") + "bogus: 1\n"
	rec := do(t, h, http.MethodPatch, cmsPath+"/app?fieldManager=m&fieldValidation=Strict", body, "Content-Type", applyYAML)
	if st := expect(t, rec, 400, "BadRequest"); !strings.Contains(st["message"].(string), "bogus") {
		t.Fatalf("strict: %v", st)
	}
	rec = do(t, h, http.MethodPatch, cmsPath+"/app?fieldManager=m", body, "Content-Type", applyYAML)
	got := expect(t, rec, 201, "")
	if w := rec.Header().Get("Warning"); !strings.Contains(w, "bogus") || dig(got, "data", "a") != "x" {
		t.Fatalf("warn: %q %v", w, got)
	}
}

func TestApplyDryRun(t *testing.T) {
	_, h := testServer(t)
	got := expect(t, do(t, h, http.MethodPatch, cmsPath+"/app?fieldManager=m&dryRun=All", cmYAML("  a: x\n"), "Content-Type", applyYAML), 201, "")
	if dig(got, "data", "a") != "x" || fmt.Sprint(managers(got)) != "[m/Apply]" {
		t.Fatalf("dry run create: %v", got)
	}
	expect(t, do(t, h, http.MethodGet, cmsPath+"/app", nil), 404, "NotFound")
	apply(t, h, cmsPath+"/app?fieldManager=m", cmYAML("  a: x\n"))
	got = apply(t, h, cmsPath+"/app?fieldManager=m&dryRun=All", cmYAML("  a: z\n"))
	if dig(got, "data", "a") != "z" {
		t.Fatalf("dry run update: %v", got)
	}
	if read := expect(t, do(t, h, http.MethodGet, cmsPath+"/app", nil), 200, ""); dig(read, "data", "a") != "x" {
		t.Fatalf("a dry run wrote: %v", read)
	}
}

func TestApplyCBOR(t *testing.T) {
	_, h := testServer(t)
	body, err := direct.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "app"}, "data": map[string]any{"a": "c"}})
	if err != nil {
		t.Fatal(err)
	}
	rec := do(t, h, http.MethodPatch, cmsPath+"/app?fieldManager=m", body, "Content-Type", "application/apply-patch+cbor")
	if got := expect(t, rec, 201, ""); dig(got, "data", "a") != "c" {
		t.Fatalf("cbor: %v", got)
	}
	rec = do(t, h, http.MethodPatch, cmsPath+"/app?fieldManager=m", "\xff", "Content-Type", "application/apply-patch+cbor")
	expect(t, rec, 400, "BadRequest")
}

// kubectl's client-side apply records its manager as an Update; kubectl
// apply --server-side may then take over the fields it last applied.
func TestApplyAfterClientSideApply(t *testing.T) {
	_, h := testServer(t)
	last := `{"apiVersion":"v1","data":{"a":"1"},"kind":"ConfigMap","metadata":{"name":"app","namespace":"default"}}`
	cm := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "data": map[string]any{"a": "1"},
		"metadata": map[string]any{"name": "app", "annotations": map[string]any{"kubectl.kubernetes.io/last-applied-configuration": last}}}
	got := expect(t, do(t, h, http.MethodPost, cmsPath+"?fieldManager=kubectl-client-side-apply", cm), 201, "")
	if fmt.Sprint(managers(got)) != "[kubectl-client-side-apply/Update]" {
		t.Fatalf("created: %v", got)
	}
	// another manager conflicts with the client-side apply's fields
	rec := do(t, h, http.MethodPatch, cmsPath+"/app?fieldManager=other", cmYAML("  a: \"2\"\n"), "Content-Type", applyYAML)
	if st := expect(t, rec, 409, "Conflict"); !strings.Contains(st["message"].(string), "kubectl-client-side-apply") {
		t.Fatalf("conflict: %v", st)
	}
	// kubectl itself takes them over, and keeps the annotation current
	got = apply(t, h, cmsPath+"/app?fieldManager=kubectl", cmYAML("  a: \"2\"\n"))
	if dig(got, "data", "a") != "2" || !slices.Contains(managers(got), "kubectl/Apply") {
		t.Fatalf("upgraded: %v", got)
	}
	ann, _ := dig(got, "metadata", "annotations", "kubectl.kubernetes.io/last-applied-configuration").(string)
	if !strings.Contains(ann, `"a":"2"`) {
		t.Fatalf("last applied: %q", ann)
	}
}

// Every write path records its manager: create, update, the older
// patches, and the status and scale subresources.
func TestManagedFieldsOnEveryWrite(t *testing.T) {
	_, h := testServer(t)
	deps := "/apis/apps/v1/namespaces/default/deployments"
	rec := do(t, h, http.MethodPost, deps, deployment("web", "Deployment", map[string]string{"app": "web"}, "nginx"), "User-Agent", "maker/v1.0 (linux/amd64)")
	got := expect(t, rec, 201, "")
	if fmt.Sprint(managers(got)) != "[maker/Update]" {
		t.Fatalf("create: %v", managers(got))
	}
	got = expect(t, do(t, h, http.MethodPatch, deps+"/web?fieldManager=patcher", `{"metadata":{"labels":{"x":"y"}}}`,
		"Content-Type", "application/merge-patch+json"), 200, "")
	if !strings.Contains(ownedBy(got, "patcher"), `"f:x"`) {
		t.Fatalf("patch: %v", managers(got))
	}
	got = expect(t, do(t, h, http.MethodPatch, deps+"/web/status?fieldManager=ctrl", `{"status":{"replicas":2}}`,
		"Content-Type", "application/merge-patch+json"), 200, "")
	if !slices.Contains(managers(got), "ctrl/Update/status") || !strings.Contains(ownedBy(got, "ctrl"), "f:replicas") {
		t.Fatalf("status: %v", dig(got, "metadata", "managedFields"))
	}
	expect(t, do(t, h, http.MethodPut, deps+"/web/scale?fieldManager=scaler",
		map[string]any{"apiVersion": "autoscaling/v1", "kind": "Scale", "metadata": map[string]any{"name": "web"},
			"spec": map[string]any{"replicas": 5}}), 200, "")
	got = expect(t, do(t, h, http.MethodGet, deps+"/web", nil), 200, "")
	want := "[ctrl/Update/status maker/Update patcher/Update scaler/Update/scale]"
	if fmt.Sprint(managers(got)) != want || !strings.Contains(ownedBy(got, "scaler"), "f:replicas") {
		t.Fatalf("got %v, want %s", managers(got), want)
	}
	// a PUT without managedFields keeps them
	delete(got["metadata"].(map[string]any), "managedFields")
	got = expect(t, do(t, h, http.MethodPut, deps+"/web?fieldManager=putter", got), 200, "")
	if len(managers(got)) != 4 {
		t.Fatalf("put: %v", managers(got))
	}
	// an apply of the status to the object is not the applier's
	got = apply(t, h, deps+"/web?fieldManager=ap", "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web}\nstatus: {replicas: 9}\n")
	if dig(got, "status", "replicas") == 9.0 || strings.Contains(ownedBy(got, "ap"), "status") {
		t.Fatalf("status applied: %v", got)
	}
}

// managedFields don't grow without bound: updates from many managers are
// merged past Kubernetes' cap.
func TestManagedFieldsCapped(t *testing.T) {
	_, h := testServer(t)
	apply(t, h, cmsPath+"/app?fieldManager=m", cmYAML("  a: x\n"))
	var got map[string]any
	for i := range 15 {
		got = expect(t, do(t, h, http.MethodPatch, fmt.Sprintf("%s/app?fieldManager=u%d", cmsPath, i),
			fmt.Sprintf(`{"data":{"k%d":"v"}}`, i), "Content-Type", "application/merge-patch+json"), 200, "")
	}
	if n := len(managers(got)); n > 11 {
		t.Fatalf("%d entries: %v", n, managers(got))
	}
	if !slices.Contains(managers(got), "ancient-changes/Update") {
		t.Fatalf("no merged entry: %v", managers(got))
	}
}

// Custom resources merge by their schema: a list map's items by key.
func TestApplyCustomResource(t *testing.T) {
	s, h := testServer(t)
	syncing(t, s)
	expect(t, do(t, h, http.MethodPost, crdsPath, widgetCRD()), 201, "")
	base := "/apis/example.com/v1/namespaces/default/widgets"
	w := func(port string) string {
		return "apiVersion: example.com/v1\nkind: Widget\nmetadata: {name: w}\nspec:\n  ports:\n" + port
	}
	rec := do(t, h, http.MethodPatch, base+"/w?fieldManager=a", w("  - {name: http, port: 80}\n"), "Content-Type", applyYAML)
	got := expect(t, rec, 201, "")
	if dig(got, "spec", "size") != "small" || strings.Contains(ownedBy(got, "a"), "f:size") {
		t.Fatalf("created (defaulted, the default not a's): %v", got)
	}
	got = apply(t, h, base+"/w?fieldManager=b", w("  - {name: https, port: 443}\n"))
	ports, _ := dig(got, "spec", "ports").([]any)
	if len(ports) != 2 || !strings.Contains(ownedBy(got, "b"), `k:{\"name\":\"https\"}`) {
		t.Fatalf("list map merged: %v / %s", ports, ownedBy(got, "b"))
	}
	rec = do(t, h, http.MethodPatch, base+"/w?fieldManager=b", w("  - {name: http, port: 8080}\n"), "Content-Type", applyYAML)
	expect(t, rec, 409, "Conflict")
	// the older version's managers convert
	got = apply(t, h, "/apis/example.com/v1beta1/namespaces/default/widgets/w?fieldManager=c",
		"apiVersion: example.com/v1beta1\nkind: Widget\nmetadata: {name: w}\nspec: {replicas: 3}\n")
	if dig(got, "spec", "replicas") != 3.0 || len(managers(got)) != 3 {
		t.Fatalf("v1beta1: %v", managers(got))
	}
	// unknown fields are dropped, or refused when strict
	rec = do(t, h, http.MethodPatch, base+"/w?fieldManager=a&fieldValidation=Strict", w("  - {name: http, port: 80, x: 1}\n"), "Content-Type", applyYAML)
	expect(t, rec, 400, "BadRequest")
	// the status subresource applies the status alone
	got = apply(t, h, base+"/w/status?fieldManager=st", "apiVersion: example.com/v1\nkind: Widget\nmetadata: {name: w}\nstatus: {phase: Up}\nspec: {replicas: 7}\n")
	if dig(got, "status", "phase") != "Up" || dig(got, "spec", "replicas") != 3.0 || !slices.Contains(managers(got), "st/Apply/status") {
		t.Fatalf("status apply: %v", got)
	}
}

// A kind without a schema merges as Kubernetes merges them: deduced,
// lists atomic.
func TestApplyUnstructuredWithoutSchema(t *testing.T) {
	s, h := testServer(t)
	withThings(t, s)
	s.custom.all[0].custom.schema = nil
	base := "/apis/example.com/v1/namespaces/default/things"
	body := "apiVersion: example.com/v1\nkind: Thing\nmetadata: {name: t}\nspec: {count: 1, l: [1, 2]}\n"
	got := expect(t, do(t, h, http.MethodPatch, base+"/t?fieldManager=a", body, "Content-Type", applyYAML), 201, "")
	if dig(got, "spec", "count") != 1.0 || fmt.Sprint(managers(got)) != "[a/Apply]" {
		t.Fatalf("deduced: %v", got)
	}
}
