package cmm

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/moby/moby/client"
)

// docker compose's labels, so either tool sees the other's projects.
const (
	labelProject     = "com.docker.compose.project"
	labelService     = "com.docker.compose.service"
	labelNumber      = "com.docker.compose.container-number"
	labelOneoff      = "com.docker.compose.oneoff"
	labelConfigHash  = "com.docker.compose.config-hash"
	labelWorkingDir  = "com.docker.compose.project.working_dir"
	labelConfigFiles = "com.docker.compose.project.config_files"
	labelDependsOn   = "com.docker.compose.depends_on"
	labelImage       = "com.docker.compose.image"
	labelNetwork     = "com.docker.compose.network"
	labelVolume      = "com.docker.compose.volume"
	labelVersion     = "com.docker.compose.version"
)

// composeVersion is what sax cmm writes as the compose version label.
const composeVersion = "sax-cmm"

// projectFilter selects a project's objects; service narrows to one.
func projectFilter(project, service string) client.Filters {
	f := client.Filters{}.Add("label", labelProject+"="+project)
	if service != "" {
		f = f.Add("label", labelService+"="+service)
	}
	return f
}

// containerName is compose's <project>-<service>-<n>, or container_name.
func containerName(project string, s types.ServiceConfig, n int) string {
	if s.ContainerName != "" {
		return s.ContainerName
	}
	return fmt.Sprintf("%s-%s-%d", project, s.Name, n)
}

// serviceHash identifies a service's configuration: a container whose
// hash label differs is recreated by up. Replica count and build and pull
// settings do not change a running container, so they are left out.
func serviceHash(s types.ServiceConfig) (string, error) {
	s.Build, s.PullPolicy, s.Scale, s.DependsOn = nil, "", nil, nil
	if s.Deploy != nil {
		d := *s.Deploy
		d.Replicas = nil
		s.Deploy = &d
	}
	b, err := json.Marshal(s)
	if err != nil {
		return "", fmt.Errorf("hash service %s: %w", s.Name, err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// dependsOnLabel is compose's "svc:condition:restart,..." label.
func dependsOnLabel(s types.ServiceConfig) string {
	var out []string
	for name, d := range s.DependsOn {
		out = append(out, fmt.Sprintf("%s:%s:%t", name, d.Condition, d.Restart))
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}
