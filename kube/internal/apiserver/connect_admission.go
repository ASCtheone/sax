package apiserver

import (
	"net/http"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// admitConnect runs the validating admitters on an exec, attach or
// port-forward (operation CONNECT, the object its options), as
// Kubernetes does before it connects: a webhook may refuse it.
func (s *Server) admitConnect(r *http.Request, t target) error {
	opts := connectOptions(t.sub, r)
	if opts == nil {
		return nil
	}
	u, _ := UserFrom(r.Context())
	req := AdmissionRequest{
		Operation: OpConnect, Kind: corev1.SchemeGroupVersion.WithKind(opts.GetObjectKind().GroupVersionKind().Kind),
		Resource: corev1.SchemeGroupVersion.WithResource("pods"), Subresource: t.sub,
		Namespace: t.ns, Name: t.name, User: u, Object: opts,
	}
	for _, a := range s.admitters {
		if err := a.Validate(r.Context(), req); err != nil {
			return admissionErr(t, t.name, err)
		}
	}
	return nil
}

// connectOptions is a connect's options from its query, with their kind:
// PodAttachOptions, PodExecOptions or PodPortForwardOptions.
func connectOptions(sub string, r *http.Request) runtime.Object {
	q := r.URL.Query()
	flag := func(name string) bool { b, _ := strconv.ParseBool(q.Get(name)); return b }
	typeMeta := func(kind string) metav1.TypeMeta {
		return metav1.TypeMeta{APIVersion: corev1.SchemeGroupVersion.String(), Kind: kind}
	}
	switch sub {
	case "attach":
		return &corev1.PodAttachOptions{TypeMeta: typeMeta("PodAttachOptions"), Stdin: flag("stdin"), Stdout: flag("stdout"),
			Stderr: flag("stderr"), TTY: flag("tty"), Container: q.Get("container")}
	case "exec":
		return &corev1.PodExecOptions{TypeMeta: typeMeta("PodExecOptions"), Stdin: flag("stdin"), Stdout: flag("stdout"),
			Stderr: flag("stderr"), TTY: flag("tty"), Container: q.Get("container"), Command: q["command"]}
	case "portforward":
		o := &corev1.PodPortForwardOptions{TypeMeta: typeMeta("PodPortForwardOptions")}
		for _, p := range q["ports"] {
			if n, err := strconv.ParseInt(p, 10, 32); err == nil {
				o.Ports = append(o.Ports, int32(n))
			}
		}
		return o
	}
	return nil
}
