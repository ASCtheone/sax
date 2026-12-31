package agent

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func TestConfigAndSecrets(t *testing.T) {
	e := start(t)
	ctx := e.ctx
	if _, err := e.client.CoreV1().ConfigMaps("default").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "cfg"},
		Data: map[string]string{"mode": "fast", "app.conf": "x=1"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.client.CoreV1().Secrets("default").Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "sec"},
		Data: map[string][]byte{"token": []byte("s3cr3t")}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	mode := int32(0o400)
	yes := true
	p := simple("cfg", "app")
	p.Spec.Volumes = []corev1.Volume{
		{Name: "conf", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "cfg"},
			Items: []corev1.KeyToPath{{Key: "app.conf", Path: "etc/app.conf"}}}}},
		{Name: "sec", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "sec", DefaultMode: &mode}}},
		{Name: "opt", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "nope", Optional: &yes}}},
		{Name: "mem", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}},
		{Name: "host", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/srv/data"}}},
	}
	c := &p.Spec.Containers[0]
	c.VolumeMounts = []corev1.VolumeMount{{Name: "conf", MountPath: "/conf"}, {Name: "sec", MountPath: "/sec"},
		{Name: "mem", MountPath: "/tmp"}, {Name: "host", MountPath: "/data", ReadOnly: true}}
	c.EnvFrom = []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "cfg"}}, Prefix: "CFG_"},
		{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "nope"}, Optional: &yes}}}
	c.Env = []corev1.EnvVar{
		{Name: "TOKEN", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "sec"}, Key: "token"}}},
		{Name: "MODE", ValueFrom: &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "cfg"}, Key: "mode"}}},
		{Name: "MISSING", ValueFrom: &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "cfg"}, Key: "zzz", Optional: &yes}}},
		{Name: "NS", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.namespace"}}},
		{Name: "NODE", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "spec.nodeName"}}},
	}
	pod := e.create(p)
	e.waitPod("cfg", "running", phase(corev1.PodRunning))
	s := e.engine.running("c0")[0]
	if got := strings.Join(s.Env, ","); got != "CFG_app.conf=x=1,CFG_mode=fast,TOKEN=s3cr3t,MODE=fast,MISSING=,NS=default,NODE=node-1" {
		t.Errorf("env %s", got)
	}
	conf, sec := volumeName(pod, "conf"), volumeName(pod, "sec")
	wantBinds := []string{conf + ":/conf:ro", sec + ":/sec:ro", "/srv/data:/data:ro"}
	if strings.Join(withoutAgentFiles(s.Binds), " ") != strings.Join(wantBinds, " ") || (s.Tmpfs["/tmp"] != "rw" && !slices.ContainsFunc(s.Binds, func(b string) bool { return strings.HasSuffix(b, "/memory/mem:/tmp") })) {
		t.Errorf("binds %v tmpfs %v", s.Binds, s.Tmpfs)
	}
	files := func(vol string) map[string]string {
		e.engine.mu.Lock()
		defer e.engine.mu.Unlock()
		out := map[string]string{}
		for k, v := range e.engine.volumes[vol].files {
			out[k] = v
		}
		return out
	}
	if f := files(conf); len(f) != 1 || f["etc/app.conf"] != "x=1 644" {
		t.Errorf("conf files %v", f)
	}
	if f := files(sec); f["token"] != "s3cr3t 400" {
		t.Errorf("secret files %v", f)
	}
	// a ConfigMap's change reaches its volume
	cm, _ := e.client.CoreV1().ConfigMaps("default").Get(ctx, "cfg", metav1.GetOptions{})
	cm.Data["app.conf"] = "x=2"
	if _, err := e.client.CoreV1().ConfigMaps("default").Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	e.eventually("the volume is updated", func() error {
		if f := files(conf); f["etc/app.conf"] != "x=2 644" {
			return fmt.Errorf("%v", f)
		}
		return nil
	})
}

func TestBadConfig(t *testing.T) {
	e := start(t)
	p := simple("badcfg", "app")
	p.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "X", ValueFrom: &corev1.EnvVarSource{
		SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "absent"}, Key: "k"}}}}
	e.create(p)
	e.waitPod("badcfg", "CreateContainerConfigError", func(p *corev1.Pod) error {
		cs := p.Status.ContainerStatuses
		if len(cs) == 0 || cs[0].State.Waiting == nil || cs[0].State.Waiting.Reason != "CreateContainerConfigError" {
			return fmt.Errorf("%+v", cs)
		}
		return nil
	})
	v := simple("badvol", "app")
	v.Spec.Volumes = []corev1.Volume{{Name: "c", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
		LocalObjectReference: corev1.LocalObjectReference{Name: "absent"}}}}}
	e.create(v)
	e.waitPod("badvol", "waiting on its volume", func(p *corev1.Pod) error {
		cs := p.Status.ContainerStatuses
		if len(cs) == 0 || cs[0].State.Waiting == nil || !strings.Contains(cs[0].State.Waiting.Message, "configmap absent") {
			return fmt.Errorf("%+v", cs)
		}
		return nil
	})
}

func TestProbes(t *testing.T) {
	e := start(t)
	p := simple("probed", "app")
	p.Spec.Containers[0].ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"ready"}}}, PeriodSeconds: 1, FailureThreshold: 1}
	p.Spec.Containers[0].LivenessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"alive"}}}, PeriodSeconds: 1, FailureThreshold: 1}
	e.engine.setExec("c0", 1) // not ready, nor alive: it restarts
	e.create(p)
	e.waitPod("probed", "restarted by liveness", func(p *corev1.Pod) error {
		cs := p.Status.ContainerStatuses
		if len(cs) == 0 || cs[0].RestartCount < 1 {
			return fmt.Errorf("%+v", cs)
		}
		if err := ready(p); err == nil {
			return fmt.Errorf("ready while failing")
		}
		return nil
	})
	e.engine.setExec("c0", 0)
	e.waitPod("probed", "ready", ready)
}

func TestStartupProbe(t *testing.T) {
	pr := newProber(&corev1.Container{StartupProbe: &corev1.Probe{}})
	c := &corev1.Container{StartupProbe: &corev1.Probe{PeriodSeconds: 1, FailureThreshold: 2, InitialDelaySeconds: 1}}
	since := time.Unix(1000, 0)
	fail := func(context.Context, *corev1.Probe) error { return fmt.Errorf("no") }
	ok := func(context.Context, *corev1.Probe) error { return nil }
	if v := pr.run(context.Background(), c, since, since, fail); v.kill || pr.started {
		t.Fatalf("probed before its delay: %+v", v)
	}
	if v := pr.run(context.Background(), c, since, since.Add(time.Second), fail); v.kill {
		t.Fatalf("killed after one failure")
	}
	if v := pr.run(context.Background(), c, since, since.Add(1500*time.Millisecond), fail); v.kill {
		t.Fatalf("probed again within its period")
	}
	if v := pr.run(context.Background(), c, since, since.Add(2*time.Second), ok); v.kill || !pr.started {
		t.Fatalf("not started: %+v", v)
	}
	pr2 := newProber(c)
	pr2.run(context.Background(), c, since, since.Add(time.Second), fail)
	if v := pr2.run(context.Background(), c, since, since.Add(2*time.Second), fail); !v.kill || !strings.Contains(v.why, "startup") {
		t.Fatalf("not killed: %+v", v)
	}
}

func TestNetworkProbes(t *testing.T) {
	srv := httptestServer(t)
	host, port := srv.host, srv.port
	c := &corev1.Container{Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: int32(port)}}}
	do := probeVia(newFakeEngine(), "x", c, host)
	ctx := context.Background()
	cases := []struct {
		name string
		p    corev1.ProbeHandler
		ok   bool
	}{
		{"http ok", corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "healthz", Port: intstr.FromString("http"),
			HTTPHeaders: []corev1.HTTPHeader{{Name: "X-Want", Value: "200"}, {Name: "Host", Value: "example.com"}}}}, true},
		{"http 500", corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/", Port: intstr.FromInt32(int32(port)),
			HTTPHeaders: []corev1.HTTPHeader{{Name: "X-Want", Value: "500"}}}}, false},
		{"http bad port name", corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Port: intstr.FromString("nope")}}, false},
		{"tcp ok", corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromString(fmt.Sprint(port))}}, true},
		{"tcp closed", corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(1), Host: host}}, false},
		{"grpc port", corev1.ProbeHandler{GRPC: &corev1.GRPCAction{Port: int32(port)}}, true},
		{"exec on a missing container", corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"x"}}}, false},
	}
	for _, tc := range cases {
		err := do(ctx, &corev1.Probe{ProbeHandler: tc.p})
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	if srv.lastHost() != "example.com" {
		t.Errorf("host header %q", srv.lastHost())
	}
}

func TestVolumeFiles(t *testing.T) {
	data := map[string][]byte{"a": []byte("1")}
	if _, err := volumeFiles(data, []corev1.KeyToPath{{Key: "b", Path: "b"}}, nil, false); err == nil {
		t.Error("a missing key passed")
	}
	// optional: a missing key is left out, the others kept
	if f, err := volumeFiles(data, []corev1.KeyToPath{{Key: "b", Path: "b"}, {Key: "a", Path: "a"}}, nil, true); err != nil || len(f) != 1 || f["a"].data == nil {
		t.Errorf("optional: %v %v", f, err)
	}
	if _, err := volumeFiles(data, []corev1.KeyToPath{{Key: "a", Path: "../x"}}, nil, false); err == nil {
		t.Error("a path out of the volume passed")
	}
	m := int32(0o600)
	f, err := volumeFiles(data, []corev1.KeyToPath{{Key: "a", Path: "d/e/a", Mode: &m}}, nil, false)
	if err != nil || f["d/e/a"].mode != 0o600 {
		t.Fatalf("%v %v", f, err)
	}
	b, sum, err := tarOf(f)
	if err != nil || len(b) == 0 || len(sum) != 64 {
		t.Fatal(err)
	}
	_, sum2, _ := tarOf(f)
	if sum != sum2 {
		t.Error("the tar isn't the same twice")
	}
}

func TestSpecDetails(t *testing.T) {
	uid, gid := int64(1000), int64(2000)
	if user(&uid, nil) != "1000" || user(&uid, &gid) != "1000:2000" || user(nil, &gid) != "" {
		t.Error("user")
	}
	if expand("$(A)-$$(A)-$(B)", map[string]string{"A": "x"}) != "x-$(A)-$(B)" {
		t.Errorf("expand %q", expand("$(A)-$$(A)-$(B)", map[string]string{"A": "x"}))
	}
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Annotations: map[string]string{"a": "b"}}}
	for field, want := range map[string]string{"metadata.annotations['a']": "b", "metadata.uid": "", "spec.serviceAccountName": "", "status.hostIP": ""} {
		if got, err := podField(p, field, ""); err != nil || got != want {
			t.Errorf("%s: %q %v", field, got, err)
		}
	}
	if _, err := podField(p, "spec.bogus", ""); err == nil {
		t.Error("an unknown field passed")
	}
	if _, err := envValue(context.Background(), nil, p, nil, &corev1.EnvVarSource{ResourceFieldRef: &corev1.ResourceFieldSelector{}}, "", nil); err == nil {
		t.Error("resourceFieldRef passed")
	}
	c := &corev1.Container{VolumeMounts: []corev1.VolumeMount{{Name: "x", MountPath: "/x"}}}
	if _, _, err := mounts(p, c, nil, nil); err == nil {
		t.Error("a mount of no volume passed")
	}
	p.Spec.Volumes = []corev1.Volume{{Name: "x", VolumeSource: corev1.VolumeSource{NFS: &corev1.NFSVolumeSource{}}}}
	if _, _, err := mounts(p, c, nil, nil); err == nil {
		t.Error("an nfs volume passed")
	}
	c.VolumeMounts[0].SubPath = "s"
	if _, _, err := mounts(p, c, nil, nil); err == nil {
		t.Error("a subPath of an nfs volume passed")
	}
	for in, want := range map[string]string{"x86_64": "amd64", "aarch64": "arm64", "riscv64": "riscv64"} {
		if archOf(in) != want {
			t.Errorf("arch %s", in)
		}
	}
	if primaryIP() == "" {
		t.Log("no primary IP here")
	}
}
