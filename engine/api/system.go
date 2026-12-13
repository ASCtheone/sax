package api

import (
	"net/http"
	"time"

	"github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/api/types/system"
)

func (s *Server) ping(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-cache, no-store, must-revalidate")
	h.Set("Pragma", "no-cache")
	if v := s.builderVersion(); v != "" {
		h.Set("Builder-Version", v)
	}
	h.Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte("OK"))
	}
}

func (s *Server) version(w http.ResponseWriter, r *http.Request) {
	si, err := s.backend.System(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	f := s.host.Facts()
	v := system.VersionResponse{
		Platform:      system.PlatformInfo{Name: "sax engine"},
		Version:       s.cfg.Version,
		APIVersion:    MaxAPIVersion,
		MinAPIVersion: MinAPIVersion,
		Os:            "linux",
		Arch:          f.GOARCH,
		GitCommit:     s.cfg.GitCommit,
		GoVersion:     goVersion,
		KernelVersion: f.KernelVersion,
		Components: []system.ComponentVersion{
			{Name: "Engine", Version: s.cfg.Version, Details: map[string]string{
				"ApiVersion": MaxAPIVersion, "MinAPIVersion": MinAPIVersion, "GitCommit": s.cfg.GitCommit,
				"GoVersion": goVersion, "Os": "linux", "Arch": f.GOARCH, "KernelVersion": f.KernelVersion,
			}},
			{Name: "containerd", Version: si.ContainerdVersion, Details: map[string]string{"GitCommit": si.ContainerdRevision}},
		},
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) info(w http.ResponseWriter, r *http.Request) {
	si, err := s.backend.System(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	f := s.host.Facts()
	i := system.Info{
		ID:                s.cfg.ID,
		Containers:        si.Containers,
		ContainersRunning: si.Running,
		ContainersPaused:  si.Paused,
		ContainersStopped: si.Stopped,
		Images:            si.Images,
		Driver:            "overlayfs",
		MemoryLimit:       true,
		SwapLimit:         true,
		CPUCfsPeriod:      true,
		CPUCfsQuota:       true,
		CPUShares:         true,
		CPUSet:            true,
		PidsLimit:         true,
		SystemTime:        time.Now().Format(time.RFC3339Nano),
		LoggingDriver:     "json-file",
		CgroupDriver:      "cgroupfs",
		CgroupVersion:     f.CgroupVersion,
		KernelVersion:     f.KernelVersion,
		OperatingSystem:   f.OperatingSystem,
		OSVersion:         f.OSVersion,
		OSType:            "linux",
		Architecture:      f.Arch,
		NCPU:              f.NCPU,
		MemTotal:          f.MemTotal,
		DockerRootDir:     s.cfg.RootDir,
		Name:              f.Hostname,
		ServerVersion:     s.cfg.Version,
		DefaultRuntime:    "runc",
		Runtimes:          runtimesInfo(s.cfg.Runtimes),
		ContainerdCommit:  system.Commit{ID: si.ContainerdRevision},
		SecurityOptions:   securityOptions(si),
		Swarm:             swarm.Info{LocalNodeState: swarm.LocalNodeStateInactive},
		Containerd: &system.ContainerdInfo{
			Address:    si.ContainerdAddress,
			Namespaces: system.ContainerdNamespaces{Containers: si.Namespace, Plugins: si.Namespace},
		},
	}
	writeJSON(w, http.StatusOK, i)
}

// securityOptions is /info's list; a backend that reports none has cgroup
// namespaces only.
func securityOptions(si SystemInfo) []string {
	if len(si.SecurityOptions) > 0 {
		return si.SecurityOptions
	}
	return []string{"name=cgroupns"}
}

// runtimesInfo is /info's Runtimes: runc, and those the engine was given.
func runtimesInfo(rt map[string]string) map[string]system.RuntimeWithStatus {
	out := map[string]system.RuntimeWithStatus{"runc": {Runtime: system.Runtime{Type: "io.containerd.runc.v2"}}}
	for name, shim := range rt {
		out[name] = system.RuntimeWithStatus{Runtime: system.Runtime{Type: shim}}
	}
	return out
}
