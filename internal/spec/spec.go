package spec

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/tooldock/tooldock/internal/protocol"
	"github.com/tooldock/tooldock/internal/toolbus"
)

type Stack struct {
	Version            int                  `yaml:"version"`
	Project            string               `yaml:"project,omitempty"`
	Workspace          WorkspaceSpec        `yaml:"workspace,omitempty"`
	Toolbus            ToolbusSpec          `yaml:"toolbus,omitempty"`
	Layers             map[string]LayerSpec `yaml:"layers,omitempty"`
	Pods               map[string]PodSpec   `yaml:"pods"`
	Harness            *HarnessSpec         `yaml:"harness,omitempty"`
	defaultPodPlatform string
}

type WorkspaceSpec struct {
	HostPath  string `yaml:"host_path,omitempty"`
	MountPath string `yaml:"mount_path,omitempty"`
	UID       *int   `yaml:"uid,omitempty"`
	GID       *int   `yaml:"gid,omitempty"`
}

type BrokerSpec struct {
	Enabled         bool  `yaml:"enabled,omitempty"`
	Lazy            bool  `yaml:"lazy,omitempty"`
	MaxActivePods   int   `yaml:"max_active_pods,omitempty"`
	MountTimeoutSec int   `yaml:"mount_timeout_sec,omitempty"`
	IdleTimeoutSec  int   `yaml:"idle_timeout_sec,omitempty"`
	CleanupOnExit   *bool `yaml:"cleanup_on_exit,omitempty"`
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
	Image       string                `yaml:"image"`
	MountTarget string                `yaml:"mount_target"`
	Requires    []string              `yaml:"requires,omitempty"`
	Env         protocol.EnvOps       `yaml:"env,omitempty"`
	Exports     []protocol.ExportSpec `yaml:"exports,omitempty"`
}

type PodSpec struct {
	Image             string                `yaml:"image"`
	Platform          string                `yaml:"platform,omitempty"`
	Sharing           string                `yaml:"sharing,omitempty"` // shared (default) | exclusive
	Autostart         *bool                 `yaml:"autostart,omitempty"`
	Lazy              *bool                 `yaml:"lazy,omitempty"`
	IdleTimeoutSec    int                   `yaml:"idle_timeout_sec,omitempty"`
	ExecTimeoutSec    int                   `yaml:"exec_timeout_sec,omitempty"`
	UID               *int                  `yaml:"uid,omitempty"`
	GID               *int                  `yaml:"gid,omitempty"`
	Requires          []string              `yaml:"requires,omitempty"`
	AcceptsLayers     []string              `yaml:"accepts_layers,omitempty"`
	LayerHostPriority int                   `yaml:"layer_host_priority,omitempty"`
	CapAdd            []string              `yaml:"cap_add,omitempty"`
	SecurityOpt       []string              `yaml:"security_opt,omitempty"`
	ShmSize           string                `yaml:"shm_size,omitempty"`
	NetworkMode       string                `yaml:"network_mode,omitempty"`
	ExtraHosts        []string              `yaml:"extra_hosts,omitempty"`
	ExtraVolumes      []string              `yaml:"extra_volumes,omitempty"`
	Env               protocol.EnvOps       `yaml:"env,omitempty"`
	Daemons           []protocol.DaemonSpec `yaml:"daemons,omitempty"`
	Exports           []protocol.ExportSpec `yaml:"exports,omitempty"`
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

var (
	dockerPlatformMu    sync.Mutex
	dockerPlatformCache = map[string]string{}
	probeDockerPlatform = defaultProbeDockerPlatform
)

func defaultProbeDockerPlatform() string {
	cacheKey := os.Getenv("DOCKER_HOST") + "\x00" + os.Getenv("DOCKER_CONTEXT")
	dockerPlatformMu.Lock()
	if cached, ok := dockerPlatformCache[cacheKey]; ok {
		dockerPlatformMu.Unlock()
		return cached
	}
	dockerPlatformMu.Unlock()

	detected := ""
	if _, err := exec.LookPath("docker"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.Architecture}}").Output()
		if err == nil {
			arch := strings.TrimSpace(string(out))
			if arch != "" && !strings.ContainsAny(arch, " \t\r\n") {
				detected = toolbus.NormalizePlatform("linux/" + arch)
			}
		}
	}

	dockerPlatformMu.Lock()
	dockerPlatformCache[cacheKey] = detected
	dockerPlatformMu.Unlock()
	return detected
}

// DetectTargetPlatform resolves the default Linux container architecture in order:
// 1. DOCKER_DEFAULT_PLATFORM env var (when set and not "auto")
// 2. Active Docker daemon architecture (via `docker info`)
// 3. Current host Go architecture ("linux/" + runtime.GOARCH)
func DetectTargetPlatform() string {
	if envPlatform := toolbus.NormalizePlatform(os.Getenv("DOCKER_DEFAULT_PLATFORM")); envPlatform != "" {
		return envPlatform
	}
	if daemonPlatform := toolbus.NormalizePlatform(probeDockerPlatform()); daemonPlatform != "" {
		return daemonPlatform
	}
	return toolbus.NormalizePlatform("linux/" + runtime.GOARCH)
}

// DefaultPodPlatform returns the effective Linux platform for pods that do not
// pin an explicit platform.
func (s *Stack) DefaultPodPlatform() string {
	if s.defaultPodPlatform != "" {
		return s.defaultPodPlatform
	}
	if p := toolbus.NormalizePlatform(s.Toolbus.HarnessArch); p != "" {
		return p
	}
	return DetectTargetPlatform()
}

// EffectivePodPlatform returns the resolved Linux platform for podID.
func (s *Stack) EffectivePodPlatform(podID string) string {
	if pod, ok := s.Pods[podID]; ok {
		if p := toolbus.NormalizePlatform(pod.Platform); p != "" {
			return p
		}
	}
	return s.DefaultPodPlatform()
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
	if s.Harness != nil {
		s.Harness.Platform = toolbus.NormalizePlatform(s.Harness.Platform)
	}
	for id, pod := range s.Pods {
		normalized := toolbus.NormalizePlatform(pod.Platform)
		if normalized != pod.Platform {
			pod.Platform = normalized
			s.Pods[id] = pod
		}
	}
	explicitHarnessArch := toolbus.NormalizePlatform(s.Toolbus.HarnessArch)
	if explicitHarnessArch != "" {
		s.Toolbus.HarnessArch = explicitHarnessArch
		s.defaultPodPlatform = explicitHarnessArch
	} else {
		detected := DetectTargetPlatform()
		s.defaultPodPlatform = detected
		if s.Harness != nil && s.Harness.Platform != "" {
			s.Toolbus.HarnessArch = s.Harness.Platform
		} else {
			s.Toolbus.HarnessArch = detected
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
		for _, exp := range l.Exports {
			if err := validateExportSpec("layer", id, exp); err != nil {
				return err
			}
		}
	}
	if _, err := s.resolveLayerList(layerIDs); err != nil {
		return err
	}

	if len(s.Pods) == 0 {
		return fmt.Errorf("at least one pod must be defined")
	}

	var defaultActivePods []string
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
		for _, acc := range pod.AcceptsLayers {
			if acc == "*" {
				continue
			}
			if _, ok := s.Layers[acc]; !ok {
				return fmt.Errorf("pod %q: accepts_layers references unknown layer %q", podID, acc)
			}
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
			if err := validateExportSpec("pod", podID, exp); err != nil {
				return err
			}
		}
		if pod.Autostart == nil || *pod.Autostart {
			defaultActivePods = append(defaultActivePods, podID)
		}
	}
	if err := s.ValidateExportConflicts(defaultActivePods, nil); err != nil {
		return err
	}
	return nil
}

var brokerReservedExports = map[string]bool{
	"tooldock-available": true,
	"tooldock-mount":     true,
	"tooldock-unmount":   true,
}

func validateExportSpec(ownerKind, ownerID string, exp protocol.ExportSpec) error {
	if strings.TrimSpace(exp.Name) == "" {
		return fmt.Errorf("%s %q: export name is required", ownerKind, ownerID)
	}
	if strings.Contains(exp.Name, "/") {
		return fmt.Errorf("%s %q: export name %q cannot contain '/'", ownerKind, ownerID, exp.Name)
	}
	if toolbus.ReservedCommands[exp.Name] || brokerReservedExports[exp.Name] {
		return fmt.Errorf("%s %q: export name %q is reserved by ToolBus", ownerKind, ownerID, exp.Name)
	}
	if strings.TrimSpace(exp.Bin) == "" {
		return fmt.Errorf("%s %q export %q: bin is required", ownerKind, ownerID, exp.Name)
	}
	return nil
}

// EffectivePodExports returns the merged exports for podID: exports from resolvedLayers
// in topological order, followed by pod.Exports. Later layers override earlier layers and
// pod.Exports override any layer export with the same name (preserving first-seen order).
func (s *Stack) EffectivePodExports(podID string, resolvedLayers []ResolvedLayer) []protocol.ExportSpec {
	pod := s.Pods[podID]
	var out []protocol.ExportSpec
	indexByName := make(map[string]int)

	addExport := func(exp protocol.ExportSpec) {
		if idx, exists := indexByName[exp.Name]; exists {
			out[idx] = exp
			return
		}
		indexByName[exp.Name] = len(out)
		out = append(out, exp)
	}

	for _, rl := range resolvedLayers {
		for _, exp := range rl.Spec.Exports {
			addExport(exp)
		}
	}
	for _, exp := range pod.Exports {
		addExport(exp)
	}
	return out
}

// ValidateExportConflicts verifies there are no duplicate export names across the given
// active pod set (accounting for layer-owned exports and any extraRequires).
// When toolbus.conflict_policy is not "error", conflicts are permitted.
func (s *Stack) ValidateExportConflicts(podIDs []string, extraRequires map[string][]string) error {
	if s.Toolbus.ConflictPolicy != "error" {
		return nil
	}
	sortedPods := append([]string(nil), podIDs...)
	sort.Strings(sortedPods)

	exportOwners := make(map[string]string)
	for _, podID := range sortedPods {
		var extra []string
		if extraRequires != nil {
			extra = extraRequires[podID]
		}
		resolvedLayers, err := s.ResolvePodLayersWithExtra(podID, extra)
		if err != nil {
			return fmt.Errorf("pod %q: %w", podID, err)
		}
		for _, exp := range s.EffectivePodExports(podID, resolvedLayers) {
			if prevPod, exists := exportOwners[exp.Name]; exists && prevPod != podID {
				return fmt.Errorf("export name conflict %q between pod %q and pod %q", exp.Name, prevPod, podID)
			}
			exportOwners[exp.Name] = podID
		}
	}
	return nil
}

// LayerRoots returns the sorted transitive DAG root layer IDs for layerID
// (layers in its transitive closure with no requires; if layerID itself has no requires, returns [layerID]).
func (s *Stack) LayerRoots(layerID string) ([]string, error) {
	if _, ok := s.Layers[layerID]; !ok {
		return nil, fmt.Errorf("unknown layer %q", layerID)
	}
	resolved, err := s.resolveLayerList([]string{layerID})
	if err != nil {
		return nil, err
	}
	var roots []string
	for _, rl := range resolved {
		if len(rl.Spec.Requires) == 0 {
			roots = append(roots, rl.ID)
		}
	}
	sort.Strings(roots)
	return roots, nil
}

func podAcceptsLayer(pod PodSpec, layerID string, roots []string) bool {
	if len(pod.AcceptsLayers) == 0 {
		return false
	}
	accepted := make(map[string]bool, len(pod.AcceptsLayers))
	for _, entry := range pod.AcceptsLayers {
		accepted[entry] = true
	}
	if accepted["*"] || accepted[layerID] {
		return true
	}
	if len(roots) == 0 {
		return false
	}
	for _, r := range roots {
		if !accepted[r] {
			return false
		}
	}
	return true
}

// PlanLayerAttachments resolves dynamic --layers arguments (<layer> or <pod>:<layer>,
// comma-separated) against activePods using declarative pod accepts_layers compatibility
// and layer_host_priority placement rules.
func (s *Stack) PlanLayerAttachments(activePods []string, layerArgs []string) ([]string, map[string][]string, error) {
	activeSet := make(map[string]bool, len(activePods))
	for _, podID := range activePods {
		if _, ok := s.Pods[podID]; !ok {
			return nil, nil, fmt.Errorf("unknown active pod %q", podID)
		}
		activeSet[podID] = true
	}

	type explicitBinding struct {
		podID   string
		layerID string
	}
	var explicit []explicitBinding
	var implicit []string

	for _, raw := range layerArgs {
		for _, tok := range strings.Split(raw, ",") {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			if podID, layerID, hasColon := strings.Cut(tok, ":"); hasColon {
				podID = strings.TrimSpace(podID)
				layerID = strings.TrimSpace(layerID)
				if podID == "" || layerID == "" {
					return nil, nil, fmt.Errorf("invalid layer attachment %q (expected <layer> or <pod>:<layer>)", tok)
				}
				explicit = append(explicit, explicitBinding{podID: podID, layerID: layerID})
			} else {
				implicit = append(implicit, tok)
			}
		}
	}

	extraRequires := make(map[string][]string)
	extraSeen := make(map[string]map[string]bool)
	addExtra := func(podID, layerID string) {
		if extraSeen[podID] == nil {
			extraSeen[podID] = make(map[string]bool)
		}
		if extraSeen[podID][layerID] {
			return
		}
		extraSeen[podID][layerID] = true
		extraRequires[podID] = append(extraRequires[podID], layerID)
	}

	// Process explicit <pod>:<layer> bindings first so explicitly targeted pods are
	// considered active when placing subsequent implicit layers.
	for _, b := range explicit {
		pod, ok := s.Pods[b.podID]
		if !ok {
			return nil, nil, fmt.Errorf("unknown pod %q in layer attachment %q", b.podID, b.podID+":"+b.layerID)
		}
		if _, ok := s.Layers[b.layerID]; !ok {
			return nil, nil, fmt.Errorf("unknown layer %q in layer attachment %q", b.layerID, b.podID+":"+b.layerID)
		}
		roots, err := s.LayerRoots(b.layerID)
		if err != nil {
			return nil, nil, err
		}
		if len(pod.AcceptsLayers) > 0 && !podAcceptsLayer(pod, b.layerID, roots) {
			return nil, nil, fmt.Errorf("pod %q is not compatible with layer %q (roots: %v; accepts_layers: %v)", b.podID, b.layerID, roots, pod.AcceptsLayers)
		}
		activeSet[b.podID] = true
		addExtra(b.podID, b.layerID)
	}

	allPodIDs := sortedKeys(s.Pods)
	for _, layerID := range implicit {
		if _, ok := s.Layers[layerID]; !ok {
			return nil, nil, fmt.Errorf("unknown layer %q", layerID)
		}
		roots, err := s.LayerRoots(layerID)
		if err != nil {
			return nil, nil, err
		}

		// 1. Prefer already-active compatible pods (highest layer_host_priority wins).
		var compatActive []string
		for _, pid := range sortedKeys(activeSet) {
			if podAcceptsLayer(s.Pods[pid], layerID, roots) {
				compatActive = append(compatActive, pid)
			}
		}
		if len(compatActive) == 1 {
			addExtra(compatActive[0], layerID)
			continue
		}
		if len(compatActive) > 1 {
			bestPrio := s.Pods[compatActive[0]].LayerHostPriority
			var best []string
			for _, pid := range compatActive {
				prio := s.Pods[pid].LayerHostPriority
				if prio > bestPrio {
					bestPrio = prio
					best = []string{pid}
				} else if prio == bestPrio {
					best = append(best, pid)
				}
			}
			if len(best) > 1 {
				return nil, nil, fmt.Errorf("ambiguous active host pod for layer %q: pods %v tie at layer_host_priority=%d (disambiguate with <pod>:%s or set distinct layer_host_priority)", layerID, best, bestPrio, layerID)
			}
			addExtra(best[0], layerID)
			continue
		}

		// 2. No active pod is compatible: auto-activate the lowest-priority compatible fallback pod.
		var compatAll []string
		for _, pid := range allPodIDs {
			if podAcceptsLayer(s.Pods[pid], layerID, roots) {
				compatAll = append(compatAll, pid)
			}
		}
		if len(compatAll) == 0 {
			return nil, nil, fmt.Errorf("layer %q (roots: %v) has no compatible host pod declaring accepts_layers", layerID, roots)
		}
		bestPrio := s.Pods[compatAll[0]].LayerHostPriority
		var best []string
		for _, pid := range compatAll {
			prio := s.Pods[pid].LayerHostPriority
			if prio < bestPrio {
				bestPrio = prio
				best = []string{pid}
			} else if prio == bestPrio {
				best = append(best, pid)
			}
		}
		if len(best) > 1 {
			return nil, nil, fmt.Errorf("ambiguous fallback host pod for layer %q: pods %v tie at layer_host_priority=%d (disambiguate with <pod>:%s or set distinct layer_host_priority)", layerID, best, bestPrio, layerID)
		}
		chosen := best[0]
		activeSet[chosen] = true
		addExtra(chosen, layerID)
	}

	finalPods := sortedKeys(activeSet)
	for _, podID := range sortedKeys(extraRequires) {
		if _, err := s.ResolvePodLayersWithExtra(podID, extraRequires[podID]); err != nil {
			return nil, nil, fmt.Errorf("pod %q: %w", podID, err)
		}
	}
	return finalPods, extraRequires, nil
}

// ResolvePodLayers returns the transitively required layers for podID in topological order
// (base dependencies first, dependent layers after), and verifies there are no mount target collisions.
func (s *Stack) ResolvePodLayers(podID string) ([]ResolvedLayer, error) {
	return s.ResolvePodLayersWithExtra(podID, nil)
}

// ResolvePodLayersWithExtra resolves pod.Requires merged with extraRequires in topological order
// with diamond deduplication and mount_target collision detection.
func (s *Stack) ResolvePodLayersWithExtra(podID string, extraRequires []string) ([]ResolvedLayer, error) {
	pod, ok := s.Pods[podID]
	if !ok {
		return nil, fmt.Errorf("unknown pod %q", podID)
	}
	combined := make([]string, 0, len(pod.Requires)+len(extraRequires))
	seen := make(map[string]bool, len(pod.Requires)+len(extraRequires))
	for _, dep := range pod.Requires {
		if _, exists := s.Layers[dep]; !exists {
			return nil, fmt.Errorf("requires unknown layer %q", dep)
		}
		if !seen[dep] {
			seen[dep] = true
			combined = append(combined, dep)
		}
	}
	for _, dep := range extraRequires {
		if _, exists := s.Layers[dep]; !exists {
			return nil, fmt.Errorf("requires unknown layer %q", dep)
		}
		if !seen[dep] {
			seen[dep] = true
			combined = append(combined, dep)
		}
	}
	resolved, err := s.resolveLayerList(combined)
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
