// Package agent is saxlet, sax k's node agent: it registers its Node,
// keeps a heartbeat Lease, and runs the pods bound to it on the sax
// engine (a sandbox container holding the pod's network, then its init
// containers and containers), with restart policies, probes and status.
package agent

import (
	"context"
	"errors"
	"io"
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
	// Logs is a container's output, stdout and stderr together.
	Logs(ctx context.Context, id string, o LogOptions) (io.ReadCloser, error)
	// ExecStream runs a command in a running container attached to the
	// given streams (nil: not attached), and is its exit code.
	ExecStream(ctx context.Context, id string, x ExecRequest) (int, error)
	// Attach attaches the streams (nil: not attached) to a running
	// container's own, until it ends or ctx does; x.Cmd is unused.
	Attach(ctx context.Context, id string, x ExecRequest) error
	// CreateVolume, FillVolume (replacing its files with a tar's) and
	// RemoveVolume manage the pods' volumes.
	CreateVolume(ctx context.Context, name string, labels map[string]string) error
	FillVolume(ctx context.Context, name string, tar []byte) error
	// FillVolumeFromImage fills a new volume with an image's files (an
	// image volume's); one that has files is left as it is.
	FillVolumeFromImage(ctx context.Context, name, image string) error
	// OpenVolume opens a new, empty volume to every user (an emptyDir's).
	OpenVolume(ctx context.Context, name string) error
	RemoveVolume(ctx context.Context, name string) error
	// VolumePath is a volume's directory on the node.
	VolumePath(ctx context.Context, name string) (string, error)
	// RemovePodVolumes removes the volumes labeled with a pod's UID.
	RemovePodVolumes(ctx context.Context, uid string) error
	// EnsureNetwork makes the bridge network n unless it is there; one by
	// its name with another subnet is replaced, if no container is on it.
	EnsureNetwork(ctx context.Context, n NetworkSpec) error
	// Update sets a container's CPU and memory limits, running or not
	// (docker update): the set fields of r; a zero one stays as it was.
	Update(ctx context.Context, id string, r Resources) error
}

// Resources are a container's cgroup limits, as Docker's.
type Resources struct {
	NanoCPUs   int64 // the CPU quota (cpu.max), in billionths of a CPU
	CPUShares  int64 // the CPU weight (cpu.weight), in cgroup v1 shares
	Memory     int64 // memory.max, bytes
	MemorySwap int64 // memory and swap, bytes: Memory for no swap
}

// ErrNotFound is a container, image or volume the engine doesn't have.
var ErrNotFound = errors.New("not found")

// EngineInfo is the machine the engine runs on.
type EngineInfo struct {
	Version, OS, OSImage, Kernel, Arch string
	CPUs                               int64
	Memory                             int64 // bytes
	// VM: the engine has a micro-VM runtime (isolation vm)
	VM bool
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
	Domainname  string // the sandbox's hostname's domain: its FQDN in /etc/hosts
	NetworkMode string // the sandbox's network: "" (the engine's default) or container:ID
	IpcMode     string
	Binds       []string          // SRC:DST[:ro], a named volume or a host path
	Tmpfs       map[string]string // path: options
	Ports       []HostPort        // published on the node (the sandbox's)
	Resources
	Privileged bool
	Isolation  string // "vm": in a micro-VM (a pod's sandbox boots it, its containers join)
	ReadOnly   bool
	// Sysctls are namespaced kernel parameters, set in its namespaces
	Sysctls map[string]string
	// SecurityOpt are Docker's --security-opt: no-new-privileges
	SecurityOpt []string
	// GroupAdd are supplementary groups, numeric (--group-add)
	GroupAdd   []string
	Tty, Stdin bool
	// StdinOnce closes the container's stdin when its first attach ends.
	StdinOnce bool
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
	// Message is the run's termination message, once the agent has read
	// it (termination.go); the engine has none
	Message    string
	StartedAt  time.Time
	FinishedAt time.Time
	IP         string
}

// LogOptions are which of a container's output Logs gives.
type LogOptions struct {
	Follow, Timestamps bool
	Tail               int // the last lines; < 0: all
	Since              time.Time
}

// ExecRequest is a command to run attached.
type ExecRequest struct {
	Cmd            []string
	Tty            bool
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// Resize carries the terminal's size changes.
	Resize <-chan TermSize
}

// TermSize is a terminal's size.
type TermSize struct{ Width, Height uint16 }
