package agent

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// A downward API volume has all the pod's labels or annotations, as
// kubelet writes them.
func TestDownwardLabelsAndAnnotations(t *testing.T) {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p",
		Labels:      map[string]string{"key2": "value2", "key1": "value1"},
		Annotations: map[string]string{"builder": "bar", "q": `say "hi"` + "\n"}}}
	files, err := downwardFiles(p, []corev1.DownwardAPIVolumeFile{
		{Path: "labels", FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.labels"}},
		{Path: "annotations", FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.annotations"}},
		{Path: "name", FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct{ path, want string }{
		{"labels", "key1=\"value1\"\nkey2=\"value2\""},
		{"annotations", "builder=\"bar\"\nq=\"say \\\"hi\\\"\\n\""},
		{"name", "p"},
	}
	for _, tt := range tests {
		if got := string(files[tt.path].data); got != tt.want {
			t.Errorf("%s = %q, want %q", tt.path, got, tt.want)
		}
	}
	if formatMap(nil) != "" {
		t.Error("an empty map")
	}
}
