package mcp

import (
	"strings"
	"testing"
)

func TestCMImages(t *testing.T) {
	s, f := newCMServer(t)
	var p pulled
	if text, isErr := call(t, s, "sax_cm_image_pull", map[string]interface{}{"image": "alpine:3.20", "platform": "linux/arm64/v8"}, &p); isErr ||
		p.ID != "sha256:alpine:3.20" {
		t.Fatalf("pull = %+v %s", p, text)
	}
	f.images["nginx"] = "sha256:nginx"
	var list []imageInfo
	call(t, s, "sax_cm_image_list", map[string]interface{}{}, &list)
	if len(list) != 2 || list[0].Tags[0] != "alpine:3.20" || list[1].Size != 42 {
		t.Errorf("list = %+v", list)
	}
	var rm imageRemoved
	if text, isErr := call(t, s, "sax_cm_image_rm", map[string]interface{}{"image": "nginx"}, &rm); isErr ||
		rm.Untagged[0] != "nginx" || rm.Deleted[0] != "sha256:nginx" {
		t.Errorf("rm = %+v %s", rm, text)
	}
	if _, isErr := call(t, s, "sax_cm_image_rm", map[string]interface{}{"image": "nginx"}, nil); !isErr {
		t.Error("rm of a missing image succeeded")
	}
	if text, isErr := call(t, s, "sax_cm_image_pull", map[string]interface{}{"image": "a", "platform": "linux"}, nil); !isErr ||
		!strings.Contains(text, "os/arch") {
		t.Errorf("bad platform = %q", text)
	}
	f.failOn["images"] = errBoom
	if _, isErr := call(t, s, "sax_cm_image_list", map[string]interface{}{}, nil); !isErr {
		t.Error("list failure not reported")
	}
}

func TestParsePlatform(t *testing.T) {
	for in, want := range map[string]string{"linux/amd64": "linux/amd64/", "linux/arm/v7": "linux/arm/v7", "linux": "", "/x": "", "a/b/c/d": ""} {
		p, err := parsePlatform(in)
		got := ""
		if err == nil {
			got = p.OS + "/" + p.Architecture + "/" + p.Variant
		}
		if got != want {
			t.Errorf("%s = %q, want %q", in, got, want)
		}
	}
}

func TestCMNetworks(t *testing.T) {
	s, f := newCMServer(t)
	var c createdObject
	if text, isErr := call(t, s, "sax_cm_network_create", map[string]interface{}{"name": "back", "internal": true,
		"label": []interface{}{"team=a"}, "opt": []interface{}{"mtu=1400"}}, &c); isErr || c.ID != "n-back" {
		t.Fatalf("create = %+v %s", c, text)
	}
	if n := f.networks["back"]; !n.Internal || n.Labels["team"] != "a" || n.Options["mtu"] != "1400" {
		t.Errorf("network = %+v", n)
	}
	if _, isErr := call(t, s, "sax_cm_network_create", map[string]interface{}{"name": "back"}, nil); !isErr {
		t.Error("duplicate network created")
	}
	var list []networkInfo
	call(t, s, "sax_cm_network_list", map[string]interface{}{}, &list)
	if len(list) != 1 || list[0].Name != "back" || list[0].Subnets[0] != "10.9.0.0/24" {
		t.Errorf("list = %+v", list)
	}
	var rm removed
	if text, isErr := call(t, s, "sax_cm_network_rm", map[string]interface{}{"network": "back"}, &rm); isErr || rm.Removed[0] != "back" {
		t.Errorf("rm = %s", text)
	}
	if _, isErr := call(t, s, "sax_cm_network_rm", map[string]interface{}{"network": "back"}, nil); !isErr {
		t.Error("rm of a missing network succeeded")
	}
	f.failOn["networks"] = errBoom
	if _, isErr := call(t, s, "sax_cm_network_list", map[string]interface{}{}, nil); !isErr {
		t.Error("list failure not reported")
	}
}

func TestCMVolumes(t *testing.T) {
	s, f := newCMServer(t)
	var c createdObject
	call(t, s, "sax_cm_volume_create", map[string]interface{}{"name": "data", "label": []interface{}{"k=v"}}, &c)
	call(t, s, "sax_cm_volume_create", map[string]interface{}{}, nil)
	if c.Name != "data" || f.volumes["data"].Labels["k"] != "v" {
		t.Errorf("create = %+v", c)
	}
	var list []volumeInfo
	call(t, s, "sax_cm_volume_list", map[string]interface{}{}, &list)
	if len(list) != 2 || list[0].Name != "anon1" || list[1].Name != "data" {
		t.Errorf("list = %+v", list)
	}
	if text, isErr := call(t, s, "sax_cm_volume_rm", map[string]interface{}{"volume": "data"}, nil); isErr {
		t.Errorf("rm = %s", text)
	}
	if _, isErr := call(t, s, "sax_cm_volume_rm", map[string]interface{}{"volume": "data"}, nil); !isErr {
		t.Error("rm of a missing volume succeeded")
	}
	f.failOn["volumes"] = errBoom
	if _, isErr := call(t, s, "sax_cm_volume_list", map[string]interface{}{}, nil); !isErr {
		t.Error("list failure not reported")
	}
}
