package render

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/tooldock/tooldock/internal/protocol"
	"github.com/tooldock/tooldock/internal/spec"
	"github.com/tooldock/tooldock/internal/toolbus"
)

type Options struct {
	SpecDir             string
	OutDir              string
	PodFilter           []string // optional subset of pods to start statically ("none" starts 0 static pods)
	Layers              []string // optional dynamic layer attachments (<layer> or <pod>:<layer>, comma-separated)
	NoHarness           bool
	WithBroker          bool
	Lazy                bool // implies WithBroker; enables transparent cold-start for non-autostart pods
	IdleTimeoutSec      int  // optional override for broker idle pod auto-reclaim (seconds)
	BrokerScopeSelected bool // scope broker whitelist strictly to selected pods (+ auto-activated layer hosts); omit broker if no selected pods are lazy
}

type Result struct {
	ComposePath  string
	CatalogPath  string
	SnippetPath  string
	ProfilePath  string
	BrokerPath   string
	RenderedPods []string
}

type composeFile struct {
	Name     string                    `yaml:"name,omitempty"`
	Services map[string]composeService `yaml:"services"`
	Volumes  map[string]composeVolDef  `yaml:"volumes,omitempty"`
}

type composeService struct {
	Image       string            `yaml:"image"`
	Platform    string            `yaml:"platform,omitempty"`
	User        string            `yaml:"user,omitempty"`
	Init        bool              `yaml:"init,omitempty"`
	Entrypoint  []string          `yaml:"entrypoint,omitempty"`
	Command     []string          `yaml:"command,omitempty"`
	WorkingDir  string            `yaml:"working_dir,omitempty"`
	Environment map[string]string `yaml:"environment,omitempty"`
	Volumes     []any             `yaml:"volumes,omitempty"`
	CapAdd      []string          `yaml:"cap_add,omitempty"`
	SecurityOpt []string          `yaml:"security_opt,omitempty"`
	ShmSize     string            `yaml:"shm_size,omitempty"`
	NetworkMode string            `yaml:"network_mode,omitempty"`
	ExtraHosts  []string          `yaml:"extra_hosts,omitempty"`
	Ports       []string          `yaml:"ports,omitempty"`
	DependsOn   []string          `yaml:"depends_on,omitempty"`
}

type composeMount struct {
	Type     string `yaml:"type"`
	Source   string `yaml:"source"`
	Target   string `yaml:"target"`
	ReadOnly bool   `yaml:"read_only,omitempty"`
}

type composeVolDef struct {
	Name string `yaml:"name,omitempty"`
}

// Render resolves DAG layers for the selected pods and writes:
// - <OutDir>/configs/<pod>.json
// - <OutDir>/catalog.json
// - <OutDir>/docker-compose.generated.yml
// - <OutDir>/harness-attach.snippet.yml
func Render(s *spec.Stack, opts Options) (*Result, error) {
	globalLazy := opts.Lazy || (s.Toolbus.Broker != nil && s.Toolbus.Broker.Lazy)
	brokerEnabled := opts.WithBroker || globalLazy || (s.Toolbus.Broker != nil && s.Toolbus.Broker.Enabled)

	var selectedPods []string
	var err error
	if len(opts.PodFilter) == 0 && opts.BrokerScopeSelected {
		for _, id := range allSortedPods(s) {
			pod := s.Pods[id]
			if pod.Autostart != nil && !*pod.Autostart {
				continue
			}
			selectedPods = append(selectedPods, id)
		}
	} else {
		selectedPods, err = SelectStaticPods(s, opts.PodFilter, globalLazy)
		if err != nil {
			return nil, err
		}
	}
	var extraRequires map[string][]string
	if len(opts.Layers) > 0 {
		selectedPods, extraRequires, err = s.PlanLayerAttachments(selectedPods, opts.Layers)
		if err != nil {
			return nil, err
		}
	}
	if err := s.ValidateExportConflicts(selectedPods, extraRequires); err != nil {
		return nil, err
	}

	// Split selectedPods into static (eager compose services) vs lazy (broker-managed cold-start).
	var staticPods []string
	lazySelectedSet := make(map[string]bool)
	for _, id := range selectedPods {
		if isPodLazy(s.Pods[id], globalLazy, brokerEnabled) {
			lazySelectedSet[id] = true
		} else {
			staticPods = append(staticPods, id)
		}
	}
	if opts.BrokerScopeSelected && len(lazySelectedSet) == 0 {
		brokerEnabled = false
	}

	if err := os.MkdirAll(filepath.Join(opts.OutDir, "configs"), 0o755); err != nil {
		return nil, fmt.Errorf("mkdir outdir: %w", err)
	}

	staticSet := make(map[string]bool, len(staticPods))
	for _, id := range staticPods {
		staticSet[id] = true
	}

	allPods := allSortedPods(s)
	podsToConfig := staticPods
	if brokerEnabled {
		if opts.BrokerScopeSelected {
			podsToConfig = selectedPods
		} else {
			// Broker whitelists all pods declared in tooldock.yaml so any pod can be mounted on demand.
			podsToConfig = allPods
		}
	}

	busVolKey := "toolbus-bus"
	shimsVolKey := "toolbus-shims"
	wsVolKey := "workspace"
	busVolName := s.Project + "-toolbus-bus"
	shimsVolName := s.Project + "-toolbus-shims"
	wsVolName := s.Project + "-workspace"

	cf := composeFile{
		Name:     s.Project,
		Services: make(map[string]composeService, len(staticPods)+2),
		Volumes: map[string]composeVolDef{
			busVolKey:   {Name: busVolName},
			shimsVolKey: {Name: shimsVolName},
		},
	}

	var workspaceMount any
	var brokerWSMount protocol.BrokerMountSpec
	if strings.TrimSpace(s.Workspace.HostPath) != "" {
		wsHost := s.Workspace.HostPath
		if !filepath.IsAbs(wsHost) {
			wsHost = filepath.Join(opts.SpecDir, wsHost)
		}
		absWS, err := filepath.Abs(wsHost)
		if err != nil {
			return nil, fmt.Errorf("resolve workspace host_path: %w", err)
		}
		if err := os.MkdirAll(absWS, 0o755); err != nil {
			return nil, fmt.Errorf("mkdir workspace %s: %w", absWS, err)
		}
		workspaceMount = composeMount{
			Type:   "bind",
			Source: absWS,
			Target: s.Workspace.MountPath,
		}
		brokerWSMount = protocol.BrokerMountSpec{
			Type:   "bind",
			Source: absWS,
			Target: s.Workspace.MountPath,
		}
	} else {
		cf.Volumes[wsVolKey] = composeVolDef{Name: wsVolName}
		workspaceMount = composeMount{
			Type:   "volume",
			Source: wsVolKey,
			Target: s.Workspace.MountPath,
		}
		brokerWSMount = protocol.BrokerMountSpec{
			Type:   "volume",
			Source: wsVolName,
			Target: s.Workspace.MountPath,
		}
	}

	plannedCatalog := protocol.Catalog{
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	}

	var brokerCfg *protocol.BrokerConfig
	if brokerEnabled {
		maxActive := 0
		mountTimeout := 30
		idleTimeout := 0
		cleanupOnExit := true
		if s.Toolbus.Broker != nil {
			maxActive = s.Toolbus.Broker.MaxActivePods
			if s.Toolbus.Broker.MountTimeoutSec > 0 {
				mountTimeout = s.Toolbus.Broker.MountTimeoutSec
			}
			idleTimeout = s.Toolbus.Broker.IdleTimeoutSec
			if s.Toolbus.Broker.CleanupOnExit != nil {
				cleanupOnExit = *s.Toolbus.Broker.CleanupOnExit
			}
		}
		if opts.IdleTimeoutSec > 0 {
			idleTimeout = opts.IdleTimeoutSec
		}
		brokerCfg = &protocol.BrokerConfig{
			Project:         s.Project,
			HarnessArch:     s.Toolbus.HarnessArch,
			SocketDir:       s.Toolbus.SocketDir,
			ShimDir:         s.Toolbus.ShimDir,
			ToolbusRoot:     "/",
			ConflictPolicy:  s.Toolbus.ConflictPolicy,
			MaxHops:         s.Toolbus.MaxHops,
			MaxActivePods:   maxActive,
			IdleTimeoutSec:  idleTimeout,
			DockerSocket:    "/var/run/docker.sock",
			MountTimeoutSec: mountTimeout,
			CleanupOnExit:   cleanupOnExit,
			Pods:            make(map[string]protocol.BrokerPodSpec, len(podsToConfig)),
		}
	}

	plannedToolsSeen := make(map[string]bool)
	var dependServices []string
	for _, podID := range podsToConfig {
		pod := s.Pods[podID]
		resolvedLayers, err := s.ResolvePodLayersWithExtra(podID, extraRequires[podID])
		if err != nil {
			return nil, fmt.Errorf("pod %q: %w", podID, err)
		}
		effectiveExports := s.EffectivePodExports(podID, resolvedLayers)

		// Build topological env steps: layers in DAG order, then pod env last.
		var envSteps []protocol.EnvOps
		var layerIDs []string
		for _, rl := range resolvedLayers {
			layerIDs = append(layerIDs, rl.ID)
			if hasEnvOps(rl.Spec.Env) {
				envSteps = append(envSteps, rl.Spec.Env)
			}
		}
		if hasEnvOps(pod.Env) {
			envSteps = append(envSteps, pod.Env)
		}

		podPlatform := s.EffectivePodPlatform(podID)

		execTimeout := s.Toolbus.ExecTimeoutSec
		if pod.ExecTimeoutSec > 0 {
			execTimeout = pod.ExecTimeoutSec
		}
		runUID, runGID := resolvePodUIDGID(s.Workspace, pod)

		podCfg := protocol.PodConfig{
			Pod:            podID,
			Platform:       podPlatform,
			HarnessArch:    s.Toolbus.HarnessArch,
			SocketDir:      s.Toolbus.SocketDir,
			ShimDir:        s.Toolbus.ShimDir,
			ToolbusRoot:    s.Toolbus.ToolbusRoot,
			WorkspacePath:  s.Workspace.MountPath,
			ConflictPolicy: s.Toolbus.ConflictPolicy,
			MaxHops:        s.Toolbus.MaxHops,
			ExecTimeoutSec: execTimeout,
			RunAsUID:       runUID,
			RunAsGID:       runGID,
			ForwardEnv:     s.Toolbus.ForwardEnv,
			EnvSteps:       envSteps,
			Daemons:        pod.Daemons,
			Exports:        effectiveExports,
		}

		cfgPath := filepath.Join(opts.OutDir, "configs", podID+".json")
		cfgBytes, err := json.MarshalIndent(podCfg, "", "  ")
		if err != nil {
			return nil, err
		}
		if err := toolbus.AtomicWriteFile(cfgPath, cfgBytes, 0o644); err != nil {
			return nil, fmt.Errorf("write pod config %s: %w", cfgPath, err)
		}

		absCfgPath, err := filepath.Abs(cfgPath)
		if err != nil {
			return nil, err
		}

		// Choose matching static tool-agent binary inside the mounted toolbus image.
		agentBin := filepath.Join(s.Toolbus.ToolbusRoot, "arch", toolbus.ArchSlug(podPlatform), "tool-agent")
		entrypoint := []string{agentBin, "--config", "/etc/tooldock/pod.json"}

		regExports := make([]protocol.CatalogExport, 0, len(effectiveExports))
		for _, exp := range effectiveExports {
			regExports = append(regExports, protocol.CatalogExport{
				Name:    exp.Name,
				Pod:     podID,
				Summary: exp.Summary,
			})
		}

		if brokerCfg != nil {
			shmBytes, err := parseByteSize(pod.ShmSize)
			if err != nil {
				return nil, fmt.Errorf("pod %q shm_size %q: %w", podID, pod.ShmSize, err)
			}
			bMounts := []protocol.BrokerMountSpec{
				{Type: "image", Source: s.Toolbus.Image, Target: s.Toolbus.ToolbusRoot, ReadOnly: true},
			}
			for _, rl := range resolvedLayers {
				bMounts = append(bMounts, protocol.BrokerMountSpec{
					Type:     "image",
					Source:   rl.Spec.Image,
					Target:   rl.Spec.MountTarget,
					ReadOnly: true,
				})
			}
			bMounts = append(bMounts,
				brokerWSMount,
				protocol.BrokerMountSpec{Type: "volume", Source: busVolName, Target: s.Toolbus.SocketDir},
				protocol.BrokerMountSpec{Type: "volume", Source: shimsVolName, Target: s.Toolbus.ShimDir},
				protocol.BrokerMountSpec{Type: "bind", Source: absCfgPath, Target: "/etc/tooldock/pod.json", ReadOnly: true},
			)
			for _, extra := range pod.ExtraVolumes {
				bm, err := parseExtraVolume(extra, opts.SpecDir)
				if err != nil {
					return nil, fmt.Errorf("pod %q extra_volume %q: %w", podID, extra, err)
				}
				bMounts = append(bMounts, bm)
			}

			podLazy := isPodLazy(pod, globalLazy, brokerEnabled)
			podSharing := pod.Sharing
			if podSharing == "" {
				podSharing = "shared"
			}
			podIdleTimeout := pod.IdleTimeoutSec
			if opts.IdleTimeoutSec > 0 {
				podIdleTimeout = opts.IdleTimeoutSec
			}
			brokerCfg.Pods[podID] = protocol.BrokerPodSpec{
				Pod:            podID,
				ContainerName:  s.Project + "-dyn-" + podID,
				ServiceAlias:   "pod-" + podID,
				Image:          pod.Image,
				Platform:       pod.Platform,
				Sharing:        podSharing,
				Lazy:           podLazy,
				IdleTimeoutSec: podIdleTimeout,
				Entrypoint:     entrypoint,
				WorkingDir:     s.Workspace.MountPath,
				CapAdd:         pod.CapAdd,
				SecurityOpt:    pod.SecurityOpt,
				ShmSizeBytes:   shmBytes,
				NetworkMode:    pod.NetworkMode,
				ComposeNetwork: s.Project + "_default",
				ExtraHosts:     pod.ExtraHosts,
				Mounts:         bMounts,
				Layers:         layerIDs,
				Exports:        regExports,
			}

			if !staticSet[podID] && podLazy {
				for _, exp := range regExports {
					if !plannedToolsSeen[exp.Name] {
						plannedToolsSeen[exp.Name] = true
						plannedCatalog.Tools = append(plannedCatalog.Tools, exp)
					}
				}
				plannedCatalog.Pods = append(plannedCatalog.Pods, protocol.RegistryEntry{
					Pod:      podID,
					Sharing:  podSharing,
					Status:   "lazy",
					Platform: podPlatform,
					Socket:   filepath.Join(s.Toolbus.SocketDir, "broker.sock"),
					Exports:  regExports,
				})
			}
		}

		if !staticSet[podID] {
			continue
		}

		mounts := []any{
			// 1. Inject ToolBus runtime read-only into unmodified Pod image.
			composeMount{
				Type:     "image",
				Source:   s.Toolbus.Image,
				Target:   s.Toolbus.ToolbusRoot,
				ReadOnly: true,
			},
		}
		// 2. Mount all transitively required DAG layers as read-only OCI image volumes.
		for _, rl := range resolvedLayers {
			mounts = append(mounts, composeMount{
				Type:     "image",
				Source:   rl.Spec.Image,
				Target:   rl.Spec.MountTarget,
				ReadOnly: true,
			})
		}
		// 3. Shared workspace, ToolBus sockets, shims, and immutable pod config.
		mounts = append(mounts,
			workspaceMount,
			composeMount{Type: "volume", Source: busVolKey, Target: s.Toolbus.SocketDir},
			composeMount{Type: "volume", Source: shimsVolKey, Target: s.Toolbus.ShimDir},
			composeMount{Type: "bind", Source: absCfgPath, Target: "/etc/tooldock/pod.json", ReadOnly: true},
		)
		for _, extra := range pod.ExtraVolumes {
			mounts = append(mounts, extra)
		}

		svcName := "pod-" + podID
		dependServices = append(dependServices, svcName)
		cf.Services[svcName] = composeService{
			Image:       pod.Image,
			Platform:    pod.Platform,
			Init:        true,
			Entrypoint:  entrypoint,
			WorkingDir:  s.Workspace.MountPath,
			Volumes:     mounts,
			CapAdd:      pod.CapAdd,
			SecurityOpt: pod.SecurityOpt,
			ShmSize:     pod.ShmSize,
			NetworkMode: pod.NetworkMode,
			ExtraHosts:  pod.ExtraHosts,
		}

		for _, exp := range regExports {
			if !plannedToolsSeen[exp.Name] {
				plannedToolsSeen[exp.Name] = true
				plannedCatalog.Tools = append(plannedCatalog.Tools, exp)
			}
		}
		plannedCatalog.Pods = append(plannedCatalog.Pods, protocol.RegistryEntry{
			Pod:      podID,
			Platform: podPlatform,
			Socket:   filepath.Join(s.Toolbus.SocketDir, podID+".sock"),
			Exports:  regExports,
		})
	}

	var brokerPath string
	if brokerCfg != nil {
		brokerPath = filepath.Join(opts.OutDir, "configs", "broker.json")
		brokerBytes, err := json.MarshalIndent(brokerCfg, "", "  ")
		if err != nil {
			return nil, err
		}
		if err := toolbus.AtomicWriteFile(brokerPath, brokerBytes, 0o644); err != nil {
			return nil, fmt.Errorf("write broker config %s: %w", brokerPath, err)
		}
		absBrokerPath, err := filepath.Abs(brokerPath)
		if err != nil {
			return nil, err
		}

		dependServices = append(dependServices, "tooldock-broker")
		brokerEntrypoint := "/bin/tool-broker"
		if slug := toolbus.ArchSlug(s.DefaultPodPlatform()); slug != "" {
			brokerEntrypoint = filepath.Join("/arch", slug, "tool-broker")
		}
		cf.Services["tooldock-broker"] = composeService{
			Image:      s.Toolbus.Image,
			Entrypoint: []string{brokerEntrypoint, "--config", "/etc/tooldock/broker.json"},
			Volumes: []any{
				composeMount{Type: "bind", Source: "/var/run/docker.sock", Target: "/var/run/docker.sock"},
				composeMount{Type: "volume", Source: busVolKey, Target: s.Toolbus.SocketDir},
				composeMount{Type: "volume", Source: shimsVolKey, Target: s.Toolbus.ShimDir},
				composeMount{Type: "bind", Source: absBrokerPath, Target: "/etc/tooldock/broker.json", ReadOnly: true},
			},
		}
	}

	sort.Slice(plannedCatalog.Pods, func(i, j int) bool {
		return plannedCatalog.Pods[i].Pod < plannedCatalog.Pods[j].Pod
	})
	sort.Slice(plannedCatalog.Tools, func(i, j int) bool {
		return plannedCatalog.Tools[i].Name < plannedCatalog.Tools[j].Name
	})

	// Write a POSIX login-shell profile hook so `/bin/bash -lc` and `/bin/sh -lc`
	// preserve ToolBus shims on PATH even after `/etc/profile` resets PATH.
	profilePath := filepath.Join(opts.OutDir, "tooldock-profile.sh")
	profileContent := fmt.Sprintf(`# Generated by tooldock render: preserve ToolBus shims in login shells (e.g. /bin/bash -lc)
case ":$PATH:" in
  *:%q:*) ;;
  *) export PATH="%s:$PATH" ;;
esac
export TOOLBUS_SOCKET_DIR=%q
`, s.Toolbus.ShimDir, s.Toolbus.ShimDir, s.Toolbus.SocketDir)
	if err := toolbus.AtomicWriteFile(profilePath, []byte(profileContent), 0o644); err != nil {
		return nil, fmt.Errorf("write profile hook %s: %w", profilePath, err)
	}
	absProfilePath, err := filepath.Abs(profilePath)
	if err != nil {
		return nil, err
	}

	// Optionally include a blackbox Harness service for local testing or integrated compose.
	if s.Harness != nil && !opts.NoHarness {
		hEnv := make(map[string]string, len(s.Harness.Env)+2)
		for k, v := range s.Harness.Env {
			hEnv[k] = v
		}
		hEnv["TOOLBUS_SOCKET_DIR"] = s.Toolbus.SocketDir
		if existingPath, ok := hEnv["PATH"]; ok && existingPath != "" {
			hEnv["PATH"] = s.Toolbus.ShimDir + ":" + existingPath
		} else {
			hEnv["PATH"] = s.Toolbus.ShimDir + ":/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
		}

		hMounts := []any{
			workspaceMount,
			composeMount{Type: "volume", Source: busVolKey, Target: s.Toolbus.SocketDir, ReadOnly: true},
			composeMount{Type: "volume", Source: shimsVolKey, Target: s.Toolbus.ShimDir, ReadOnly: true},
			composeMount{Type: "bind", Source: absProfilePath, Target: "/etc/profile.d/tooldock.sh", ReadOnly: true},
		}
		for _, extra := range s.Harness.ExtraVolumes {
			hMounts = append(hMounts, extra)
		}

		cf.Services["harness"] = composeService{
			Image:       s.Harness.Image,
			Platform:    s.Harness.Platform,
			User:        s.Harness.User,
			Command:     s.Harness.Command,
			WorkingDir:  s.Workspace.MountPath,
			Environment: hEnv,
			Volumes:     hMounts,
			NetworkMode: s.Harness.NetworkMode,
			ExtraHosts:  s.Harness.ExtraHosts,
			Ports:       s.Harness.Ports,
			DependsOn:   dependServices,
		}
	}

	composeBytes, err := yaml.Marshal(&cf)
	if err != nil {
		return nil, fmt.Errorf("marshal compose: %w", err)
	}
	header := "# Generated by tooldock render. Do not edit by hand.\n"
	composePath := filepath.Join(opts.OutDir, "docker-compose.generated.yml")
	if err := toolbus.AtomicWriteFile(composePath, append([]byte(header), composeBytes...), 0o644); err != nil {
		return nil, fmt.Errorf("write compose: %w", err)
	}

	catBytes, err := json.MarshalIndent(plannedCatalog, "", "  ")
	if err != nil {
		return nil, err
	}
	catalogPath := filepath.Join(opts.OutDir, "catalog.json")
	if err := toolbus.AtomicWriteFile(catalogPath, catBytes, 0o644); err != nil {
		return nil, fmt.Errorf("write catalog: %w", err)
	}

	snippetPath := filepath.Join(opts.OutDir, "harness-attach.snippet.yml")
	snippet := renderAttachSnippet(s, absProfilePath)
	if err := toolbus.AtomicWriteFile(snippetPath, []byte(snippet), 0o644); err != nil {
		return nil, fmt.Errorf("write attach snippet: %w", err)
	}

	return &Result{
		ComposePath:  composePath,
		CatalogPath:  catalogPath,
		SnippetPath:  snippetPath,
		ProfilePath:  profilePath,
		BrokerPath:   brokerPath,
		RenderedPods: staticPods,
	}, nil
}

func renderAttachSnippet(s *spec.Stack, absProfilePath string) string {
	wsLine := fmt.Sprintf("      - %s-workspace:%s", s.Project, s.Workspace.MountPath)
	wsVolBlock := fmt.Sprintf("  %s-workspace:\n    external: true\n", s.Project)
	if s.Workspace.HostPath != "" {
		wsLine = fmt.Sprintf("      - %s:%s", s.Workspace.HostPath, s.Workspace.MountPath)
		wsVolBlock = ""
	}
	return fmt.Sprintf(`# Drop-in snippet to attach ANY external blackbox Harness container to this ToolDock stack
services:
  your-blackbox-harness:
    working_dir: %s
    environment:
      - TOOLBUS_SOCKET_DIR=%s
      - PATH=%s:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
    volumes:
%s
      - %s-toolbus-bus:%s:ro
      - %s-toolbus-shims:%s:ro
      - %s:/etc/profile.d/tooldock.sh:ro

volumes:
%s  %s-toolbus-bus:
    external: true
  %s-toolbus-shims:
    external: true
`,
		s.Workspace.MountPath,
		s.Toolbus.SocketDir,
		s.Toolbus.ShimDir,
		wsLine,
		s.Project, s.Toolbus.SocketDir,
		s.Project, s.Toolbus.ShimDir,
		absProfilePath,
		wsVolBlock,
		s.Project,
		s.Project,
	)
}

func isPodLazy(pod spec.PodSpec, globalLazy, brokerEnabled bool) bool {
	if !brokerEnabled {
		return false
	}
	if pod.Lazy != nil {
		return *pod.Lazy
	}
	if pod.Sharing == "exclusive" {
		return true
	}
	return globalLazy
}

func allSortedPods(s *spec.Stack) []string {
	out := make([]string, 0, len(s.Pods))
	for id := range s.Pods {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// SelectStaticPods resolves which pods should be started statically given an optional --pods filter.
func SelectStaticPods(s *spec.Stack, filter []string, globalLazy bool) ([]string, error) {
	if len(filter) == 0 {
		var out []string
		for _, id := range allSortedPods(s) {
			pod := s.Pods[id]
			if pod.Autostart != nil {
				if *pod.Autostart {
					out = append(out, id)
				}
				continue
			}
			if pod.Sharing == "exclusive" {
				continue
			}
			podLazy := globalLazy
			if pod.Lazy != nil {
				podLazy = *pod.Lazy
			}
			if podLazy {
				continue
			}
			out = append(out, id)
		}
		return out, nil
	}
	seen := make(map[string]bool)
	var out []string
	for _, raw := range filter {
		for _, id := range strings.Split(raw, ",") {
			id = strings.TrimSpace(id)
			if id == "" || seen[id] {
				continue
			}
			if id == "none" {
				return nil, nil
			}
			if _, ok := s.Pods[id]; !ok {
				return nil, fmt.Errorf("unknown pod %q in --pods filter", id)
			}
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}

func parseByteSize(raw string) (int64, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return 0, nil
	}
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "gb"):
		mult = 1024 * 1024 * 1024
		s = strings.TrimSuffix(s, "gb")
	case strings.HasSuffix(s, "g"):
		mult = 1024 * 1024 * 1024
		s = strings.TrimSuffix(s, "g")
	case strings.HasSuffix(s, "mb"):
		mult = 1024 * 1024
		s = strings.TrimSuffix(s, "mb")
	case strings.HasSuffix(s, "m"):
		mult = 1024 * 1024
		s = strings.TrimSuffix(s, "m")
	case strings.HasSuffix(s, "kb"):
		mult = 1024
		s = strings.TrimSuffix(s, "kb")
	case strings.HasSuffix(s, "k"):
		mult = 1024
		s = strings.TrimSuffix(s, "k")
	case strings.HasSuffix(s, "b"):
		s = strings.TrimSuffix(s, "b")
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid byte size %q", raw)
	}
	return n * mult, nil
}

func parseExtraVolume(specStr, specDir string) (protocol.BrokerMountSpec, error) {
	parts := strings.Split(specStr, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return protocol.BrokerMountSpec{}, fmt.Errorf("expected src:dst[:ro]")
	}
	src, dst := parts[0], parts[1]
	ro := len(parts) == 3 && strings.Contains(parts[2], "ro")
	mountType := "volume"
	if strings.HasPrefix(src, "/") || strings.HasPrefix(src, ".") {
		mountType = "bind"
		if !filepath.IsAbs(src) {
			abs, err := filepath.Abs(filepath.Join(specDir, src))
			if err != nil {
				return protocol.BrokerMountSpec{}, err
			}
			src = abs
		}
	}
	return protocol.BrokerMountSpec{
		Type:     mountType,
		Source:   src,
		Target:   dst,
		ReadOnly: ro,
	}, nil
}

func hasEnvOps(ops protocol.EnvOps) bool {
	return len(ops.Set) > 0 || len(ops.Prepend) > 0 || len(ops.Append) > 0
}

func resolvePodUIDGID(ws spec.WorkspaceSpec, pod spec.PodSpec) (*int, *int) {
	uid := pod.UID
	gid := pod.GID
	if uid == nil && gid == nil && (ws.UID != nil || ws.GID != nil) {
		// Pods requiring raw network capabilities keep root unless pod.uid is explicitly set.
		needsRootNet := false
		for _, capName := range pod.CapAdd {
			upper := strings.ToUpper(strings.TrimSpace(capName))
			if upper == "NET_RAW" || upper == "NET_ADMIN" {
				needsRootNet = true
				break
			}
		}
		if !needsRootNet {
			uid = ws.UID
			gid = ws.GID
		}
	}
	if uid != nil && gid == nil {
		gid = uid
	}
	if gid != nil && uid == nil {
		uid = gid
	}
	return uid, gid
}
