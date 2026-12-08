package spec

import (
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
