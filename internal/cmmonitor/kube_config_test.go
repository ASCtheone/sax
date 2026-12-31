package cmmonitor

import (
	"testing"
	"time"
)

func TestClusterConfig(t *testing.T) {
	c, err := ParseConfig(nil, lookupOf(nil))
	if err != nil || c.Kubeconfig != "auto" || c.PendingAfter != 5*time.Minute {
		t.Fatalf("defaults: %v %q %s", err, c.Kubeconfig, c.PendingAfter)
	}
	c, err = ParseConfig([]string{"--kubeconfig", "/k", "--k-pending-after", "90s"}, lookupOf(map[string]string{"SAX_MONITOR_KUBECONFIG": "off"}))
	if err != nil || c.Kubeconfig != "/k" || c.PendingAfter != 90*time.Second {
		t.Fatalf("flags: %v %+v", err, c)
	}
	if _, err := ParseConfig([]string{"--k-pending-after", "soon"}, lookupOf(nil)); err == nil {
		t.Error("bad duration: no error")
	}
}
