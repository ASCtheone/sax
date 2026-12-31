package dashboard

import (
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"
)

// forbid makes the typed fake refuse verb on resource as RBAC would.
func forbid(r *rig, verb, res string) {
	r.kube.PrependReactor(verb, res, func(a k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: res}, "",
			errString(`User "dev" cannot `+verb+` resource "`+res+`"`))
	})
}

func ptr[T any](v T) *T { return &v }

func meta(ns, name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Namespace: ns, Name: name, CreationTimestamp: metav1.NewTime(testNow.Add(-time.Hour))}
}

func template() corev1.PodTemplateSpec {
	return corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "nginx:1"}}}}
}

func TestWorkloadsListsEveryKind(t *testing.T) {
	r := newRig(t, []runtime.Object{
		&appsv1.Deployment{ObjectMeta: meta("default", "web"), Spec: appsv1.DeploymentSpec{Replicas: ptr(int32(3)), Template: template()},
			Status: appsv1.DeploymentStatus{Replicas: 3, UpdatedReplicas: 3, ReadyReplicas: 3, AvailableReplicas: 3}},
		&appsv1.Deployment{ObjectMeta: meta("default", "roll"), Spec: appsv1.DeploymentSpec{Template: template()},
			Status: appsv1.DeploymentStatus{Replicas: 2, UpdatedReplicas: 1}},
		&appsv1.StatefulSet{ObjectMeta: meta("default", "db"), Spec: appsv1.StatefulSetSpec{Replicas: ptr(int32(2)), Template: template()},
			Status: appsv1.StatefulSetStatus{ReadyReplicas: 1}},
		&appsv1.DaemonSet{ObjectMeta: meta("kube-system", "agent"), Spec: appsv1.DaemonSetSpec{Template: template()},
			Status: appsv1.DaemonSetStatus{NumberReady: 3, DesiredNumberScheduled: 3}},
		&batchv1.Job{ObjectMeta: meta("default", "once"), Spec: batchv1.JobSpec{Template: template()},
			Status: batchv1.JobStatus{Succeeded: 1, Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}}},
		&batchv1.CronJob{ObjectMeta: meta("default", "nightly"), Spec: batchv1.CronJobSpec{Schedule: "0 3 * * *", Suspend: ptr(true),
			JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Template: template()}}}},
	})
	var rows []workloadRow
	r.get(t, "/api/workloads", &rows)
	got := map[string]workloadRow{}
	for _, w := range rows {
		got[w.Kind+"/"+w.Ref.Name] = w
	}
	checks := map[string]string{
		"Deployment/web": "3/3 Available", "Deployment/roll": "0/1 Rolling out", "StatefulSet/db": "1/2 Unavailable",
		"DaemonSet/agent": "3/3 Available", "Job/once": "1/1 Complete", "CronJob/nightly": "0 active Suspended",
	}
	for k, want := range checks {
		w, ok := got[k]
		if !ok || w.Ready+" "+w.Status != want {
			t.Errorf("%s: %q %q, want %q", k, w.Ready, w.Status, want)
		}
	}
	if w := got["Deployment/web"]; !w.Scalable || !w.Restartable || *w.Replicas != 3 || w.Images[0] != "nginx:1" || w.Ref.Group != "apps" {
		t.Errorf("web %+v", w)
	}
	if w := got["DaemonSet/agent"]; w.Scalable || !w.Restartable {
		t.Errorf("a DaemonSet restarts but does not scale: %+v", w)
	}
	if rows[0].Ref.Namespace != "default" || rows[len(rows)-1].Ref.Namespace != "kube-system" {
		t.Error("sorted by namespace")
	}
	r.get(t, "/api/workloads?ns=kube-system", &rows)
	if len(rows) != 1 {
		t.Errorf("one namespace: %d rows", len(rows))
	}
}

func TestWorkloadsPassesRefusalsOn(t *testing.T) {
	for _, res := range []string{"deployments", "statefulsets", "daemonsets", "jobs", "cronjobs"} {
		r := newRig(t, nil)
		forbid(r, "list", res)
		rec := r.do(t, "GET", "/api/workloads", "", true)
		if rec.Code != 403 || !strings.Contains(rec.Body.String(), `cannot list resource \"`+res) {
			t.Errorf("%s: %d %s", res, rec.Code, rec.Body)
		}
	}
}

func TestStatuses(t *testing.T) {
	stalled := &appsv1.Deployment{Status: appsv1.DeploymentStatus{Conditions: []appsv1.DeploymentCondition{
		{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded"}}}}
	if s := deploymentStatus(stalled); s != "Stalled: ProgressDeadlineExceeded" {
		t.Error(s)
	}
	if s := deploymentStatus(&appsv1.Deployment{Status: appsv1.DeploymentStatus{UpdatedReplicas: 1}}); s != "Unavailable" {
		t.Error(s)
	}
	for want, j := range map[string]*batchv1.Job{
		"Failed: BackoffLimitExceeded": failedJob(),
		"Suspended":                    {Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobSuspended, Status: corev1.ConditionTrue}}}},
		"Running (2 active, 1 failed)": {Status: batchv1.JobStatus{Active: 2, Failed: 1}},
	} {
		if s := jobStatus(j); s != want {
			t.Errorf("%q, want %q", s, want)
		}
	}
	term := pod("ns", "p", "n", corev1.PodRunning)
	term.DeletionTimestamp = ptr(metav1.NewTime(testNow))
	initWait := pod("ns", "p", "n", corev1.PodPending)
	initWait.Status.InitContainerStatuses = []corev1.ContainerStatus{waiting("ErrImagePull")}
	dead := pod("ns", "p", "n", corev1.PodRunning, corev1.ContainerStatus{State: corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{Reason: "Error"}}})
	evicted := pod("ns", "p", "n", corev1.PodFailed)
	evicted.Status.Reason = "Evicted"
	for want, p := range map[string]*corev1.Pod{"Terminating": term, "Init:ErrImagePull": initWait, "Error": dead,
		"Evicted": evicted, "CrashLoopBackOff": pod("ns", "p", "n", corev1.PodRunning, waiting("CrashLoopBackOff"))} {
		if s := podStatus(p); s != want {
			t.Errorf("%q, want %q", s, want)
		}
	}
}

func TestPodsServicesIngressesClaims(t *testing.T) {
	r := newRig(t, []runtime.Object{
		pod("default", "web-1", "node-1", corev1.PodRunning, corev1.ContainerStatus{Name: "app", Ready: true, RestartCount: 2,
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}),
		&corev1.Service{ObjectMeta: meta("default", "web"), Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeNodePort, ClusterIP: "10.96.0.10",
			Ports: []corev1.ServicePort{{Port: 80, NodePort: 30080, Protocol: corev1.ProtocolTCP}, {Port: 53, Protocol: corev1.ProtocolUDP}}},
			Status: corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{Ingress: []corev1.LoadBalancerIngress{{IP: "1.2.3.4"}}}}},
		&networkingv1.Ingress{ObjectMeta: meta("default", "web"), Spec: networkingv1.IngressSpec{IngressClassName: ptr("sax"),
			TLS: []networkingv1.IngressTLS{{Hosts: []string{"a.example"}}},
			Rules: []networkingv1.IngressRule{{Host: "a.example", IngressRuleValue: networkingv1.IngressRuleValue{HTTP: &networkingv1.HTTPIngressRuleValue{
				Paths: []networkingv1.HTTPIngressPath{{Path: "/", Backend: networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{
					Name: "web", Port: networkingv1.ServiceBackendPort{Number: 80}}}}}}}}, {Host: "no-http"}}}},
		&corev1.PersistentVolumeClaim{ObjectMeta: meta("default", "data"), Spec: corev1.PersistentVolumeClaimSpec{
			VolumeName: "pv-1", StorageClassName: ptr("local-path"), AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}},
			Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound, Capacity: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}}},
	})
	var pods []podRow
	r.get(t, "/api/pods?ns=default", &pods)
	if len(pods) != 1 || pods[0].Ready != "1/1" || pods[0].Restarts != 2 || pods[0].Node != "node-1" || pods[0].Status != "Running" ||
		pods[0].Containers[0] != "app" || pods[0].Ref.Resource != "pods" {
		t.Errorf("pods %+v", pods)
	}
	var svcs []serviceRow
	r.get(t, "/api/services", &svcs)
	if len(svcs) != 1 || strings.Join(svcs[0].Ports, ",") != "80:30080/TCP,53/UDP" || svcs[0].External[0] != "1.2.3.4" {
		t.Errorf("services %+v", svcs)
	}
	var ings []ingressRow
	r.get(t, "/api/ingresses", &ings)
	if len(ings) != 1 || ings[0].Class != "sax" || !ings[0].TLS || len(ings[0].Rules) != 1 || ings[0].Rules[0] != "a.example/ → web:80" {
		t.Errorf("ingresses %+v", ings)
	}
	var claims []claimRow
	r.get(t, "/api/claims", &claims)
	if len(claims) != 1 || claims[0].Status != "Bound" || claims[0].Capacity != "1Gi" || claims[0].StorageClass != "local-path" ||
		claims[0].AccessModes[0] != "ReadWriteOnce" {
		t.Errorf("claims %+v", claims)
	}
	for path, res := range map[string]string{"/api/pods": "pods", "/api/services": "services", "/api/ingresses": "ingresses",
		"/api/claims": "persistentvolumeclaims", "/api/events": "events"} {
		forbid(r, "list", res)
		if rec := r.do(t, "GET", path, "", true); rec.Code != 403 {
			t.Errorf("%s refused: %d", path, rec.Code)
		}
	}
}

func TestEventsNewestFirstAndBounded(t *testing.T) {
	var objs []runtime.Object
	for i := range maxEvents + 5 {
		e := &corev1.Event{ObjectMeta: meta("default", "e"+string(rune('a'+i%26))+strings.Repeat("x", i/26)),
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "web-1"}, Reason: "Pulled", Type: "Normal",
			LastTimestamp: metav1.NewTime(testNow.Add(time.Duration(i) * time.Second))}
		objs = append(objs, e)
	}
	objs = append(objs, &corev1.Event{ObjectMeta: meta("default", "newest"), InvolvedObject: corev1.ObjectReference{Kind: "Node", Name: "n"},
		EventTime: metav1.NewMicroTime(testNow.Add(time.Hour))})
	// an events.k8s.io/v1 series: its count and last time are the series'
	objs = append(objs, &corev1.Event{ObjectMeta: meta("default", "repeated"), InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "web-2"},
		EventTime: metav1.NewMicroTime(testNow), Series: &corev1.EventSeries{Count: 5, LastObservedTime: metav1.NewMicroTime(testNow.Add(30 * time.Minute))}})
	r := newRig(t, objs)
	var rows []eventRow
	r.get(t, "/api/events", &rows)
	if len(rows) != maxEvents || rows[0].Ref.Name != "newest" || rows[0].Object != "node/n" || rows[0].Count != 1 {
		t.Errorf("%d rows, first %+v", len(rows), rows[0])
	}
	if rows[1].Ref.Name != "repeated" || rows[1].Count != 5 {
		t.Errorf("second %+v", rows[1])
	}
	r.kube.PrependReactor("list", "events", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "events"}, "")
	})
	r.get(t, "/api/events", &rows)
	if len(rows) != 0 {
		t.Errorf("a server without events: %d rows", len(rows))
	}
	if !eventTime(&corev1.Event{ObjectMeta: meta("", "x")}).Equal(testNow.Add(-time.Hour)) {
		t.Error("an event with no times: its creation")
	}
}
