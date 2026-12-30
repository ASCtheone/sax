package agent

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

// Docker's bridge options, which the sax engine honours.
const (
	optBridgeName = "com.docker.network.bridge.name"
	optMasquerade = "com.docker.network.bridge.enable_ip_masquerade"
	optMTU        = "com.docker.network.driver.mtu"
)

type dockerNetwork struct {
	ID   string
	IPAM struct {
		Config []struct{ Subnet, Gateway string }
	}
	Options    map[string]string
	Containers map[string]any
}

// EnsureNetwork implements Engine. The network isn't masqueraded: the
// node routes its pods' traffic, and masquerades what leaves the cluster.
func (d *dockerEngine) EnsureNetwork(ctx context.Context, n NetworkSpec) error {
	var cur dockerNetwork
	err := d.call(ctx, http.MethodGet, "/networks/"+url.PathEscape(n.Name), nil, nil, &cur)
	switch {
	case err == nil && matches(cur, n):
		return nil
	case err == nil:
		if len(cur.Containers) > 0 {
			return fmt.Errorf("network %s has another subnet or bridge and %d containers: remove them, or the network", n.Name, len(cur.Containers))
		}
		if err := d.call(ctx, http.MethodDelete, "/networks/"+url.PathEscape(cur.ID), nil, nil, nil); err != nil && !isNotFound(err) {
			return err
		}
	case !isNotFound(err):
		return err
	}
	opts := map[string]string{optBridgeName: n.Bridge, optMasquerade: "false"}
	if n.MTU > 0 {
		opts[optMTU] = strconv.Itoa(n.MTU)
	}
	return d.call(ctx, http.MethodPost, "/networks/create", nil, map[string]any{
		"Name": n.Name, "Driver": "bridge", "Labels": n.Labels, "Options": opts,
		"IPAM": map[string]any{"Config": []map[string]string{{"Subnet": n.Subnet.String(), "Gateway": n.Gateway.String()}}},
	}, nil)
}

// matches is whether the engine's network is n.
func matches(cur dockerNetwork, n NetworkSpec) bool {
	if len(cur.IPAM.Config) != 1 || cur.IPAM.Config[0].Subnet != n.Subnet.String() {
		return false
	}
	mtu := ""
	if n.MTU > 0 {
		mtu = strconv.Itoa(n.MTU)
	}
	return cur.Options[optBridgeName] == n.Bridge && cur.Options[optMasquerade] == "false" && cur.Options[optMTU] == mtu
}
