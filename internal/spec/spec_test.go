package spec

import (
	"runtime"
	"strings"
	"testing"

	"github.com/tooldock/tooldock/internal/protocol"
	"github.com/tooldock/tooldock/internal/toolbus"
)

func TestDiamondDAGResolutionAndEnvMerge(t *testing.T) {
	s := &Stack{
		Version: 1,
		Layers: map[string]LayerSpec{
			"base": {
				Image:       "example/base:1",
				MountTarget: "/opt/layers/base",
				Env: protocol.EnvOps{
					Set:     map[string]string{"SHARED": "base", "BASE_ONLY": "1"},
					Prepend: map[string]string{"PATH": "/opt/layers/base/bin"},
				},
			},
			"alpha": {
				Image:       "example/alpha:1",
				MountTarget: "/opt/layers/alpha",
				Requires:    []string{"base"},
				Env: protocol.EnvOps{
					Set:     map[string]string{"SHARED": "alpha"},
					Prepend: map[string]string{"PATH": "/opt/layers/alpha/bin"},
				},
			},
			"beta": {
				Image:       "example/beta:1",
				MountTarget: "/opt/layers/beta",
				Requires:    []string{"base"},
				Env: protocol.EnvOps{
					Prepend: map[string]string{"PATH": "/opt/layers/beta/bin"},
				},
			},
		},
		Pods: map[string]PodSpec{
			"combo": {
				Image:    "alpine:3.21",
				Requires: []string{"alpha", "beta"},
				Env: protocol.EnvOps{
					Set: map[string]string{"POD_TAG": "combo"},
				},
			},
		},
	}
	s.ApplyDefaults()
	if err := s.Validate(); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}

	resolved, err := s.ResolvePodLayers("combo")
	if err != nil {
		t.Fatalf("ResolvePodLayers failed: %v", err)
	}
	if len(resolved) != 3 {
		t.Fatalf("expected 3 unique layers, got %d", len(resolved))
	}
	if resolved[0].ID != "base" {
		t.Fatalf("expected base first in topological order, got %q", resolved[0].ID)
	}

	steps := []protocol.EnvOps{}
	for _, r := range resolved {
		steps = append(steps, r.Spec.Env)
	}
	steps = append(steps, s.Pods["combo"].Env)

	merged := toolbus.ApplyEnvSteps(map[string]string{"PATH": "/usr/bin:/bin"}, steps)
	if merged["SHARED"] != "alpha" || merged["BASE_ONLY"] != "1" || merged["POD_TAG"] != "combo" {
		t.Fatalf("unexpected merged env: %#v", merged)
	}
	if !strings.HasSuffix(merged["PATH"], ":/opt/layers/base/bin:/usr/bin:/bin") {
		t.Fatalf("expected base layer prepended before /usr/bin and after alpha/beta, got PATH=%q", merged["PATH"])
	}
}

func TestCycleDetection(t *testing.T) {
	s := &Stack{
		Version: 1,
		Layers: map[string]LayerSpec{
			"a": {Image: "img:a", MountTarget: "/opt/a", Requires: []string{"b"}},
			"b": {Image: "img:b", MountTarget: "/opt/b", Requires: []string{"a"}},
		},
		Pods: map[string]PodSpec{
			"p": {Image: "alpine:3.21", Requires: []string{"a"}},
		},
	}
	s.ApplyDefaults()
	err := s.Validate()
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("expected cycle error, got: %v", err)
	}
}

func TestExportConflictDetection(t *testing.T) {
	s := &Stack{
		Version: 1,
		Pods: map[string]PodSpec{
			"p1": {Image: "alpine:3.21", Exports: []protocol.ExportSpec{{Name: "dup", Bin: "/bin/true"}}},
			"p2": {Image: "alpine:3.21", Exports: []protocol.ExportSpec{{Name: "dup", Bin: "/bin/true"}}},
		},
	}
	s.ApplyDefaults()
	err := s.Validate()
	if err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("expected export conflict error, got: %v", err)
	}
}

func boolPtr(v bool) *bool { return &v }

func TestLayerExportsValidationInheritanceAndPodOverride(t *testing.T) {
	s := &Stack{
		Version: 1,
		Layers: map[string]LayerSpec{
			"rt-py": {
				Image:       "example/rt-py:1",
				MountTarget: "/opt/rt/py",
				Exports: []protocol.ExportSpec{
					{Name: "python3", Bin: "/opt/rt/py/bin/python3", Summary: "base python"},
					{Name: "pip", Bin: "/opt/rt/py/bin/pip", Summary: "base pip"},
				},
			},
			"pkg-web": {
				Image:       "example/pkg-web:1",
				MountTarget: "/opt/pkgs/web",
				Requires:    []string{"rt-py"},
				Exports: []protocol.ExportSpec{
					{Name: "sqlmap", Bin: "/opt/pkgs/web/bin/sqlmap", Summary: "sqlmap"},
					{Name: "pip", Bin: "/opt/pkgs/web/bin/pip-wrapper", Summary: "child pip override"},
				},
			},
		},
		Pods: map[string]PodSpec{
			"worker": {
				Image:    "debian:bookworm-slim",
				Requires: []string{"pkg-web"},
				Exports: []protocol.ExportSpec{
					{Name: "python3", Bin: "/usr/bin/python3", Summary: "pod python override"},
					{Name: "helper", Bin: "/usr/bin/helper", Summary: "pod helper"},
				},
			},
		},
	}
	s.ApplyDefaults()
	if err := s.Validate(); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}

	resolved, err := s.ResolvePodLayers("worker")
	if err != nil {
		t.Fatalf("ResolvePodLayers failed: %v", err)
	}
	eff := s.EffectivePodExports("worker", resolved)
	if len(eff) != 4 {
		t.Fatalf("expected 4 unique exports, got %d: %#v", len(eff), eff)
	}
	// Order preserved from first-seen: python3, pip, sqlmap, helper
	if eff[0].Name != "python3" || eff[0].Bin != "/usr/bin/python3" || eff[0].Summary != "pod python override" {
		t.Fatalf("expected pod override for python3, got %#v", eff[0])
	}
	if eff[1].Name != "pip" || eff[1].Bin != "/opt/pkgs/web/bin/pip-wrapper" {
		t.Fatalf("expected child layer override for pip, got %#v", eff[1])
	}
	if eff[2].Name != "sqlmap" || eff[2].Bin != "/opt/pkgs/web/bin/sqlmap" {
		t.Fatalf("expected layer export sqlmap, got %#v", eff[2])
	}
	if eff[3].Name != "helper" || eff[3].Bin != "/usr/bin/helper" {
		t.Fatalf("expected pod export helper, got %#v", eff[3])
	}

	// Verify invalid layer exports are rejected.
	badCases := []struct {
		name string
		exp  protocol.ExportSpec
		want string
	}{
		{"empty-name", protocol.ExportSpec{Name: "", Bin: "/bin/x"}, "export name is required"},
		{"slash-name", protocol.ExportSpec{Name: "a/b", Bin: "/bin/x"}, "cannot contain '/'"},
		{"reserved-toolrun", protocol.ExportSpec{Name: "toolrun", Bin: "/bin/x"}, "reserved"},
		{"reserved-broker", protocol.ExportSpec{Name: "tooldock-mount", Bin: "/bin/x"}, "reserved"},
		{"empty-bin", protocol.ExportSpec{Name: "mytool", Bin: ""}, "bin is required"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			bad := &Stack{
				Version: 1,
				Layers: map[string]LayerSpec{
					"l1": {Image: "img:1", MountTarget: "/opt/l1", Exports: []protocol.ExportSpec{tc.exp}},
				},
				Pods: map[string]PodSpec{
					"p1": {Image: "alpine:3.21"},
				},
			}
			bad.ApplyDefaults()
			err := bad.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func makeMultiABIStack() *Stack {
	s := &Stack{
		Version: 1,
		Layers: map[string]LayerSpec{
			"rt-python312": {
				Image:       "example/rt-python312:1",
				MountTarget: "/opt/rt/py312",
				Exports: []protocol.ExportSpec{
					{Name: "python3", Bin: "/opt/rt/py312/bin/python3", Summary: "Python 3.12"},
				},
			},
			"pkg-crypto-py": {
				Image:       "example/pkg-crypto-py:1",
				MountTarget: "/opt/pkgs/crypto-py",
				Requires:    []string{"rt-python312"},
				Exports: []protocol.ExportSpec{
					{Name: "crypto-check", Bin: "/opt/pkgs/crypto-py/bin/crypto-check"},
				},
			},
			"pkg-web-py": {
				Image:       "example/pkg-web-py:1",
				MountTarget: "/opt/pkgs/web-py",
				Requires:    []string{"rt-python312"},
				Exports: []protocol.ExportSpec{
					{Name: "sqlmap", Bin: "/opt/pkgs/web-py/bin/sqlmap"},
				},
			},
			"rt-jdk21": {
				Image:       "example/rt-jdk21:1",
				MountTarget: "/opt/rt/jdk21",
				Exports: []protocol.ExportSpec{
					{Name: "javac", Bin: "/opt/rt/jdk21/bin/javac"},
				},
			},
			"pkg-jadx": {
				Image:       "example/pkg-jadx:1",
				MountTarget: "/opt/pkgs/jadx",
				Requires:    []string{"rt-jdk21"},
				Exports: []protocol.ExportSpec{
					{Name: "jadx", Bin: "/opt/pkgs/jadx/bin/jadx"},
				},
			},
			"pkg-static-bin": {
				Image:       "example/pkg-static-bin:1",
				MountTarget: "/opt/pkgs/static",
				Exports: []protocol.ExportSpec{
					{Name: "static-tool", Bin: "/opt/pkgs/static/bin/static-tool"},
				},
			},
			"pkg-orphan": {
				Image:       "example/pkg-orphan:1",
				MountTarget: "/opt/pkgs/orphan",
			},
		},
		Pods: map[string]PodSpec{
			"py-tools": {
				Image:             "debian:bookworm-slim",
				Autostart:         boolPtr(false),
				AcceptsLayers:     []string{"rt-python312"},
				LayerHostPriority: 10,
				Exports: []protocol.ExportSpec{
					{Name: "python3", Bin: "/opt/rt/py312/bin/python3", Summary: "py-tools python"},
				},
			},
			"pwn": {
				Image:             "example/pod-pwn:1",
				CapAdd:            []string{"SYS_PTRACE"},
				AcceptsLayers:     []string{"rt-python312"},
				LayerHostPriority: 50,
				Exports: []protocol.ExportSpec{
					{Name: "gdb", Bin: "/usr/bin/gdb"},
					{Name: "python3", Bin: "/usr/bin/python3", Summary: "pwn python"},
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
					{Name: "r2", Bin: "/usr/bin/r2"},
				},
			},
			"bare": {
				Image:     "alpine:3.21",
				Autostart: boolPtr(false),
			},
		},
	}
	s.ApplyDefaults()
	return s
}

func TestAcceptsLayersValidation(t *testing.T) {
	s := makeMultiABIStack()
	if err := s.Validate(); err != nil {
		t.Fatalf("expected valid stack (autostart:false pods exempt from default conflict check), got: %v", err)
	}

	s.Pods["bad"] = PodSpec{
		Image:         "alpine:3.21",
		AcceptsLayers: []string{"nonexistent-layer"},
	}
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "accepts_layers references unknown layer") {
		t.Fatalf("expected unknown accepts_layers error, got: %v", err)
	}
}

func TestPlanLayerAttachmentsScenarios(t *testing.T) {
	s := makeMultiABIStack()
	if err := s.Validate(); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}

	t.Run("auto-activate lowest priority fallback when none active", func(t *testing.T) {
		pods, extra, err := s.PlanLayerAttachments(nil, []string{"pkg-crypto-py"})
		if err != nil {
			t.Fatalf("PlanLayerAttachments failed: %v", err)
		}
		if strings.Join(pods, ",") != "py-tools" {
			t.Fatalf("expected [py-tools], got %v", pods)
		}
		if strings.Join(extra["py-tools"], ",") != "pkg-crypto-py" {
			t.Fatalf("unexpected extraRequires: %#v", extra)
		}
	})

	t.Run("merge into already active pod without starting fallback", func(t *testing.T) {
		pods, extra, err := s.PlanLayerAttachments([]string{"pwn"}, []string{"pkg-crypto-py,pkg-web-py"})
		if err != nil {
			t.Fatalf("PlanLayerAttachments failed: %v", err)
		}
		if strings.Join(pods, ",") != "pwn" {
			t.Fatalf("expected [pwn] only, got %v", pods)
		}
		if strings.Join(extra["pwn"], ",") != "pkg-crypto-py,pkg-web-py" {
			t.Fatalf("unexpected extraRequires: %#v", extra)
		}
		resolved, err := s.ResolvePodLayersWithExtra("pwn", extra["pwn"])
		if err != nil {
			t.Fatalf("ResolvePodLayersWithExtra failed: %v", err)
		}
		if len(resolved) != 3 || resolved[0].ID != "rt-python312" {
			t.Fatalf("expected diamond deduplicated 3 layers with rt-python312 first, got %#v", resolved)
		}
	})

	t.Run("highest priority wins among multiple active pods", func(t *testing.T) {
		pods, extra, err := s.PlanLayerAttachments([]string{"pwn", "py-tools"}, []string{"pkg-crypto-py"})
		if err != nil {
			t.Fatalf("PlanLayerAttachments failed: %v", err)
		}
		if strings.Join(pods, ",") != "pwn,py-tools" {
			t.Fatalf("expected [pwn,py-tools], got %v", pods)
		}
		if strings.Join(extra["pwn"], ",") != "pkg-crypto-py" || len(extra["py-tools"]) != 0 {
			t.Fatalf("expected placement on higher-priority active pod pwn, got %#v", extra)
		}
	})

	t.Run("split cleanly by ABI across glibc and musl fallback pods", func(t *testing.T) {
		pods, extra, err := s.PlanLayerAttachments(nil, []string{"pkg-crypto-py,pkg-jadx,pkg-web-py"})
		if err != nil {
			t.Fatalf("PlanLayerAttachments failed: %v", err)
		}
		if strings.Join(pods, ",") != "jvm-tools,py-tools" {
			t.Fatalf("expected [jvm-tools,py-tools], got %v", pods)
		}
		if strings.Join(extra["py-tools"], ",") != "pkg-crypto-py,pkg-web-py" {
			t.Fatalf("unexpected py-tools extras: %#v", extra["py-tools"])
		}
		if strings.Join(extra["jvm-tools"], ",") != "pkg-jadx" {
			t.Fatalf("unexpected jvm-tools extras: %#v", extra["jvm-tools"])
		}
	})

	t.Run("explicit pod:layer binding and mixed implicit reuse", func(t *testing.T) {
		// Explicit pwn:pkg-web-py activates pwn first so implicit pkg-crypto-py also lands on pwn!
		pods, extra, err := s.PlanLayerAttachments(nil, []string{"pkg-crypto-py,pwn:pkg-web-py"})
		if err != nil {
			t.Fatalf("PlanLayerAttachments failed: %v", err)
		}
		if strings.Join(pods, ",") != "pwn" {
			t.Fatalf("expected [pwn], got %v", pods)
		}
		if strings.Join(extra["pwn"], ",") != "pkg-web-py,pkg-crypto-py" {
			t.Fatalf("unexpected pwn extras: %#v", extra["pwn"])
		}
	})

	t.Run("explicit binding to pod without accepts_layers allowed as override", func(t *testing.T) {
		pods, extra, err := s.PlanLayerAttachments(nil, []string{"bare:pkg-static-bin"})
		if err != nil {
			t.Fatalf("expected explicit override on pod without accepts_layers to succeed, got: %v", err)
		}
		if strings.Join(pods, ",") != "bare" || strings.Join(extra["bare"], ",") != "pkg-static-bin" {
			t.Fatalf("unexpected result: pods=%v extra=%#v", pods, extra)
		}
	})

	t.Run("explicit binding rejects ABI mismatch when pod declares accepts_layers", func(t *testing.T) {
		_, _, err := s.PlanLayerAttachments(nil, []string{"re:pkg-crypto-py"})
		if err == nil || !strings.Contains(err.Error(), "not compatible") {
			t.Fatalf("expected compatibility error, got: %v", err)
		}
	})

	t.Run("no compatible host pod error", func(t *testing.T) {
		_, _, err := s.PlanLayerAttachments(nil, []string{"pkg-orphan"})
		if err == nil || !strings.Contains(err.Error(), "no compatible host pod") {
			t.Fatalf("expected no compatible host pod error, got: %v", err)
		}
	})

	t.Run("wildcard accepts_layers hosts standalone layer", func(t *testing.T) {
		sWild := makeMultiABIStack()
		sWild.Pods["utils"] = PodSpec{
			Image:             "alpine:3.21",
			Autostart:         boolPtr(false),
			AcceptsLayers:     []string{"*"},
			LayerHostPriority: 5,
		}
		pods, extra, err := sWild.PlanLayerAttachments(nil, []string{"pkg-static-bin"})
		if err != nil {
			t.Fatalf("expected wildcard pod to host pkg-static-bin, got: %v", err)
		}
		if strings.Join(pods, ",") != "utils" || strings.Join(extra["utils"], ",") != "pkg-static-bin" {
			t.Fatalf("unexpected wildcard placement: pods=%v extra=%#v", pods, extra)
		}
	})

	t.Run("ambiguous active tie error", func(t *testing.T) {
		sTie := makeMultiABIStack()
		p := sTie.Pods["py-tools"]
		p.LayerHostPriority = 50 // tie with pwn
		sTie.Pods["py-tools"] = p

		_, _, err := sTie.PlanLayerAttachments([]string{"pwn", "py-tools"}, []string{"pkg-crypto-py"})
		if err == nil || !strings.Contains(err.Error(), "tie") {
			t.Fatalf("expected tie error for active pods, got: %v", err)
		}
	})

	t.Run("ambiguous fallback tie error", func(t *testing.T) {
		sTie := makeMultiABIStack()
		p := sTie.Pods["pwn"]
		p.LayerHostPriority = 10 // tie with py-tools
		sTie.Pods["pwn"] = p

		_, _, err := sTie.PlanLayerAttachments(nil, []string{"pkg-crypto-py"})
		if err == nil || !strings.Contains(err.Error(), "tie") {
			t.Fatalf("expected tie error for fallback pods, got: %v", err)
		}
	})

	t.Run("mount_target conflict detected on dynamic attachment", func(t *testing.T) {
		sCol := makeMultiABIStack()
		sCol.Layers["pkg-collide"] = LayerSpec{
			Image:       "example/collide:1",
			MountTarget: "/opt/pkgs/crypto-py", // same mount_target as pkg-crypto-py
			Requires:    []string{"rt-python312"},
		}
		_, _, err := sCol.PlanLayerAttachments([]string{"pwn"}, []string{"pkg-crypto-py,pkg-collide"})
		if err == nil || !strings.Contains(err.Error(), "mount_target conflict") {
			t.Fatalf("expected mount_target conflict error, got: %v", err)
		}
	})

	t.Run("multi-root diamond layer requires pod to cover all transitive roots", func(t *testing.T) {
		sMulti := makeMultiABIStack()
		sMulti.Layers["pkg-hybrid"] = LayerSpec{
			Image:       "example/hybrid:1",
			MountTarget: "/opt/pkgs/hybrid",
			Requires:    []string{"pkg-crypto-py", "pkg-jadx"},
		}
		// Neither py-tools (only rt-python312) nor jvm-tools (only rt-jdk21) covers both roots.
		if _, _, err := sMulti.PlanLayerAttachments(nil, []string{"pkg-hybrid"}); err == nil || !strings.Contains(err.Error(), "no compatible host pod") {
			t.Fatalf("expected no compatible host pod for multi-root layer, got: %v", err)
		}
		// Adding a pod covering both roots succeeds.
		sMulti.Pods["hybrid-host"] = PodSpec{
			Image:             "debian:bookworm-slim",
			Autostart:         boolPtr(false),
			AcceptsLayers:     []string{"rt-python312", "rt-jdk21"},
			LayerHostPriority: 10,
		}
		pods, extra, err := sMulti.PlanLayerAttachments(nil, []string{"pkg-hybrid"})
		if err != nil {
			t.Fatalf("expected hybrid-host to accept multi-root layer, got: %v", err)
		}
		if strings.Join(pods, ",") != "hybrid-host" || strings.Join(extra["hybrid-host"], ",") != "pkg-hybrid" {
			t.Fatalf("unexpected placement: pods=%v extra=%#v", pods, extra)
		}
	})
}

func TestActivePodExportConflictValidation(t *testing.T) {
	s := makeMultiABIStack()
	// Validate() must succeed because py-tools has autostart:false (even though both pwn and py-tools export python3).
	if err := s.Validate(); err != nil {
		t.Fatalf("Validate should allow autostart:false alternative pod with overlapping export, got: %v", err)
	}

	// Activating pwn alone is valid.
	if err := s.ValidateExportConflicts([]string{"pwn"}, nil); err != nil {
		t.Fatalf("expected pwn alone to pass conflict validation, got: %v", err)
	}
	// Activating py-tools alone is valid.
	if err := s.ValidateExportConflicts([]string{"py-tools"}, nil); err != nil {
		t.Fatalf("expected py-tools alone to pass conflict validation, got: %v", err)
	}
	// Co-activating pwn and py-tools must fail under conflict_policy: error.
	if err := s.ValidateExportConflicts([]string{"pwn", "py-tools"}, nil); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("expected conflict error when co-activating pwn and py-tools, got: %v", err)
	}

	// Under conflict_policy: first, co-activating pwn and py-tools succeeds.
	s.Toolbus.ConflictPolicy = "first"
	if err := s.ValidateExportConflicts([]string{"pwn", "py-tools"}, nil); err != nil {
		t.Fatalf("expected conflict_policy:first to allow overlapping exports, got: %v", err)
	}
}

func TestPlatformNormalizationAndAutoDetection(t *testing.T) {
	cases := map[string]string{
		"":               "",
		"auto":           "",
		"AUTO":           "",
		"arm64":          "linux/arm64",
		"aarch64":        "linux/arm64",
		"linux/arm64/v8": "linux/arm64",
		"linux/aarch64":  "linux/arm64",
		"amd64":          "linux/amd64",
		"x86_64":         "linux/amd64",
		"linux/x86_64":   "linux/amd64",
		"linux/amd64":    "linux/amd64",
	}
	for in, want := range cases {
		if got := toolbus.NormalizePlatform(in); got != want {
			t.Fatalf("NormalizePlatform(%q) = %q, want %q", in, got, want)
		}
	}
	if got := toolbus.ArchSlug("linux/arm64/v8"); got != "linux-arm64" {
		t.Fatalf("ArchSlug(linux/arm64/v8) = %q, want linux-arm64", got)
	}
	if got := toolbus.ArchSlug("linux/x86_64"); got != "linux-amd64" {
		t.Fatalf("ArchSlug(linux/x86_64) = %q, want linux-amd64", got)
	}

	origProbe := probeDockerPlatform
	t.Cleanup(func() { probeDockerPlatform = origProbe })

	t.Run("docker daemon probe selects amd64 when env unset", func(t *testing.T) {
		t.Setenv("DOCKER_DEFAULT_PLATFORM", "")
		probeDockerPlatform = func() string { return "linux/amd64" }
		s := &Stack{
			Version: 1,
			Toolbus: ToolbusSpec{HarnessArch: "auto"},
			Pods: map[string]PodSpec{
				"native": {Image: "alpine:3.21", Platform: "auto"},
				"pinned": {Image: "alpine:3.21", Platform: "linux/arm64/v8"},
			},
			Harness: &HarnessSpec{Image: "alpine:3.21", Platform: "auto"},
		}
		s.ApplyDefaults()
		if s.Toolbus.HarnessArch != "linux/amd64" {
			t.Fatalf("HarnessArch = %q, want linux/amd64", s.Toolbus.HarnessArch)
		}
		if s.Harness.Platform != "" {
			t.Fatalf("Harness.Platform = %q, want empty after auto", s.Harness.Platform)
		}
		if s.Pods["native"].Platform != "" {
			t.Fatalf("native pod Platform = %q, want empty after auto", s.Pods["native"].Platform)
		}
		if got := s.EffectivePodPlatform("native"); got != "linux/amd64" {
			t.Fatalf("EffectivePodPlatform(native) = %q, want linux/amd64", got)
		}
		if got := s.EffectivePodPlatform("pinned"); got != "linux/arm64" {
			t.Fatalf("EffectivePodPlatform(pinned) = %q, want linux/arm64", got)
		}
	})

	t.Run("DOCKER_DEFAULT_PLATFORM overrides daemon probe", func(t *testing.T) {
		t.Setenv("DOCKER_DEFAULT_PLATFORM", "linux/x86_64")
		probeDockerPlatform = func() string { return "linux/arm64" }
		if got := DetectTargetPlatform(); got != "linux/amd64" {
			t.Fatalf("DetectTargetPlatform() = %q, want linux/amd64", got)
		}
	})

	t.Run("fallback to runtime.GOARCH when daemon probe unavailable", func(t *testing.T) {
		t.Setenv("DOCKER_DEFAULT_PLATFORM", "")
		probeDockerPlatform = func() string { return "" }
		want := toolbus.NormalizePlatform("linux/" + runtime.GOARCH)
		if got := DetectTargetPlatform(); got != want {
			t.Fatalf("DetectTargetPlatform() = %q, want %q", got, want)
		}
	})

	t.Run("cross-arch harness keeps unpinned pods on native daemon arch", func(t *testing.T) {
		t.Setenv("DOCKER_DEFAULT_PLATFORM", "")
		probeDockerPlatform = func() string { return "linux/arm64" }
		s := &Stack{
			Version: 1,
			Pods: map[string]PodSpec{
				"native": {Image: "alpine:3.21"},
			},
			Harness: &HarnessSpec{Image: "alpine:3.21", Platform: "linux/amd64"},
		}
		s.ApplyDefaults()
		if s.Toolbus.HarnessArch != "linux/amd64" {
			t.Fatalf("HarnessArch = %q, want linux/amd64", s.Toolbus.HarnessArch)
		}
		if got := s.EffectivePodPlatform("native"); got != "linux/arm64" {
			t.Fatalf("EffectivePodPlatform(native) = %q, want linux/arm64", got)
		}
	})

	t.Run("explicit toolbus.harness_arch guides default pod arch for cross-render", func(t *testing.T) {
		t.Setenv("DOCKER_DEFAULT_PLATFORM", "")
		probeDockerPlatform = func() string { return "linux/arm64" }
		s := &Stack{
			Version: 1,
			Toolbus: ToolbusSpec{HarnessArch: "linux/amd64"},
			Pods: map[string]PodSpec{
				"worker": {Image: "alpine:3.21"},
			},
		}
		s.ApplyDefaults()
		if got := s.EffectivePodPlatform("worker"); got != "linux/amd64" {
			t.Fatalf("EffectivePodPlatform(worker) = %q, want linux/amd64", got)
		}
	})
}
