package apiserver

import (
	"net/http"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const coreNS = "/api/v1/namespaces/default"

func podTemplate(labels map[string]any, containers ...any) map[string]any {
	return map[string]any{"metadata": map[string]any{"labels": labels}, "spec": map[string]any{"containers": containers}}
}

var webContainer = map[string]any{"name": "web", "image": "nginx"}

func TestPodTemplates(t *testing.T) {
	_, h := testServer(t)
	runKind(t, h, kindCase{
		path: coreNS + "/podtemplates", namespaced: true, obj: map[string]any{"template": podTemplate(map[string]any{"app": "web"}, webContainer)},
		cells:   []string{"web", "nginx", "app=web"},
		invalid: map[string]map[string]any{"no containers": {"template": podTemplate(nil)}},
		update:  `{"template":{"metadata":{"labels":{"app":"web2"}}}}`,
	})
}

func TestReplicationControllers(t *testing.T) {
	_, h := testServer(t)
	rc := func(replicas int, sel map[string]any, tmpl map[string]any) map[string]any {
		sp := map[string]any{"replicas": replicas, "template": tmpl}
		if sel != nil {
			sp["selector"] = sel
		}
		return map[string]any{"spec": sp}
	}
	web := map[string]any{"app": "web"}
	path := coreNS + "/replicationcontrollers"
	runKind(t, h, kindCase{
		path: path, namespaced: true, obj: rc(2, nil, podTemplate(web, webContainer)),
		cells:         []string{"2", "0", "0"},
		fieldSelector: "status.replicas%3D0",
		invalid: map[string]map[string]any{
			"negative":    rc(-1, nil, podTemplate(web, webContainer)),
			"no template": {"spec": map[string]any{"replicas": 1, "selector": web}},
			"mismatch":    rc(1, map[string]any{"app": "db"}, podTemplate(web, webContainer)),
		},
		update:   `{"spec":{"replicas":3}}`,
		status:   `{"status":{"replicas":3,"readyReplicas":1}}`,
		statusAt: []string{"status", "replicas"}, want: float64(3),
	})
	m := expect(t, do(t, h, http.MethodPost, path, named("two", rc(1, nil, podTemplate(web, webContainer)))), 201, "")
	if dig(m, "spec", "selector", "app") != "web" || dig(m, "metadata", "labels", "app") != "web" || dig(m, "metadata", "generation") != float64(1) {
		t.Fatalf("defaults %v", m)
	}
	sc := expect(t, do(t, h, http.MethodPut, path+"/two/scale", map[string]any{"metadata": map[string]any{"name": "two", "namespace": "default"},
		"spec": map[string]any{"replicas": 4}}), 200, "")
	if dig(sc, "spec", "replicas") != float64(4) || dig(sc, "status", "selector") != "app=web" {
		t.Fatalf("scale %v", sc)
	}
	d := discovered(t, h, "/api/v1", "replicationcontrollers")
	if d["shortNames"].([]any)[0] != "rc" || d["categories"].([]any)[0] != "all" {
		t.Fatalf("discovery %v", d)
	}
}

func TestLimitRanges(t *testing.T) {
	_, h := testServer(t)
	limit := func(typ string, l map[string]any) map[string]any {
		l["type"] = typ
		return map[string]any{"spec": map[string]any{"limits": []any{l}}}
	}
	path := coreNS + "/limitranges"
	runKind(t, h, kindCase{
		path: path, namespaced: true, obj: limit("Container", map[string]any{"max": map[string]any{"cpu": "2"}, "min": map[string]any{"cpu": "100m"}}),
		cells: []string{},
		invalid: map[string]map[string]any{
			"type":       limit("Node", map[string]any{}),
			"negative":   limit("Container", map[string]any{"max": map[string]any{"cpu": "-1"}}),
			"min > max":  limit("Container", map[string]any{"max": map[string]any{"cpu": "1"}, "min": map[string]any{"cpu": "2"}}),
			"pod defs":   limit("Pod", map[string]any{"default": map[string]any{"cpu": "1"}}),
			"req > lim":  limit("Container", map[string]any{"default": map[string]any{"cpu": "1"}, "defaultRequest": map[string]any{"cpu": "2"}}),
			"duplicates": {"spec": map[string]any{"limits": []any{map[string]any{"type": "Pod"}, map[string]any{"type": "Pod"}}}},
		},
		update: `{"metadata":{"labels":{"a":"b"}}}`,
	})
	m := expect(t, do(t, h, http.MethodPost, path, named("d", limit("Container", map[string]any{"max": map[string]any{"memory": "1Gi"}, "min": map[string]any{"cpu": "100m"}}))), 201, "")
	l := dig(m, "spec", "limits").([]any)[0].(map[string]any)
	if dig(l, "default", "memory") != "1Gi" || dig(l, "defaultRequest", "memory") != "1Gi" || dig(l, "defaultRequest", "cpu") != "100m" {
		t.Fatalf("defaults %v", l)
	}
	if d := discovered(t, h, "/api/v1", "limitranges"); d["shortNames"].([]any)[0] != "limits" {
		t.Fatalf("discovery %v", d)
	}
}

func TestResourceQuotas(t *testing.T) {
	_, h := testServer(t)
	runKind(t, h, kindCase{
		path: coreNS + "/resourcequotas", namespaced: true,
		obj:   map[string]any{"spec": map[string]any{"hard": map[string]any{"pods": "10", "requests.cpu": "2", "limits.cpu": "4"}}},
		cells: []string{"pods: 0/10, requests.cpu: 0/2", "limits.cpu: 0/4"},
		invalid: map[string]map[string]any{
			"negative": {"spec": map[string]any{"hard": map[string]any{"pods": "-1"}}},
			"scope":    {"spec": map[string]any{"scopes": []any{"Sometimes"}}},
		},
		update:   `{"spec":{"hard":{"pods":"20"}}}`,
		status:   `{"status":{"used":{"pods":"3"}}}`,
		statusAt: []string{"status", "used", "pods"}, want: "3",
	})
}

func TestEndpoints(t *testing.T) {
	_, h := testServer(t)
	subset := func(ip string, ports ...any) map[string]any {
		return map[string]any{"subsets": []any{map[string]any{"addresses": []any{map[string]any{"ip": ip}}, "ports": ports}}}
	}
	port := func(name string, p int) map[string]any { return map[string]any{"name": name, "port": p} }
	runKind(t, h, kindCase{
		path: coreNS + "/endpoints", namespaced: true, obj: subset("10.0.0.1", port("http", 80), port("https", 443)),
		cells: []string{"10.0.0.1:80,10.0.0.1:443"},
		invalid: map[string]map[string]any{
			"ip":        subset("nope", port("", 80)),
			"loopback":  subset("127.0.0.1", port("", 80)),
			"port":      subset("10.0.0.1", port("", 0)),
			"unnamed":   subset("10.0.0.1", port("", 80), port("b", 81)),
			"duplicate": subset("10.0.0.1", port("a", 80), port("a", 81)),
			"protocol":  subset("10.0.0.1", map[string]any{"port": 80, "protocol": "ICMP"}),
			"empty":     {"subsets": []any{map[string]any{"ports": []any{port("", 80)}}}},
		},
		update: `{"subsets":[{"addresses":[{"ip":"10.0.0.2"}],"ports":[{"port":8080}]}]}`,
	})
	m := expect(t, do(t, h, http.MethodPost, coreNS+"/endpoints", named("many", map[string]any{"subsets": []any{map[string]any{
		"addresses": []any{map[string]any{"ip": "10.0.0.1"}, map[string]any{"ip": "fd00::1"}, map[string]any{"ip": "10.0.0.3"}, map[string]any{"ip": "10.0.0.4"}},
		"ports":     []any{map[string]any{"port": 80}}}}})), 201, "")
	if dig(m, "subsets").([]any)[0].(map[string]any)["ports"].([]any)[0].(map[string]any)["protocol"] != "TCP" {
		t.Fatalf("protocol %v", m)
	}
	tbl := expect(t, do(t, h, http.MethodGet, coreNS+"/endpoints/many", nil, "Accept", tableAccept), 200, "")
	if c := tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any)[1]; c != "10.0.0.1:80,[fd00::1]:80,10.0.0.3:80 + 1 more..." {
		t.Fatalf("cell %v", c)
	}
}

func TestComponentStatuses(t *testing.T) {
	s, h := testServer(t)
	m := expect(t, do(t, h, http.MethodGet, "/api/v1/componentstatuses", nil), 200, "")
	if m["kind"] != "ComponentStatusList" || len(names(m)) != 3 {
		t.Fatalf("list %v", m)
	}
	s.SetReadyCheck(func() error { return errStoreDown })
	cs := expect(t, do(t, h, http.MethodGet, "/api/v1/componentstatuses/etcd-0", nil), 200, "")
	if dig(cs, "conditions").([]any)[0].(map[string]any)["status"] != "False" {
		t.Fatalf("etcd-0 %v", cs)
	}
	tbl := expect(t, do(t, h, http.MethodGet, "/api/v1/componentstatuses", nil, "Accept", tableAccept), 200, "")
	if row := tbl["rows"].([]any)[1].(map[string]any)["cells"].([]any); len(row) != 4 || row[1] != "Unhealthy" {
		t.Fatalf("table %v", row)
	}
	expect(t, do(t, h, http.MethodGet, "/api/v1/componentstatuses/nope", nil), 404, metav1.StatusReasonNotFound)
	expect(t, do(t, h, http.MethodDelete, "/api/v1/componentstatuses/scheduler", nil), 405, metav1.StatusReasonMethodNotAllowed)
	if d := discovered(t, h, "/api/v1", "componentstatuses"); len(d["verbs"].([]any)) != 2 {
		t.Fatalf("discovery %v", d)
	}
}

type storeDown struct{}

func (storeDown) Error() string { return "no quorum" }

var errStoreDown error = storeDown{}
