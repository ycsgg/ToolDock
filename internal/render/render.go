package render

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/tooldock/tooldock/internal/protocol"
	"github.com/tooldock/tooldock/internal/spec"
	"github.com/tooldock/tooldock/internal/toolbus"
)

type Options struct {
	SpecDir    string
	OutDir     string
	PodFilter  []string // optional subset of pods to assemble
	NoHarness  bool
}

type Result struct {
	ComposePath  string
	CatalogPath  string
	SnippetPath  string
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
	if err := os.MkdirAll(filepath.Join(opts.OutDir, "configs"), 0o755); err != nil {
		return nil, fmt.Errorf("mkdir outdir: %w", err)
	}

	selectedPods, err := selectPods(s, opts.PodFilter)
	if err != nil {
		return nil, err
	}

	busVolKey := "toolbus-bus"
	shimsVolKey := "toolbus-shims"
	wsVolKey := "workspace"

	cf := composeFile{
		Name:     s.Project,
		Services: make(map[string]composeService, len(selectedPods)+1),
		Volumes: map[string]composeVolDef{
			busVolKey:   {Name: s.Project + "-toolbus-bus"},
			shimsVolKey: {Name: s.Project + "-toolbus-shims"},
		},
	}

	var workspaceMount any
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
	} else {
		cf.Volumes[wsVolKey] = composeVolDef{Name: s.Project + "-workspace"}
		workspaceMount = composeMount{
			Type:   "volume",
			Source: wsVolKey,
			Target: s.Workspace.MountPath,
		}
	}

	plannedCatalog := protocol.Catalog{
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	}

	var podServiceNames []string
	for _, podID := range selectedPods {
		pod := s.Pods[podID]
		resolvedLayers, err := s.ResolvePodLayers(podID)
		if err != nil {
			return nil, fmt.Errorf("pod %q: %w", podID, err)
		}

		// Build topological env steps: layers in DAG order, then pod env last.
		var envSteps []protocol.EnvOps
		for _, rl := range resolvedLayers {
			if hasEnvOps(rl.Spec.Env) {
				envSteps = append(envSteps, rl.Spec.Env)
			}
		}
		if hasEnvOps(pod.Env) {
			envSteps = append(envSteps, pod.Env)
		}

		podPlatform := pod.Platform
		if podPlatform == "" {
			podPlatform = s.Toolbus.HarnessArch
		}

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
			ForwardEnv:     s.Toolbus.ForwardEnv,
			EnvSteps:       envSteps,
			Daemons:        pod.Daemons,
			Exports:        pod.Exports,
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
		podServiceNames = append(podServiceNames, svcName)
		cf.Services[svcName] = composeService{
			Image:       pod.Image,
			Platform:    pod.Platform,
			Init:        true,
			Entrypoint:  []string{agentBin, "--config", "/etc/tooldock/pod.json"},
			WorkingDir:  s.Workspace.MountPath,
			Volumes:     mounts,
			CapAdd:      pod.CapAdd,
			SecurityOpt: pod.SecurityOpt,
			ShmSize:     pod.ShmSize,
			NetworkMode: pod.NetworkMode,
		}

		regExports := make([]protocol.CatalogExport, 0, len(pod.Exports))
		for _, exp := range pod.Exports {
			ce := protocol.CatalogExport{
				Name:    exp.Name,
				Pod:     podID,
				Summary: exp.Summary,
			}
			regExports = append(regExports, ce)
			plannedCatalog.Tools = append(plannedCatalog.Tools, ce)
		}
		plannedCatalog.Pods = append(plannedCatalog.Pods, protocol.RegistryEntry{
			Pod:      podID,
			Platform: podPlatform,
			Socket:   filepath.Join(s.Toolbus.SocketDir, podID+".sock"),
			Exports:  regExports,
		})
	}

	sort.Slice(plannedCatalog.Tools, func(i, j int) bool {
		return plannedCatalog.Tools[i].Name < plannedCatalog.Tools[j].Name
	})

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
			composeMount{Type: "volume", Source: busVolKey, Target: s.Toolbus.SocketDir},
			composeMount{Type: "volume", Source: shimsVolKey, Target: s.Toolbus.ShimDir, ReadOnly: true},
		}
		for _, extra := range s.Harness.ExtraVolumes {
			hMounts = append(hMounts, extra)
		}

		cf.Services["harness"] = composeService{
			Image:       s.Harness.Image,
			Platform:    s.Harness.Platform,
			Command:     s.Harness.Command,
			WorkingDir:  s.Workspace.MountPath,
			Environment: hEnv,
			Volumes:     hMounts,
			NetworkMode: s.Harness.NetworkMode,
			Ports:       s.Harness.Ports,
			DependsOn:   podServiceNames,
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
	snippet := renderAttachSnippet(s)
	if err := toolbus.AtomicWriteFile(snippetPath, []byte(snippet), 0o644); err != nil {
		return nil, fmt.Errorf("write attach snippet: %w", err)
	}

	return &Result{
		ComposePath:  composePath,
		CatalogPath:  catalogPath,
		SnippetPath:  snippetPath,
		RenderedPods: selectedPods,
	}, nil
}

func renderAttachSnippet(s *spec.Stack) string {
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
      - %s-toolbus-bus:%s
      - %s-toolbus-shims:%s:ro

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
		wsVolBlock,
		s.Project,
		s.Project,
	)
}

func selectPods(s *spec.Stack, filter []string) ([]string, error) {
	if len(filter) == 0 {
		out := make([]string, 0, len(s.Pods))
		for id := range s.Pods {
			out = append(out, id)
		}
		sort.Strings(out)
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

func hasEnvOps(ops protocol.EnvOps) bool {
	return len(ops.Set) > 0 || len(ops.Prepend) > 0 || len(ops.Append) > 0
}
