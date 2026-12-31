// Package cmmk turns a compose project into Kubernetes objects and
// deploys them to a sax k cluster: sax cmm up/down/ps/config --k. The
// conversion follows kompose; Convert is a pure function of the project.
package cmmk

// The Kubernetes objects the conversion makes, with the API's JSON names.
// Only the fields it sets are here; the API server defaults the rest.

// Meta is an object's metadata.
type Meta struct {
	Name        string            `json:"name,omitempty"`
	Namespace   string            `json:"namespace,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

// Object is one manifest: a Deployment, Service, PersistentVolumeClaim,
// ConfigMap or Secret.
type Object struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   Meta              `json:"metadata"`
	Spec       any               `json:"spec,omitempty"`
	Type       string            `json:"type,omitempty"` // Secret
	Data       map[string]string `json:"data,omitempty"`
	BinaryData map[string]string `json:"binaryData,omitempty"`
}

// List is what sax k apply reads.
type List struct {
	APIVersion string   `json:"apiVersion"`
	Kind       string   `json:"kind"`
	Items      []Object `json:"items"`
}

// DeploymentSpec is apps/v1 Deployment's spec.
type DeploymentSpec struct {
	Replicas int           `json:"replicas"`
	Selector LabelSelector `json:"selector"`
	Strategy *Strategy     `json:"strategy,omitempty"`
	Template PodTemplate   `json:"template"`
}

// LabelSelector selects by labels.
type LabelSelector struct {
	MatchLabels map[string]string `json:"matchLabels"`
}

// Strategy is how a Deployment replaces its pods.
type Strategy struct {
	Type string `json:"type"`
}

// PodTemplate is a Deployment's pod.
type PodTemplate struct {
	Metadata Meta    `json:"metadata"`
	Spec     PodSpec `json:"spec"`
}

// PodSpec is a pod's spec.
type PodSpec struct {
	Containers                    []Container `json:"containers"`
	Volumes                       []Volume    `json:"volumes,omitempty"`
	RuntimeClassName              string      `json:"runtimeClassName,omitempty"`
	Hostname                      string      `json:"hostname,omitempty"`
	HostAliases                   []HostAlias `json:"hostAliases,omitempty"`
	TerminationGracePeriodSeconds *int64      `json:"terminationGracePeriodSeconds,omitempty"`
}

// HostAlias is an /etc/hosts entry (compose's extra_hosts).
type HostAlias struct {
	IP        string   `json:"ip"`
	Hostnames []string `json:"hostnames"`
}

// Container is a pod's container.
type Container struct {
	Name            string           `json:"name"`
	Image           string           `json:"image"`
	ImagePullPolicy string           `json:"imagePullPolicy,omitempty"`
	Command         []string         `json:"command,omitempty"`
	Args            []string         `json:"args,omitempty"`
	WorkingDir      string           `json:"workingDir,omitempty"`
	Env             []EnvVar         `json:"env,omitempty"`
	Ports           []ContainerPort  `json:"ports,omitempty"`
	ReadinessProbe  *Probe           `json:"readinessProbe,omitempty"`
	Resources       *Resources       `json:"resources,omitempty"`
	VolumeMounts    []VolumeMount    `json:"volumeMounts,omitempty"`
	SecurityContext *SecurityContext `json:"securityContext,omitempty"`
	Stdin           bool             `json:"stdin,omitempty"`
	TTY             bool             `json:"tty,omitempty"`
}

// EnvVar is an environment variable.
type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ContainerPort is a port the container listens on.
type ContainerPort struct {
	Name          string `json:"name,omitempty"`
	ContainerPort int    `json:"containerPort"`
	Protocol      string `json:"protocol,omitempty"`
}

// Probe is an exec probe.
type Probe struct {
	Exec                ExecAction `json:"exec"`
	InitialDelaySeconds int        `json:"initialDelaySeconds,omitempty"`
	PeriodSeconds       int        `json:"periodSeconds,omitempty"`
	TimeoutSeconds      int        `json:"timeoutSeconds,omitempty"`
	FailureThreshold    int        `json:"failureThreshold,omitempty"`
}

// ExecAction is a command run in the container.
type ExecAction struct {
	Command []string `json:"command"`
}

// Resources are a container's limits and requests.
type Resources struct {
	Limits   map[string]string `json:"limits,omitempty"`
	Requests map[string]string `json:"requests,omitempty"`
}

// VolumeMount mounts a pod volume in a container.
type VolumeMount struct {
	Name      string `json:"name"`
	MountPath string `json:"mountPath"`
	SubPath   string `json:"subPath,omitempty"`
	ReadOnly  bool   `json:"readOnly,omitempty"`
}

// SecurityContext is a container's privileges and user.
type SecurityContext struct {
	Privileged             *bool         `json:"privileged,omitempty"`
	RunAsUser              *int64        `json:"runAsUser,omitempty"`
	RunAsGroup             *int64        `json:"runAsGroup,omitempty"`
	ReadOnlyRootFilesystem *bool         `json:"readOnlyRootFilesystem,omitempty"`
	Capabilities           *Capabilities `json:"capabilities,omitempty"`
}

// Capabilities are Linux capabilities to add and drop.
type Capabilities struct {
	Add  []string `json:"add,omitempty"`
	Drop []string `json:"drop,omitempty"`
}

// Volume is a pod volume.
type Volume struct {
	Name                  string        `json:"name"`
	PersistentVolumeClaim *ClaimSource  `json:"persistentVolumeClaim,omitempty"`
	EmptyDir              *EmptyDir     `json:"emptyDir,omitempty"`
	ConfigMap             *ConfigSource `json:"configMap,omitempty"`
	Secret                *SecretSource `json:"secret,omitempty"`
}

// ClaimSource mounts a PersistentVolumeClaim.
type ClaimSource struct {
	ClaimName string `json:"claimName"`
	ReadOnly  bool   `json:"readOnly,omitempty"`
}

// EmptyDir is a scratch directory; Medium "Memory" is a tmpfs.
type EmptyDir struct {
	Medium string `json:"medium,omitempty"`
}

// KeyToPath puts one key of a ConfigMap or Secret at a path.
type KeyToPath struct {
	Key  string `json:"key"`
	Path string `json:"path"`
	Mode *int32 `json:"mode,omitempty"`
}

// ConfigSource mounts a ConfigMap.
type ConfigSource struct {
	Name  string      `json:"name"`
	Items []KeyToPath `json:"items,omitempty"`
}

// SecretSource mounts a Secret.
type SecretSource struct {
	SecretName string      `json:"secretName"`
	Items      []KeyToPath `json:"items,omitempty"`
}

// ServiceSpec is a core/v1 Service's spec.
type ServiceSpec struct {
	Type     string            `json:"type"`
	Selector map[string]string `json:"selector"`
	Ports    []ServicePort     `json:"ports"`
}

// ServicePort is one port of a Service.
type ServicePort struct {
	Name       string `json:"name"`
	Protocol   string `json:"protocol"`
	Port       int    `json:"port"`
	TargetPort int    `json:"targetPort"`
	NodePort   int    `json:"nodePort,omitempty"`
}

// ClaimSpec is a PersistentVolumeClaim's spec.
type ClaimSpec struct {
	AccessModes      []string       `json:"accessModes"`
	StorageClassName string         `json:"storageClassName,omitempty"`
	Resources        ClaimResources `json:"resources"`
}

// ClaimResources is the size a claim asks for.
type ClaimResources struct {
	Requests map[string]string `json:"requests"`
}
