package protocol

// EnvOps defines generic, language-agnostic environment variable mutations.
type EnvOps struct {
	Set       map[string]string `yaml:"set,omitempty" json:"set,omitempty"`
	Prepend   map[string]string `yaml:"prepend,omitempty" json:"prepend,omitempty"`
	Append    map[string]string `yaml:"append,omitempty" json:"append,omitempty"`
	Separator string            `yaml:"separator,omitempty" json:"separator,omitempty"`
}

// DaemonSpec defines a long-running background process supervised by tool-agent.
type DaemonSpec struct {
	Name            string            `yaml:"name" json:"name"`
	Cmd             []string          `yaml:"cmd" json:"cmd"`
	Env             map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	Restart         string            `yaml:"restart,omitempty" json:"restart,omitempty"` // never | on-failure | always
	ReadyCmd        []string          `yaml:"ready_cmd,omitempty" json:"ready_cmd,omitempty"`
	ReadyTimeoutSec int               `yaml:"ready_timeout_sec,omitempty" json:"ready_timeout_sec,omitempty"`
}

// ExportSpec defines a command exported from a Pod onto the ToolBus.
type ExportSpec struct {
	Name        string            `yaml:"name" json:"name"`
	Bin         string            `yaml:"bin" json:"bin"`
	PrependArgs []string          `yaml:"prepend_args,omitempty" json:"prepend_args,omitempty"`
	Env         map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	TimeoutSec  int               `yaml:"timeout_sec,omitempty" json:"timeout_sec,omitempty"`
	Summary     string            `yaml:"summary,omitempty" json:"summary,omitempty"`
}

// PodConfig is rendered per-Pod by `tooldock render` and read by `tool-agent`.
type PodConfig struct {
	Pod            string       `json:"pod"`
	BasePod        string       `json:"base_pod,omitempty"`
	ClientID       string       `json:"client_id,omitempty"`
	Platform       string       `json:"platform"`
	HarnessArch    string       `json:"harness_arch"`
	SocketDir      string       `json:"socket_dir"`
	ShimDir        string       `json:"shim_dir"`
	ToolbusRoot    string       `json:"toolbus_root"`
	WorkspacePath  string       `json:"workspace_path"`
	ConflictPolicy string       `json:"conflict_policy"`
	MaxHops        int          `json:"max_hops"`
	ExecTimeoutSec int          `json:"exec_timeout_sec,omitempty"`
	RunAsUID       *int         `json:"run_as_uid,omitempty"`
	RunAsGID       *int         `json:"run_as_gid,omitempty"`
	ForwardEnv     []string     `json:"forward_env,omitempty"`
	EnvSteps       []EnvOps     `json:"env_steps,omitempty"`
	Daemons        []DaemonSpec `json:"daemons,omitempty"`
	Exports        []ExportSpec `json:"exports,omitempty"`
}

// BrokerMountSpec describes a Docker Engine API mount for a whitelisted Pod.
type BrokerMountSpec struct {
	Type     string `json:"type"` // image | bind | volume
	Source   string `json:"source"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

// BrokerPodSpec is the immutable whitelist entry rendered per-Pod for tool-broker.
type BrokerPodSpec struct {
	Pod            string            `json:"pod"`
	ContainerName  string            `json:"container_name"`
	ServiceAlias   string            `json:"service_alias"`
	Image          string            `json:"image"`
	Platform       string            `json:"platform,omitempty"`
	Sharing        string            `json:"sharing,omitempty"` // shared (default) | exclusive
	Lazy           bool              `json:"lazy,omitempty"`
	IdleTimeoutSec int               `json:"idle_timeout_sec,omitempty"`
	Entrypoint     []string          `json:"entrypoint"`
	WorkingDir     string            `json:"working_dir"`
	Env            map[string]string `json:"env,omitempty"`
	CapAdd         []string          `json:"cap_add,omitempty"`
	SecurityOpt    []string          `json:"security_opt,omitempty"`
	ShmSizeBytes   int64             `json:"shm_size_bytes,omitempty"`
	NetworkMode    string            `json:"network_mode,omitempty"`
	ComposeNetwork string            `json:"compose_network,omitempty"`
	ExtraNetworks  []string          `json:"extra_networks,omitempty"`
	ExtraHosts     []string          `json:"extra_hosts,omitempty"`
	Labels         map[string]string `json:"labels,omitempty"`
	Mounts         []BrokerMountSpec `json:"mounts"`
	Layers         []string          `json:"layers,omitempty"`
	Exports        []CatalogExport   `json:"exports,omitempty"`
}

// BrokerConfig is rendered by `tooldock render --with-broker` and mounted read-only into tool-broker.
type BrokerConfig struct {
	Project         string                   `json:"project"`
	HarnessArch     string                   `json:"harness_arch"`
	SocketDir       string                   `json:"socket_dir"`
	ShimDir         string                   `json:"shim_dir"`
	ToolbusRoot     string                   `json:"toolbus_root"`
	ConflictPolicy  string                   `json:"conflict_policy"`
	MaxHops         int                      `json:"max_hops"`
	MaxActivePods   int                      `json:"max_active_pods,omitempty"`
	IdleTimeoutSec  int                      `json:"idle_timeout_sec,omitempty"`
	DockerSocket    string                   `json:"docker_socket,omitempty"`
	MountTimeoutSec int                      `json:"mount_timeout_sec,omitempty"`
	CleanupOnExit   bool                     `json:"cleanup_on_exit,omitempty"`
	Pods            map[string]BrokerPodSpec `json:"pods"`
}

// LazyPodEntry advertises a pod that can be transparently cold-started via tool-broker on first call.
type LazyPodEntry struct {
	Pod      string          `json:"pod"`
	Platform string          `json:"platform,omitempty"`
	Sharing  string          `json:"sharing,omitempty"` // shared | exclusive
	Exports  []CatalogExport `json:"exports,omitempty"`
}

// LazyManifest is written by tool-broker to <socket_dir>/lazy.json so tool-shim and tool-agent
// preserve lazy command symlinks and can trigger transparent cold-start.
type LazyManifest struct {
	BrokerSocket string         `json:"broker_socket"`
	Pods         []LazyPodEntry `json:"pods"`
}

// CatalogExport is the external-facing description of an exported command.
type CatalogExport struct {
	Name    string `json:"name"`
	Pod     string `json:"pod"`
	Summary string `json:"summary,omitempty"`
}

// RegistryEntry is written by each running tool-agent into <socket_dir>/registry/<pod>.json.
type RegistryEntry struct {
	Pod        string          `json:"pod"`
	BasePod    string          `json:"base_pod,omitempty"`
	ClientID   string          `json:"client_id,omitempty"`
	Sharing    string          `json:"sharing,omitempty"` // shared | exclusive
	Status     string          `json:"status,omitempty"`  // running | lazy
	Platform   string          `json:"platform"`
	Socket     string          `json:"socket"`
	StartedAt  string          `json:"started_at"`
	PID        int             `json:"pid"`
	MaxHops    int             `json:"max_hops"`
	ForwardEnv []string        `json:"forward_env,omitempty"`
	Exports    []CatalogExport `json:"exports"`
}

// Catalog is the merged live view of all active Pods & tools for LLM gateways and `toolrun --catalog`.
type Catalog struct {
	UpdatedAt string          `json:"updated_at"`
	Pods      []RegistryEntry `json:"pods"`
	Tools     []CatalogExport `json:"tools"`
}

// ExecRequest is the first JSON line sent from tool-shim to tool-agent over the Unix socket.
type ExecRequest struct {
	Command    string            `json:"command"`
	ClientID   string            `json:"client_id,omitempty"`
	RawExec    bool              `json:"raw_exec,omitempty"`
	Args       []string          `json:"args,omitempty"`
	Cwd        string            `json:"cwd,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	TimeoutSec int               `json:"timeout_sec,omitempty"`
	IsTTY      bool              `json:"is_tty,omitempty"`
	Cols       uint16            `json:"cols,omitempty"`
	Rows       uint16            `json:"rows,omitempty"`
	UseFDPass  bool              `json:"use_fd_pass,omitempty"`
}

// ControlMsg carries bidirectional control frames after the handshake.
type ControlMsg struct {
	Type    string `json:"type"` // started | signal | resize | exit | error
	PID     int    `json:"pid,omitempty"`
	Signal  string `json:"signal,omitempty"`
	Cols    uint16 `json:"cols,omitempty"`
	Rows    uint16 `json:"rows,omitempty"`
	Code    int    `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}
