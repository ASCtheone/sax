// Package agent is saxlet, sax k's node agent: it registers its Node,
// keeps a heartbeat Lease, and runs the pods bound to it on the sax
// engine (a sandbox container holding the pod's network, then its init
// containers and containers), with restart policies, probes and status.
package agent

import (
	"context"
	"errors"
	"time"
)

// Engine is what the agent needs of a container engine: the sax engine,
// through its Docker API (dockerEngine), or a fake in tests.
type Engine interface {
	// Info is the engine's machine.
	Info(ctx context.Context) (EngineInfo, error)
	// Pull fetches an image; HasImage is whether it is there already.
	Pull(ctx context.Context, image string) error
	HasImage(ctx context.Context, image string) (bool, error)
	// Create makes a container; Start, Stop (SIGTERM, then SIGKILL after
	// grace) and Remove (with its anonymous volumes) act on it.
	Create(ctx context.Context, name string, spec ContainerSpec) (string, error)
	Start(ctx context.Context, id string) error
	Stop(ctx context.Context, id string, grace time.Duration) error
	Remove(ctx context.Context, id string) error
	// Inspect is a container's state; List is the containers the agent
	// made (by label), with their states.
	Inspect(ctx context.Context, id string) (ContainerState, error)
	List(ctx context.Context) ([]ContainerState, error)
	// Exec runs cmd in a running container, and is its exit code.
	Exec(ctx context.Context, id string, cmd []string) (int, error)
	// CreateVolume, FillVolume (replacing its files with a tar's) and
	// RemoveVolume manage the pods' volumes.
	CreateVolume(ctx context.Context, name string, labels map[string]string) error
	FillVolume(ctx context.Context, name string, tar []byte) error
	RemoveVolume(ctx context.Context, name string) error
	// RemovePodVolumes removes the volumes labeled with a pod's UID.
	RemovePodVolumes(ctx context.Context, uid string) error
}

// ErrNotFound is a container, image or volume the engine doesn't have.
var ErrNotFound = errors.New("not found")

// EngineInfo is the machine the engine runs on.
type EngineInfo struct {
	Version, OS, OSImage, Kernel, Arch string
	CPUs                               int64
	Memory                             int64 // bytes
}

// ContainerSpec is a container to create.
type ContainerSpec struct {
	Image       string
	Entrypoint  []string // nil: the image's
	Cmd         []string // nil: the image's
	Env         []string // NAME=value
	WorkingDir  string
	User        string
	Labels      map[string]string
	Hostname    string // the sandbox's
	NetworkMode string // the sandbox's network: "" (the engine's default) or container:ID
	IpcMode     string
	Binds       []string          // SRC:DST[:ro], a named volume or a host path
	Tmpfs       map[string]string // path: options
	Ports       []HostPort        // published on the node (the sandbox's)
	NanoCPUs    int64
	Memory      int64
	Privileged  bool
	ReadOnly    bool
	Tty, Stdin  bool
}

// HostPort publishes a pod port on the node.
type HostPort struct {
	ContainerPort, HostPort int32
	Protocol, HostIP        string
}

// ContainerState is a container as the engine has it.
type ContainerState struct {
	ID, Name, ImageID string
	Labels            map[string]string
	Running           bool
	Created           bool // created, never started
	ExitCode          int
	OOMKilled         bool
	Error             string
	StartedAt         time.Time
	FinishedAt        time.Time
	IP                string
}
