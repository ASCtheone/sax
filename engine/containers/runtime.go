package containers

import (
	"context"
	"io"
	"syscall"
	"time"

	"github.com/moby/moby/api/types/container"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	specs "github.com/opencontainers/runtime-spec/specs-go"
)

// ImageInfo is what the manager needs from an image.
type ImageInfo struct {
	ID       string // target digest
	Name     string // containerd name
	Platform string
	Config   ocispec.ImageConfig
	// Docker's extensions to the image config
	Healthcheck *container.HealthConfig
	Shell       []string
}

// CreateSpec is a container fully resolved from Docker's config and the
// image: the runtime applies it without Docker semantics of its own.
type CreateSpec struct {
	ID, ImageName, Platform string
	Path                    string
	Args, Env               []string
	WorkingDir, User        string
	Hostname, Domainname    string
	TTY, OpenStdin          bool
	Privileged, ReadOnly    bool
	HostNetwork             bool   // the machine's network
	HostPID                 bool   // the machine's PID namespace (--pid host)
	HostCgroupns            bool   // the machine's cgroup namespace (--cgroupns host)
	NetNS                   string // else: the network namespace to join
	// generated /etc files bind-mounted into the container ("" = none)
	HostsFile, ResolvFile, HostnameFile string
	CapAdd, CapDrop                     []string
	Sysctls                             map[string]string // namespaced kernel parameters (--sysctl)
	GroupAdd                            []string          // supplementary groups, numeric (--group-add)
	Labels                              map[string]string
	Mounts                              []MountSpec           // parents before children
	Resources                           *specs.LinuxResources // cgroup limits; nil: none
	Security                            Security              // --security-opt
	Runtime                             string                // containerd shim type
	// VMSandbox: the pod sandbox whose VM it runs in (its own ID for the
	// sandbox), for the VM runtime (VMSandboxAnnotation)
	VMSandbox string
}

// MountSpec is one resolved mount of a container.
type MountSpec struct {
	Type        string // "bind" or "tmpfs"
	Source      string
	Destination string
	Options     []string
	// a volume: if its directory is empty at create, the image's content
	// at Destination is copied into it, as Docker does
	CopyUp bool
}

// StdIO is a process's standard streams; nil Stdin means no stdin.
type StdIO struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	TTY            bool
}

// ExecSpec is a process to run inside a running container.
type ExecSpec struct {
	Args       []string
	Env        []string
	Cwd, User  string
	TTY        bool
	Privileged bool
}

// Exit is how a task ended.
type Exit struct {
	Code      int
	At        time.Time
	OOMKilled bool // the kernel's OOM killer killed one of its processes
}

// Task is a running container process. Exited fires once, after the
// runtime cleaned the task up.
type Task interface {
	Pid() int
	Signal(ctx context.Context, sig syscall.Signal) error
	Resize(ctx context.Context, width, height uint32) error
	CloseStdin(ctx context.Context) error
	Exited() <-chan Exit
	// Pause freezes every process of the container; Resume thaws them.
	Pause(ctx context.Context) error
	Resume(ctx context.Context) error
	// Pids lists the container's processes, as the machine numbers them.
	Pids(ctx context.Context) ([]int, error)
	// Metrics is the container's cgroup figures: CPU, memory, pids and
	// block I/O, in dockerd's units.
	Metrics(ctx context.Context) (container.StatsResponse, error)
}

// FSMount is a bind the filesystem view puts on the container's rootfs.
type FSMount struct {
	Source, Destination string
	RW                  bool
}

// FS is a container's filesystem as the container sees it. Functions given
// to Run and Go see the container's "/" at Root (in production "/", on a
// thread rooted in a private mount namespace).
type FS interface {
	Root() string
	Run(ctx context.Context, fn func() error) error
	Go(ctx context.Context, fn func()) error
	Close() error
}

// Runtime runs containers (containerd in production).
type Runtime interface {
	ResolveImage(ctx context.Context, ref, platform string) (ImageInfo, error)
	Create(ctx context.Context, spec CreateSpec) error
	Start(ctx context.Context, id string, io StdIO) (Task, error)
	// Reattach finds a task that outlived the engine; errs.NotFound if none.
	Reattach(ctx context.Context, id string, io StdIO) (Task, error)
	// Delete removes the container, its task and its snapshot.
	Delete(ctx context.Context, id string) error
	// Exec starts an extra process in the running container id.
	Exec(ctx context.Context, id, execID string, spec ExecSpec, io StdIO) (Task, error)
	// Usage is the size of the container's writable layer.
	Usage(ctx context.Context, id string) (int64, error)
	// OpenFS mounts the container's rootfs, running or not, with mounts
	// on top; Close unmounts it.
	OpenFS(ctx context.Context, id string, mounts []FSMount) (FS, error)
	// UpdateResources sets the container's cgroup limits: in its spec for
	// the next start, and on its task if it runs.
	UpdateResources(ctx context.Context, id string, res *specs.LinuxResources) error
	// SetPIDNamespace makes the container's next start join the PID
	// namespace at path (--pid container:<ref>).
	SetPIDNamespace(ctx context.Context, id, path string) error
	// Changes is what the container changed in its rootfs (docker diff).
	Changes(ctx context.Context, id string) ([]container.FilesystemChange, error)
	// Commit makes an image of the container's rootfs; it returns its ID.
	Commit(ctx context.Context, s CommitSpec) (string, error)
}

// CommitSpec is a docker commit, resolved.
type CommitSpec struct {
	ID                  string // the container
	ImageID             string // the image it was made from (target digest)
	ImageName, Platform string // its name then, and the platform it runs
	Ref                 string // normalized name for the image; "" leaves it dangling
	Author, Comment     string
	CreatedBy           string           // the history entry's command
	Config              container.Config // the image's config
}
