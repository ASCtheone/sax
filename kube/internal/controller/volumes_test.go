package controller

import (
	"fmt"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/asc/sax/kube/internal/apiserver"
)

func (c *cluster) createPV(name, size, class string, edit func(*corev1.PersistentVolume)) {
	c.t.Helper()
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: corev1.PersistentVolumeSpec{
		Capacity:               corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)},
		AccessModes:            []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
		StorageClassName:       class,
		PersistentVolumeSource: corev1.PersistentVolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/data/" + name}},
	}}
	if edit != nil {
		edit(pv)
	}
	if _, err := c.client.CoreV1().PersistentVolumes().Create(c.ctx, pv, metav1.CreateOptions{}); err != nil {
		c.t.Fatal(err)
	}
}

func claimSpec(size string, class *string) corev1.PersistentVolumeClaimSpec {
	return corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, StorageClassName: class,
		Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)}}}
}

func (c *cluster) createPVC(name, size string, class *string) {
	c.t.Helper()
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}, Spec: claimSpec(size, class)}
	if _, err := c.client.CoreV1().PersistentVolumeClaims("default").Create(c.ctx, pvc, metav1.CreateOptions{}); err != nil {
		c.t.Fatal(err)
	}
}

// claimIs waits for the claim to be bound to volume ("" for pending).
func (c *cluster) claimIs(name, volume string) *corev1.PersistentVolumeClaim {
	c.t.Helper()
	var pvc *corev1.PersistentVolumeClaim
	c.eventually(fmt.Sprintf("claim %s bound to %q", name, volume), func() (bool, string) {
		var err error
		pvc, err = c.client.CoreV1().PersistentVolumeClaims("default").Get(c.ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err.Error()
		}
		want := corev1.ClaimBound
		if volume == "" {
			want = corev1.ClaimPending
		}
		return pvc.Status.Phase == want && pvc.Spec.VolumeName == volume, fmt.Sprintf("%s %q", pvc.Status.Phase, pvc.Spec.VolumeName)
	})
	return pvc
}

func (c *cluster) volumePhase(name string, phase corev1.PersistentVolumePhase) *corev1.PersistentVolume {
	c.t.Helper()
	var pv *corev1.PersistentVolume
	c.eventually(fmt.Sprintf("volume %s %s", name, phase), func() (bool, string) {
		var err error
		pv, err = c.client.CoreV1().PersistentVolumes().Get(c.ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err.Error()
		}
		return pv.Status.Phase == phase, string(pv.Status.Phase)
	})
	return pv
}

func (c *cluster) podScheduled(name string) *corev1.Pod {
	c.t.Helper()
	var p *corev1.Pod
	c.eventually("pod "+name+" scheduled", func() (bool, string) {
		var err error
		p, err = c.client.CoreV1().Pods("default").Get(c.ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err.Error()
		}
		return p.Spec.NodeName != "", fmt.Sprint(p.Status.Conditions)
	})
	return p
}

func TestStaticVolumes(t *testing.T) {
	c := threeNodes(t)
	none := ptr("")
	c.createPV("small", "1Gi", "", nil)
	c.createPV("big", "5Gi", "", nil)
	c.createPV("fast", "5Gi", "fast", nil)
	c.volumePhase("small", corev1.VolumeAvailable)
	// the smallest that fits, of its class
	c.createPVC("two", "2Gi", none)
	pvc := c.claimIs("two", "big")
	if q := pvc.Status.Capacity[corev1.ResourceStorage]; q.String() != "5Gi" || len(pvc.Status.AccessModes) != 1 {
		t.Fatalf("claim status %+v", pvc.Status)
	}
	pv := c.volumePhase("big", corev1.VolumeBound)
	if r := pv.Spec.ClaimRef; r == nil || r.Name != "two" || r.UID != pvc.UID {
		t.Fatalf("claimRef %+v", pv.Spec.ClaimRef)
	}
	// nothing left that fits: it waits, and a pod of it can't be scheduled
	c.createPVC("ten", "10Gi", none)
	c.claimIs("ten", "")
	pod := podFromTemplate("user", template("user", "a:1"))
	pod.Spec.Volumes = []corev1.Volume{{Name: "d", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "ten"}}}}
	if _, err := c.client.CoreV1().Pods("default").Create(c.ctx, pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("user unschedulable", func() (bool, string) {
		p, _ := c.client.CoreV1().Pods("default").Get(c.ctx, "user", metav1.GetOptions{})
		for _, cond := range p.Status.Conditions {
			if cond.Reason == corev1.PodReasonUnschedulable && cond.Message == "pod has unbound immediate PersistentVolumeClaims" {
				return true, ""
			}
		}
		return false, fmt.Sprint(p.Status.Conditions)
	})
	// a new volume that fits binds it, and the pod goes where it is
	c.createPV("huge", "20Gi", "", func(pv *corev1.PersistentVolume) {
		pv.Spec.NodeAffinity = &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
			MatchExpressions: []corev1.NodeSelectorRequirement{{Key: corev1.LabelHostname, Operator: corev1.NodeSelectorOpIn, Values: []string{"n3"}}}}}}}
	})
	c.claimIs("ten", "huge")
	if p := c.podScheduled("user"); p.Spec.NodeName != "n3" {
		t.Fatalf("user on %s, its volume on n3", p.Spec.NodeName)
	}
	// a volume bound to a claim by name waits for it
	c.createPV("mine", "1Gi", "", func(pv *corev1.PersistentVolume) {
		pv.Spec.ClaimRef = &corev1.ObjectReference{Namespace: "default", Name: "later"}
	})
	c.volumePhase("mine", corev1.VolumeAvailable)
	c.createPVC("later", "1Gi", none)
	c.claimIs("later", "mine")
	// a claim gone leaves its volume Released (Retain)
	if err := c.client.CoreV1().PersistentVolumeClaims("default").Delete(c.ctx, "two", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.volumePhase("big", corev1.VolumeReleased)
	// a Delete one not provisioned here: nothing deletes it
	c.createPVC("again", "1Gi", none)
	c.claimIs("again", "small")
	_, err := c.client.CoreV1().PersistentVolumes().Patch(c.ctx, "small", "application/merge-patch+json", []byte(`{"spec":{"persistentVolumeReclaimPolicy":"Delete"}}`), metav1.PatchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.client.CoreV1().PersistentVolumeClaims("default").Delete(c.ctx, "again", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.volumePhase("small", corev1.VolumeFailed)
	// a claim of a missing volume is Lost
	c.createPVC("lost", "1Gi", none)
	if _, err := c.client.CoreV1().PersistentVolumeClaims("default").Patch(c.ctx, "lost", "application/merge-patch+json", []byte(`{"spec":{"volumeName":"nope"}}`), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("lost is Lost", func() (bool, string) {
		p, _ := c.client.CoreV1().PersistentVolumeClaims("default").Get(c.ctx, "lost", metav1.GetOptions{})
		return p.Status.Phase == corev1.ClaimLost, string(p.Status.Phase)
	})
}

func (c *cluster) localPathClass() {
	c.t.Helper()
	del, wait := corev1.PersistentVolumeReclaimDelete, storagev1.VolumeBindingWaitForFirstConsumer
	sc := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: apiserver.LocalPathClass}, Provisioner: apiserver.LocalPathProvisioner,
		ReclaimPolicy: &del, VolumeBindingMode: &wait, Parameters: map[string]string{"path": "/srv/k"}}
	if _, err := c.client.StorageV1().StorageClasses().Create(c.ctx, sc, metav1.CreateOptions{}); err != nil {
		c.t.Fatal(err)
	}
}

func TestLocalPathStatefulSet(t *testing.T) {
	c := threeNodes(t)
	c.localPathClass()
	class := ptr(apiserver.LocalPathClass)
	c.createSTS(newStatefulSet("db", 2, "db:1", func(s *appsv1.StatefulSetSpec) {
		s.VolumeClaimTemplates = []corev1.PersistentVolumeClaim{{ObjectMeta: metav1.ObjectMeta{Name: "data"}, Spec: claimSpec("1Gi", class)}}
		s.PersistentVolumeClaimRetentionPolicy = &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{
			WhenDeleted: appsv1.RetainPersistentVolumeClaimRetentionPolicyType, WhenScaled: appsv1.DeletePersistentVolumeClaimRetentionPolicyType}
	}))
	c.membersAre("db", "db-0:db:1", "db-1:db:1")
	nodes := map[string]string{}
	for _, n := range []string{"0", "1"} {
		pvc := c.claimIs("data-db-"+n, "pvc-"+string(mustClaim(c, "data-db-"+n).UID))
		pod := c.podScheduled("db-" + n)
		if pvc.Annotations[SelectedNodeAnnotation] != pod.Spec.NodeName || pvc.Labels["app"] != "db" {
			t.Fatalf("claim %s: %v %v, pod on %s", pvc.Name, pvc.Annotations, pvc.Labels, pod.Spec.NodeName)
		}
		if v := pod.Spec.Volumes[len(pod.Spec.Volumes)-1]; v.Name != "data" || v.PersistentVolumeClaim.ClaimName != pvc.Name {
			t.Fatalf("pod volumes %+v", pod.Spec.Volumes)
		}
		pv := c.volumePhase(pvc.Spec.VolumeName, corev1.VolumeBound)
		if pv.Spec.HostPath.Path != fmt.Sprintf("/srv/k/%s_default_%s", pv.Name, pvc.Name) || !volumeOnNode(pv, pod.Spec.NodeName) ||
			volumeOnNode(pv, "elsewhere") || pv.Spec.PersistentVolumeReclaimPolicy != corev1.PersistentVolumeReclaimDelete {
			t.Fatalf("volume %+v", pv.Spec)
		}
		nodes[n] = pod.Spec.NodeName
	}
	// a replaced pod goes back to its volume's node
	zero := int64(0)
	if err := c.client.CoreV1().Pods("default").Delete(c.ctx, "db-0", metav1.DeleteOptions{GracePeriodSeconds: &zero}); err != nil {
		t.Fatal(err)
	}
	c.eventually("db-0 back on "+nodes["0"], func() (bool, string) {
		p, err := c.client.CoreV1().Pods("default").Get(c.ctx, "db-0", metav1.GetOptions{})
		if err != nil {
			return false, err.Error()
		}
		return p.DeletionTimestamp == nil && p.Spec.NodeName == nodes["0"], p.Spec.NodeName
	})
	// scaled down: db-1's claim goes with it, its volume is released
	pv1 := mustClaim(c, "data-db-1").Spec.VolumeName
	c.changeSTS("db", func(s *appsv1.StatefulSet) { s.Spec.Replicas = ptr(int32(1)) })
	c.membersAre("db", "db-0:db:1")
	c.eventually("data-db-1 deleted", func() (bool, string) {
		_, err := c.client.CoreV1().PersistentVolumeClaims("default").Get(c.ctx, "data-db-1", metav1.GetOptions{})
		return err != nil, "still there"
	})
	c.volumePhase(pv1, corev1.VolumeReleased)
	if _, err := c.client.CoreV1().PersistentVolumeClaims("default").Get(c.ctx, "data-db-0", metav1.GetOptions{}); err != nil {
		t.Fatal(err)
	}
}

func mustClaim(c *cluster, name string) *corev1.PersistentVolumeClaim {
	c.t.Helper()
	var pvc *corev1.PersistentVolumeClaim
	c.eventually("claim "+name, func() (bool, string) {
		var err error
		pvc, err = c.client.CoreV1().PersistentVolumeClaims("default").Get(c.ctx, name, metav1.GetOptions{})
		return err == nil && pvc.Spec.VolumeName != "", fmt.Sprint(err)
	})
	return pvc
}

func (c *cluster) createSTS(s *appsv1.StatefulSet) {
	c.t.Helper()
	if _, err := c.client.AppsV1().StatefulSets("default").Create(c.ctx, s, metav1.CreateOptions{}); err != nil {
		c.t.Fatal(err)
	}
}
