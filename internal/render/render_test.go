package render

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/tooldock/tooldock/internal/protocol"
	"github.com/tooldock/tooldock/internal/spec"
)

func boolPtr(v bool) *bool { return &v }

func makeComposableStack() *spec.Stack {
	s := &spec.Stack{
		Version: 1,
		Project: "test-compose",
		Layers: map[string]spec.LayerSpec{
			"rt-python312": {
				Image:       "example/rt-python312:1",
				MountTarget: "/opt/rt/py312",
				Env: protocol.EnvOps{
					Set:     map[string]string{"PYTHONHOME": "/opt/rt/py312"},
					Prepend: map[string]string{"PATH": "/opt/rt/py312/bin"},
				},
				Exports: []protocol.ExportSpec{
					{Name: "python3", Bin: "/opt/rt/py312/bin/python3", Summary: "Layer Python 3.12"},
				},
			},
			"pkg-crypto-py": {
				Image:       "example/pkg-crypto-py:1",
				MountTarget: "/opt/pkgs/crypto-py",
				Requires:    []string{"rt-python312"},
				Env: protocol.EnvOps{
					Prepend: map[string]string{"PYTHONPATH": "/opt/pkgs/crypto-py/site-packages"},
				},
				Exports: []protocol.ExportSpec{
					{Name: "crypto-tool", Bin: "/opt/pkgs/crypto-py/bin/crypto-tool", Summary: "Crypto CLI"},
				},
			},
			"pkg-web-py": {
				Image:       "example/pkg-web-py:1",
				MountTarget: "/opt/pkgs/web-py",
				Requires:    []string{"rt-python312"},
				Env: protocol.EnvOps{
					Prepend: map[string]string{"PYTHONPATH": "/opt/pkgs/web-py/site-packages"},
				},
				Exports: []protocol.ExportSpec{
					{Name: "sqlmap", Bin: "/opt/pkgs/web-py/bin/sqlmap", Summary: "SQLMap"},
				},
			},
			"rt-jdk21": {
				Image:       "example/rt-jdk21:1",
				MountTarget: "/opt/rt/jdk21",
				Env: protocol.EnvOps{
					Set:     map[string]string{"JAVA_HOME": "/opt/rt/jdk21"},
					Prepend: map[string]string{"PATH": "/opt/rt/jdk21/bin"},
				},
				Exports: []protocol.ExportSpec{
					{Name: "javac", Bin: "/opt/rt/jdk21/bin/javac", Summary: "JDK 21"},
				},
			},
			"pkg-jadx": {
				Image:       "example/pkg-jadx:1",
				MountTarget: "/opt/pkgs/jadx",
				Requires:    []string{"rt-jdk21"},
				Exports: []protocol.ExportSpec{
					{Name: "jadx", Bin: "/opt/pkgs/jadx/bin/jadx", Summary: "JADX"},
				},
			},
		},
		Pods: map[string]spec.PodSpec{
			"py-tools": {
				Image:             "debian:bookworm-slim",
				Autostart:         boolPtr(false),
				AcceptsLayers:     []string{"rt-python312"},
				LayerHostPriority: 10,
			},
			"pwn": {
				Image:             "example/pod-pwn:1",
				CapAdd:            []string{"SYS_PTRACE"},
				AcceptsLayers:     []string{"rt-python312"},
				LayerHostPriority: 50,
				Exports: []protocol.ExportSpec{
					{Name: "gdb", Bin: "/usr/bin/gdb", Summary: "GNU Debugger"},
					{Name: "python3", Bin: "/usr/bin/python3", Summary: "Pwn Python override"},
				},
			},
			"jvm-tools": {
				Image:             "alpine:3.21",
				Autostart:         boolPtr(false),
				AcceptsLayers:     []string{"rt-jdk21"},
				LayerHostPriority: 10,
			},
			"re": {
				Image:             "example/pod-re:1",
				AcceptsLayers:     []string{"rt-jdk21"},
				LayerHostPriority: 50,
				Exports: []protocol.ExportSpec{
					{Name: "r2", Bin: "/usr/bin/r2", Summary: "radare2"},
				},
			},
		},
	}
	s.ApplyDefaults()
	return s
}

func readPodConfig(t *testing.T, outDir, podID string) protocol.PodConfig {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(outDir, "configs", podID+".json"))
	if err != nil {
		t.Fatalf("read pod config %s: %v", podID, err)
	}
	var cfg protocol.PodConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("unmarshal pod config %s: %v", podID, err)
	}
	return cfg
}

func readCatalog(t *testing.T, path string) protocol.Catalog {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read catalog: %v", err)
	}
	var cat protocol.Catalog
	if err := json.Unmarshal(raw, &cat); err != nil {
		t.Fatalf("unmarshal catalog: %v", err)
	}
	return cat
}

func TestRenderDynamicLayersAutoActivateFallback(t *testing.T) {
	s := makeComposableStack()
	if err := s.Validate(); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}

	outDir := t.TempDir()
	res, err := Render(s, Options{
		SpecDir:   outDir,
		OutDir:    outDir,
		PodFilter: []string{"none"},
		Layers:    []string{"pkg-crypto-py"},
		NoHarness: true,
	})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if strings.Join(res.RenderedPods, ",") != "py-tools" {
		t.Fatalf("expected only [py-tools] rendered, got %v", res.RenderedPods)
	}

	// Pod config should inherit layer-owned exports from rt-python312 and pkg-crypto-py.
	cfg := readPodConfig(t, outDir, "py-tools")
	if len(cfg.Exports) != 2 {
		t.Fatalf("expected 2 effective exports on py-tools, got %#v", cfg.Exports)
	}
	if cfg.Exports[0].Name != "python3" || cfg.Exports[1].Name != "crypto-tool" {
		t.Fatalf("unexpected effective exports: %#v", cfg.Exports)
	}

	// Catalog should list both tools under py-tools.
	cat := readCatalog(t, res.CatalogPath)
	if len(cat.Tools) != 2 {
		t.Fatalf("expected 2 tools in catalog, got %#v", cat.Tools)
	}
	for _, tool := range cat.Tools {
		if tool.Pod != "py-tools" {
			t.Fatalf("expected tool %q on pod py-tools, got %q", tool.Name, tool.Pod)
		}
	}

	// Generated compose should only contain pod-py-tools with both layer image mounts.
	rawCompose, err := os.ReadFile(res.ComposePath)
	if err != nil {
		t.Fatalf("read compose: %v", err)
	}
	var cf composeFile
	if err := yaml.Unmarshal(rawCompose, &cf); err != nil {
		t.Fatalf("unmarshal compose: %v", err)
	}
	if len(cf.Services) != 1 || cf.Services["pod-py-tools"].Image != "debian:bookworm-slim" {
		t.Fatalf("expected only pod-py-tools service, got services=%v", cf.Services)
	}
	composeText := string(rawCompose)
	if !strings.Contains(composeText, "example/rt-python312:1") || !strings.Contains(composeText, "example/pkg-crypto-py:1") {
		t.Fatalf("expected both layer images in compose:\n%s", composeText)
	}
}

func TestRenderDynamicLayersMergeDiamondIntoActivePod(t *testing.T) {
	s := makeComposableStack()
	outDir := t.TempDir()
	res, err := Render(s, Options{
		SpecDir:    outDir,
		OutDir:     outDir,
		PodFilter:  []string{"pwn"},
		Layers:     []string{"pkg-crypto-py,pkg-web-py"},
		WithBroker: true,
		NoHarness:  true,
	})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if strings.Join(res.RenderedPods, ",") != "pwn" {
		t.Fatalf("expected only [pwn] rendered, got %v", res.RenderedPods)
	}

	// Verify pod-level python3 overrides rt-python312's python3 and layer exports are merged.
	cfg := readPodConfig(t, outDir, "pwn")
	byName := make(map[string]protocol.ExportSpec, len(cfg.Exports))
	for _, e := range cfg.Exports {
		byName[e.Name] = e
	}
	if len(cfg.Exports) != 4 {
		t.Fatalf("expected 4 unique exports (python3, crypto-tool, sqlmap, gdb), got %#v", cfg.Exports)
	}
	if byName["python3"].Bin != "/usr/bin/python3" || byName["python3"].Summary != "Pwn Python override" {
		t.Fatalf("expected pwn pod export to override rt-python312 python3, got %#v", byName["python3"])
	}
	if byName["crypto-tool"].Bin != "/opt/pkgs/crypto-py/bin/crypto-tool" || byName["sqlmap"].Bin != "/opt/pkgs/web-py/bin/sqlmap" {
		t.Fatalf("missing layer-owned exports in pwn config: %#v", byName)
	}

	// Verify diamond dependency rt-python312 is mounted exactly ONCE in compose.
	rawCompose, err := os.ReadFile(res.ComposePath)
	if err != nil {
		t.Fatalf("read compose: %v", err)
	}
	if got := strings.Count(string(rawCompose), "example/rt-python312:1"); got != 1 {
		t.Fatalf("expected rt-python312 mounted once in compose, got %d", got)
	}

	// Verify broker.json includes the composed layers and effective exports for pwn.
	rawBroker, err := os.ReadFile(res.BrokerPath)
	if err != nil {
		t.Fatalf("read broker config: %v", err)
	}
	var bcfg protocol.BrokerConfig
	if err := json.Unmarshal(rawBroker, &bcfg); err != nil {
		t.Fatalf("unmarshal broker config: %v", err)
	}
	pwnBroker := bcfg.Pods["pwn"]
	if strings.Join(pwnBroker.Layers, ",") != "rt-python312,pkg-crypto-py,pkg-web-py" {
		t.Fatalf("unexpected broker pwn layers: %v", pwnBroker.Layers)
	}
	if len(pwnBroker.Exports) != 4 {
		t.Fatalf("expected 4 broker exports for pwn, got %#v", pwnBroker.Exports)
	}
}

func TestRenderDynamicLayersSplitByABI(t *testing.T) {
	s := makeComposableStack()
	outDir := t.TempDir()
	res, err := Render(s, Options{
		SpecDir:   outDir,
		OutDir:    outDir,
		PodFilter: []string{"none"},
		Layers:    []string{"pkg-crypto-py,pkg-jadx"},
		NoHarness: true,
	})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if strings.Join(res.RenderedPods, ",") != "jvm-tools,py-tools" {
		t.Fatalf("expected [jvm-tools,py-tools], got %v", res.RenderedPods)
	}

	cat := readCatalog(t, res.CatalogPath)
	toolPods := make(map[string]string, len(cat.Tools))
	for _, tool := range cat.Tools {
		toolPods[tool.Name] = tool.Pod
	}
	if toolPods["python3"] != "py-tools" || toolPods["crypto-tool"] != "py-tools" {
		t.Fatalf("expected python tools on py-tools, got %#v", toolPods)
	}
	if toolPods["javac"] != "jvm-tools" || toolPods["jadx"] != "jvm-tools" {
		t.Fatalf("expected jvm tools on jvm-tools, got %#v", toolPods)
	}
}

func TestRenderActivePodConflictValidation(t *testing.T) {
	s := makeComposableStack()
	// Give py-tools a direct python3 export so co-activating pwn + py-tools conflicts even without layers.
	pyPod := s.Pods["py-tools"]
	pyPod.Exports = []protocol.ExportSpec{{Name: "python3", Bin: "/opt/rt/py312/bin/python3"}}
	s.Pods["py-tools"] = pyPod

	// Validate() still passes because py-tools has autostart: false.
	if err := s.Validate(); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}

	// Co-activating pwn and py-tools must fail under conflict_policy: error.
	_, err := Render(s, Options{
		SpecDir:   t.TempDir(),
		OutDir:    t.TempDir(),
		PodFilter: []string{"pwn,py-tools"},
		NoHarness: true,
	})
	if err == nil || !strings.Contains(err.Error(), "export name conflict \"python3\"") {
		t.Fatalf("expected python3 conflict error, got: %v", err)
	}

	// Co-activating via explicit layer attachment that pulls in conflicting layer export also fails.
	s2 := makeComposableStack()
	_, err = Render(s2, Options{
		SpecDir:   t.TempDir(),
		OutDir:    t.TempDir(),
		PodFilter: []string{"pwn"},
		Layers:    []string{"py-tools:pkg-crypto-py"},
		NoHarness: true,
	})
	if err == nil || !strings.Contains(err.Error(), "export name conflict \"python3\"") {
		t.Fatalf("expected python3 conflict error from layer export, got: %v", err)
	}

	// Under conflict_policy: first, co-activating succeeds.
	s.Toolbus.ConflictPolicy = "first"
	if _, err := Render(s, Options{
		SpecDir:   t.TempDir(),
		OutDir:    t.TempDir(),
		PodFilter: []string{"pwn,py-tools"},
		NoHarness: true,
	}); err != nil {
		t.Fatalf("expected conflict_policy:first to succeed, got: %v", err)
	}
}

func TestBackwardsCompatibilityLegacyYAML(t *testing.T) {
	legacyYAML := `
version: 1
project: legacy-stack
layers:
  base:
    image: example/base:1
    mount_target: /opt/layers/base
    env:
      prepend:
        PATH: /opt/layers/base/bin
  child:
    image: example/child:1
    mount_target: /opt/layers/child
    requires: [base]
pods:
  alpha:
    image: alpine:3.21
    requires: [child]
    exports:
      - name: alpha-cmd
        bin: /opt/layers/child/bin/alpha
  beta:
    image: alpine:3.21
    autostart: false
    exports:
      - name: beta-cmd
        bin: /bin/true
`
	tmp := t.TempDir()
	specPath := filepath.Join(tmp, "tooldock.yaml")
	if err := os.WriteFile(specPath, []byte(legacyYAML), 0o644); err != nil {
		t.Fatalf("write legacy yaml: %v", err)
	}
	s, err := spec.Load(specPath)
	if err != nil {
		t.Fatalf("spec.Load failed: %v", err)
	}
	res, err := Render(s, Options{
		SpecDir:   tmp,
		OutDir:    filepath.Join(tmp, "out"),
		NoHarness: true,
	})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if strings.Join(res.RenderedPods, ",") != "alpha" {
		t.Fatalf("expected only autostart pod [alpha], got %v", res.RenderedPods)
	}
}

func TestBackwardsCompatibilityWithExamples(t *testing.T) {
	examples := []string{
		filepath.Join("..", "..", "examples", "poc", "tooldock.yaml"),
		filepath.Join("..", "..", "examples", "poc", "tooldock-multi.yaml"),
		filepath.Join("..", "..", "examples", "real-tools", "tooldock.yaml"),
	}
	for _, ex := range examples {
		t.Run(ex, func(t *testing.T) {
			if _, err := os.Stat(ex); os.IsNotExist(err) {
				t.Skipf("examples directory not present in build context: %s", ex)
			}
			s, err := spec.Load(ex)
			if err != nil {
				t.Fatalf("spec.Load(%s) failed: %v", ex, err)
			}
			outDir := t.TempDir()
			// Override workspace.host_path to temp dir so test does not touch repo tree.
			s.Workspace.HostPath = filepath.Join(outDir, "ws")
			if _, err := Render(s, Options{
				SpecDir:   filepath.Dir(ex),
				OutDir:    outDir,
				NoHarness: true,
			}); err != nil {
				t.Fatalf("Render(%s) failed: %v", ex, err)
			}
		})
	}
}

func TestRenderAutoSelectArchitectureAndCrossArchHarness(t *testing.T) {
	t.Setenv("DOCKER_DEFAULT_PLATFORM", "linux/amd64")

	s := &spec.Stack{
		Version: 1,
		Project: "arch-auto",
		Toolbus: spec.ToolbusSpec{
			HarnessArch: "auto",
		},
		Pods: map[string]spec.PodSpec{
			"native": {
				Image:    "alpine:3.21",
				Platform: "auto",
			},
			"arm": {
				Image:    "alpine:3.21",
				Platform: "linux/arm64",
			},
		},
		Harness: &spec.HarnessSpec{
			Image:    "alpine:3.21",
			Platform: "linux/arm64",
		},
	}
	s.ApplyDefaults()
	if err := s.Validate(); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}

	outDir := t.TempDir()
	res, err := Render(s, Options{
		SpecDir:    outDir,
		OutDir:     outDir,
		WithBroker: true,
	})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}

	rawCompose, err := os.ReadFile(res.ComposePath)
	if err != nil {
		t.Fatalf("read compose: %v", err)
	}
	var cf composeFile
	if err := yaml.Unmarshal(rawCompose, &cf); err != nil {
		t.Fatalf("unmarshal compose: %v", err)
	}

	// Native pod omits platform (runs on daemon linux/amd64) and gets linux-amd64 tool-agent.
	nativeSvc := cf.Services["pod-native"]
	if nativeSvc.Platform != "" {
		t.Fatalf("pod-native compose platform = %q, want empty", nativeSvc.Platform)
	}
	if len(nativeSvc.Entrypoint) == 0 || nativeSvc.Entrypoint[0] != "/opt/tooldock/arch/linux-amd64/tool-agent" {
		t.Fatalf("pod-native entrypoint = %v, want linux-amd64 tool-agent", nativeSvc.Entrypoint)
	}

	// Pinned arm pod keeps platform: linux/arm64 and gets linux-arm64 tool-agent.
	armSvc := cf.Services["pod-arm"]
	if armSvc.Platform != "linux/arm64" {
		t.Fatalf("pod-arm compose platform = %q, want linux/arm64", armSvc.Platform)
	}
	if len(armSvc.Entrypoint) == 0 || armSvc.Entrypoint[0] != "/opt/tooldock/arch/linux-arm64/tool-agent" {
		t.Fatalf("pod-arm entrypoint = %v, want linux-arm64 tool-agent", armSvc.Entrypoint)
	}

	// Broker entrypoint matches default pod/daemon arch (linux-amd64), while harness shims match harness (linux/arm64).
	brokerSvc := cf.Services["tooldock-broker"]
	if len(brokerSvc.Entrypoint) == 0 || brokerSvc.Entrypoint[0] != "/arch/linux-amd64/tool-broker" {
		t.Fatalf("tooldock-broker entrypoint = %v, want /arch/linux-amd64/tool-broker", brokerSvc.Entrypoint)
	}
	nativeCfg := readPodConfig(t, outDir, "native")
	if nativeCfg.Platform != "linux/amd64" || nativeCfg.HarnessArch != "linux/arm64" {
		t.Fatalf("native pod config platform=%q harness_arch=%q, want linux/amd64 and linux/arm64", nativeCfg.Platform, nativeCfg.HarnessArch)
	}
}
