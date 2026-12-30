package apiserver

import (
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	icPath  = "/apis/networking.k8s.io/v1/ingressclasses"
	ingPath = "/apis/networking.k8s.io/v1/namespaces/default/ingresses"
)

func ingress(name string, edit func(spec map[string]any)) map[string]any {
	spec := map[string]any{"rules": []any{map[string]any{"host": "app.example.com", "http": map[string]any{"paths": []any{
		map[string]any{"path": "/", "pathType": "Prefix", "backend": map[string]any{"service": map[string]any{"name": "web", "port": map[string]any{"number": 80}}}},
	}}}}}
	if edit != nil {
		edit(spec)
	}
	return map[string]any{"metadata": map[string]any{"name": name}, "spec": spec}
}

func TestIngressClasses(t *testing.T) {
	s, h := testServer(t)
	for range 2 {
		if err := s.EnsureIngressClass(); err != nil {
			t.Fatal(err)
		}
	}
	m := expect(t, do(t, h, http.MethodGet, icPath+"/"+IngressClass, nil), 200, "")
	if dig(m, "spec", "controller") != IngressController || dig(m, "metadata", "annotations", DefaultIngressClassAnnotation) != "true" {
		t.Fatalf("sax class %v", m)
	}
	expect(t, do(t, h, http.MethodPost, icPath, map[string]any{"metadata": map[string]any{"name": "other"}, "spec": map[string]any{"controller": "example.com/lb"}}), 201, "")
	expect(t, do(t, h, http.MethodPatch, icPath+"/other", `{"spec":{"controller":"example.com/other"}}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, h, http.MethodPost, icPath, map[string]any{"metadata": map[string]any{"name": "none"}, "spec": map[string]any{}}), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, h, http.MethodPost, icPath, map[string]any{"metadata": map[string]any{"name": "bad"}, "spec": map[string]any{"controller": "nodomain"}}), 422, metav1.StatusReasonInvalid)
	rec := do(t, h, http.MethodGet, icPath, nil, "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
	if !strings.Contains(rec.Body.String(), `"`+IngressController+`"`) || !strings.Contains(rec.Body.String(), `"\u003cnone\u003e"`) {
		t.Fatalf("table %s", rec.Body.String())
	}
}

func TestIngresses(t *testing.T) {
	s, h := testServer(t)
	m := expect(t, do(t, h, http.MethodPost, ingPath, ingress("before", nil)), 201, "")
	if dig(m, "spec", "ingressClassName") != nil {
		t.Fatalf("a class with none the default %v", dig(m, "spec"))
	}
	if err := s.EnsureIngressClass(); err != nil {
		t.Fatal(err)
	}
	m = expect(t, do(t, h, http.MethodPost, ingPath, ingress("web", func(s map[string]any) {
		s["tls"] = []any{map[string]any{"hosts": []string{"app.example.com"}, "secretName": "app-tls"}}
		s["rules"].([]any)[0].(map[string]any)["http"].(map[string]any)["paths"].([]any)[0].(map[string]any)["pathType"] = nil
	})), 201, "")
	if dig(m, "spec", "ingressClassName") != IngressClass {
		t.Fatalf("default class %v", dig(m, "spec"))
	}
	paths := dig(m, "spec", "rules").([]any)[0].(map[string]any)["http"].(map[string]any)["paths"].([]any)
	if paths[0].(map[string]any)["pathType"] != "ImplementationSpecific" {
		t.Fatalf("pathType %v", paths)
	}
	// the old annotation keeps it classless
	m = expect(t, do(t, h, http.MethodPost, ingPath, func() map[string]any {
		i := ingress("annotated", nil)
		i["metadata"].(map[string]any)["annotations"] = map[string]any{"kubernetes.io/ingress.class": "other"}
		return i
	}()), 201, "")
	if dig(m, "spec", "ingressClassName") != nil {
		t.Fatalf("annotated %v", dig(m, "spec"))
	}
	expect(t, do(t, h, http.MethodPost, ingPath, map[string]any{"metadata": map[string]any{"name": "default"},
		"spec": map[string]any{"defaultBackend": map[string]any{"service": map[string]any{"name": "web", "port": map[string]any{"name": "http"}}}}}), 201, "")
	backend := func(b map[string]any) func(map[string]any) {
		return func(s map[string]any) {
			s["rules"].([]any)[0].(map[string]any)["http"].(map[string]any)["paths"].([]any)[0].(map[string]any)["backend"] = b
		}
	}
	path := func(p, typ string) func(map[string]any) {
		return func(s map[string]any) {
			e := s["rules"].([]any)[0].(map[string]any)["http"].(map[string]any)["paths"].([]any)[0].(map[string]any)
			e["path"], e["pathType"] = p, typ
		}
	}
	for name, edit := range map[string]func(map[string]any){
		"nothing":  func(s map[string]any) { delete(s, "rules") },
		"bad host": func(s map[string]any) { s["rules"].([]any)[0].(map[string]any)["host"] = "Bad_Host" },
		"no paths": func(s map[string]any) {
			s["rules"].([]any)[0].(map[string]any)["http"] = map[string]any{"paths": []any{}}
		},
		"relative":      path("app", "Prefix"),
		"glob":          path("/a*", "Exact"),
		"bad type":      path("/", "Regex"),
		"no service":    backend(map[string]any{}),
		"resource":      backend(map[string]any{"resource": map[string]any{"kind": "Bucket", "name": "b"}}),
		"bad service":   backend(map[string]any{"service": map[string]any{"name": "Web", "port": map[string]any{"number": 80}}}),
		"both ports":    backend(map[string]any{"service": map[string]any{"name": "web", "port": map[string]any{"number": 80, "name": "http"}}}),
		"no port":       backend(map[string]any{"service": map[string]any{"name": "web", "port": map[string]any{}}}),
		"bad port name": backend(map[string]any{"service": map[string]any{"name": "web", "port": map[string]any{"name": "HTTP_1"}}}),
		"bad tls host":  func(s map[string]any) { s["tls"] = []any{map[string]any{"hosts": []string{"a..b"}}} },
		"bad secret":    func(s map[string]any) { s["tls"] = []any{map[string]any{"secretName": "Bad_Secret"}} },
	} {
		if rec := do(t, h, http.MethodPost, ingPath, ingress("bad", edit)); rec.Code != 422 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	// wildcard hosts are fine
	expect(t, do(t, h, http.MethodPost, ingPath, ingress("wild", func(s map[string]any) { s["rules"].([]any)[0].(map[string]any)["host"] = "*.example.com" })), 201, "")
	expect(t, do(t, h, http.MethodPatch, ingPath+"/web/status", `{"status":{"loadBalancer":{"ingress":[{"ip":"192.0.2.1"}]}}}`, "Content-Type", mergePatch), 200, "")
	rec := do(t, h, http.MethodGet, ingPath, nil, "Accept", "application/json;as=Table;v=v1;g=meta.k8s.io")
	for _, want := range []string{`"192.0.2.1"`, `"80, 443"`, `"*.example.com"`, `"sax"`, `"*"`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("table lacks %s: %s", want, rec.Body.String())
		}
	}
}
