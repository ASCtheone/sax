//go:build !linux

package hostnet

import (
	"errors"

	"github.com/asc/sax/kube/internal/agent"
)

// New is the node's pod network: Linux only.
func New(Config) (agent.HostNetwork, error) {
	return nil, errors.New("the pod network needs Linux: run the agent with --pod-network=false here")
}
