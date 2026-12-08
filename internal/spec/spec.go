package spec

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/tooldock/tooldock/internal/protocol"
	"github.com/tooldock/tooldock/internal/toolbus"
)

type Stack struct {
	Version   int                  `yaml:"version"`
	Project   string               `yaml:"project,omitempty"`
	Workspace WorkspaceSpec        `yaml:"workspace,omitempty"`
	Toolbus   ToolbusSpec          `yaml:"toolbus,omitempty"`
	Layers    map[string]LayerSpec `yaml:"layers,omitempty"`
	Pods      map[string]PodSpec   `yaml:"pods"`
	Harness   *HarnessSpec         `yaml:"harness,omitempty"`
}

type WorkspaceSpec struct {
	HostPath  string `yaml:"host_path,omitempty"`
	MountPath string `yaml:"mount_path,omitempty"`
	UID       *int   `yaml:"uid,omitempty"`
	GID       *int   `yaml:"gid,omitempty"`
}

type BrokerSpec struct {
	Enabled         bool `yaml:"enabled,omitempty"`
	Lazy            bool `yaml:"lazy,omitempty"`
	MaxActivePods   int  `yaml:"max_active_pods,omitempty"`
	MountTimeoutSec int  `yaml:"mount_timeout_sec,omitempty"`
	IdleTimeoutSec  int  `yaml:"idle_timeout_sec,omitempty"`
}

type ToolbusSpec struct {
	Image          string      `yaml:"image,omitempty"`
	SocketDir      string      `yaml:"socket_dir,omitempty"`
	ShimDir        string      `yaml:"shim_dir,omitempty"`
	ToolbusRoot    string      `yaml:"toolbus_root,omitempty"`
	HarnessArch    string      `yaml:"harness_arch,omitempty"`
	ConflictPolicy string      `yaml:"conflict_policy,omitempty"` // error | first
	MaxHops        int         `yaml:"max_hops,omitempty"`
	ExecTimeoutSec int         `yaml:"exec_timeout_sec,omitempty"`
	ForwardEnv     []string    `yaml:"forward_env,omitempty"`
	Broker         *BrokerSpec `yaml:"broker,omitempty"`
}

type LayerSpec struct {
	Image       string          `yaml:"image"`
	MountTarget string          `yaml:"mount_target"`
	Requires    []string        `yaml:"requires,omitempty"`
	Env         protocol.EnvOps `yaml:"env,omitempty"`
}

type PodSpec struct {
	Image          string                `yaml:"image"`
	Platform       string                `yaml:"platform,omitempty"`
	Sharing        string                `yaml:"sharing,omitempty"` // shared (default) | exclusive
	Autostart      *bool                 `yaml:"autostart,omitempty"`
	Lazy           *bool                 `yaml:"lazy,omitempty"`
	IdleTimeoutSec int                   `yaml:"idle_timeout_sec,omitempty"`
	ExecTimeoutSec int                   `yaml:"exec_timeout_sec,omitempty"`
	UID            *int                  `yaml:"uid,omitempty"`
	GID            *int                  `yaml:"gid,omitempty"`
	Requires       []string              `yaml:"requires,omitempty"`
	CapAdd         []string              `yaml:"cap_add,omitempty"`
	SecurityOpt    []string              `yaml:"security_opt,omitempty"`
	ShmSize        string                `yaml:"shm_size,omitempty"`
	NetworkMode    string                `yaml:"network_mode,omitempty"`
	ExtraHosts     []string              `yaml:"extra_hosts,omitempty"`
	ExtraVolumes   []string              `yaml:"extra_volumes,omitempty"`
	Env            protocol.EnvOps       `yaml:"env,omitempty"`
	Daemons        []protocol.DaemonSpec `yaml:"daemons,omitempty"`
	Exports        []protocol.ExportSpec `yaml:"exports,omitempty"`
}

type HarnessSpec struct {
	Image        string            `yaml:"image"`
	Platform     string            `yaml:"platform,omitempty"`
	User         string            `yaml:"user,omitempty"`
	Command      []string          `yaml:"command,omitempty"`
	Env          map[string]string `yaml:"env,omitempty"`
	ExtraVolumes []string          `yaml:"extra_volumes,omitempty"`
	ExtraHosts   []string          `yaml:"extra_hosts,omitempty"`
	NetworkMode  string            `yaml:"network_mode,omitempty"`
	Ports        []string          `yaml:"ports,omitempty"`
}

// ResolvedLayer is a LayerSpec with its ID attached in topological order.
type ResolvedLayer struct {
	ID   string
	Spec LayerSpec
}

// Load reads and parses a tooldock.yaml file, applies defaults, and validates it.
func Load(path string) (*Stack, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var s Stack
	if err := yaml.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	s.ApplyDefaults()
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return &s, nil
}

func (s *Stack) ApplyDefaults() {
	if s.Project == "" {
		s.Project = "tooldock"
	}
	if s.Workspace.MountPath == "" {
		s.Workspace.MountPath = "/workspace"
	}
	if s.Toolbus.Image == "" {
		s.Toolbus.Image = "tooldock/toolbus:local"
	}
	if s.Toolbus.SocketDir == "" {
		s.Toolbus.SocketDir = "/run/toolbus"
	}
	if s.Toolbus.ShimDir == "" {
		s.Toolbus.ShimDir = "/opt/tool-shims/bin"
	}
	if s.Toolbus.ToolbusRoot == "" {
		s.Toolbus.ToolbusRoot = "/opt/tooldock"
	}
	if s.Toolbus.HarnessArch == "" {
		if s.Harness != nil && s.Harness.Platform != "" {
			s.Toolbus.HarnessArch = s.Harness.Platform
		} else {
			s.Toolbus.HarnessArch = "linux/" + runtime.GOARCH
		}
	}
	if s.Toolbus.ConflictPolicy == "" {
		s.Toolbus.ConflictPolicy = "error"
	}
	if s.Toolbus.MaxHops <= 0 {
		s.Toolbus.MaxHops = 8
	}
}

func (s *Stack) Validate() error {
	if s.Version != 1 {
		return fmt.Errorf("unsupported spec version %d (expected 1)", s.Version)
	}
	if !filepath.IsAbs(s.Workspace.MountPath) {
		return fmt.Errorf("workspace.mount_path must be absolute: %q", s.Workspace.MountPath)
	}
	if s.Toolbus.ConflictPolicy != "error" && s.Toolbus.ConflictPolicy != "first" {
		return fmt.Errorf("toolbus.conflict_policy must be 'error' or 'first', got %q", s.Toolbus.ConflictPolicy)
	}

	// Validate layers individually and verify global DAG has no cycles.
	layerIDs := sortedKeys(s.Layers)
	for _, id := range layerIDs {
		l := s.Layers[id]
		if strings.TrimSpace(l.Image) == "" {
			return fmt.Errorf("layer %q: image is required", id)
		}
		if !filepath.IsAbs(l.MountTarget) {
			return fmt.Errorf("layer %q: mount_target must be absolute: %q", id, l.MountTarget)
		}
		for _, dep := range l.Requires {
			if _, ok := s.Layers[dep]; !ok {
				return fmt.Errorf("layer %q requires unknown layer %q", id, dep)
			}
		}
	}
	if _, err := s.resolveLayerList(layerIDs); err != nil {
		return err
	}

	if len(s.Pods) == 0 {
		return fmt.Errorf("at least one pod must be defined")
	}

	exportOwners := make(map[string]string)
	brokerReservedExports := map[string]bool{
		"tooldock-available": true,
		"tooldock-mount":     true,
		"tooldock-unmount":   true,
	}
	for _, podID := range sortedKeys(s.Pods) {
		if podID == "broker" {
			return fmt.Errorf("pod id %q is reserved for tooldock-broker", podID)
		}
		pod := s.Pods[podID]
		if strings.TrimSpace(pod.Image) == "" {
			return fmt.Errorf("pod %q: image is required", podID)
		}
		if pod.Sharing != "" && pod.Sharing != "shared" && pod.Sharing != "exclusive" {
			return fmt.Errorf("pod %q: sharing must be 'shared' or 'exclusive', got %q", podID, pod.Sharing)
		}
		if _, err := s.ResolvePodLayers(podID); err != nil {
			return fmt.Errorf("pod %q: %w", podID, err)
		}
		for _, d := range pod.Daemons {
			if strings.TrimSpace(d.Name) == "" {
				return fmt.Errorf("pod %q: daemon name is required", podID)
			}
			if len(d.Cmd) == 0 {
				return fmt.Errorf("pod %q daemon %q: cmd is required", podID, d.Name)
			}
			if d.Restart != "" && d.Restart != "never" && d.Restart != "on-failure" && d.Restart != "always" {
				return fmt.Errorf("pod %q daemon %q: invalid restart policy %q", podID, d.Name, d.Restart)
			}
		}
		for _, exp := range pod.Exports {
			if strings.TrimSpace(exp.Name) == "" {
				return fmt.Errorf("pod %q: export name is required", podID)
			}
			if strings.Contains(exp.Name, "/") {
				return fmt.Errorf("pod %q: export name %q cannot contain '/'", podID, exp.Name)
			}
			if toolbus.ReservedCommands[exp.Name] || brokerReservedExports[exp.Name] {
				return fmt.Errorf("pod %q: export name %q is reserved by ToolBus", podID, exp.Name)
			}
			if strings.TrimSpace(exp.Bin) == "" {
				return fmt.Errorf("pod %q export %q: bin is required", podID, exp.Name)
			}
			if prevPod, exists := exportOwners[exp.Name]; exists && prevPod != podID {
				if s.Toolbus.ConflictPolicy == "error" {
					return fmt.Errorf("export name conflict %q between pod %q and pod %q", exp.Name, prevPod, podID)
				}
			} else {
				exportOwners[exp.Name] = podID
			}
		}
	}
	return nil
}

// ResolvePodLayers returns the transitively required layers for podID in topological order
// (base dependencies first, dependent layers after), and verifies there are no mount target collisions.
func (s *Stack) ResolvePodLayers(podID string) ([]ResolvedLayer, error) {
	pod, ok := s.Pods[podID]
	if !ok {
		return nil, fmt.Errorf("unknown pod %q", podID)
	}
	for _, dep := range pod.Requires {
		if _, exists := s.Layers[dep]; !exists {
			return nil, fmt.Errorf("requires unknown layer %q", dep)
		}
	}
	resolved, err := s.resolveLayerList(pod.Requires)
	if err != nil {
		return nil, err
	}

	targets := make(map[string]string, len(resolved))
	for _, rl := range resolved {
		clean := filepath.Clean(rl.Spec.MountTarget)
		if prev, exists := targets[clean]; exists {
			return nil, fmt.Errorf("mount_target conflict %q between layers %q and %q", clean, prev, rl.ID)
		}
		targets[clean] = rl.ID
	}
	return resolved, nil
}

func (s *Stack) resolveLayerList(roots []string) ([]ResolvedLayer, error) {
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := make(map[string]int, len(s.Layers))
	var order []ResolvedLayer
	var stack []string

	var dfs func(id string) error
	dfs = func(id string) error {
		switch state[id] {
		case visited:
			return nil
		case visiting:
			cycle := append(append([]string{}, stack...), id)
			return fmt.Errorf("layer dependency cycle detected: %s", strings.Join(cycle, " -> "))
		}

		layer, ok := s.Layers[id]
		if !ok {
			return fmt.Errorf("unknown layer %q", id)
		}

		state[id] = visiting
		stack = append(stack, id)

		deps := append([]string(nil), layer.Requires...)
		sort.Strings(deps)
		for _, dep := range deps {
			if err := dfs(dep); err != nil {
				return err
			}
		}

		stack = stack[:len(stack)-1]
		state[id] = visited
		order = append(order, ResolvedLayer{ID: id, Spec: layer})
		return nil
	}

	sortedRoots := append([]string(nil), roots...)
	sort.Strings(sortedRoots)
	for _, r := range sortedRoots {
		if err := dfs(r); err != nil {
			return nil, err
		}
	}
	return order, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
