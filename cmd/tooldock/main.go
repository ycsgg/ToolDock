package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/tooldock/tooldock/internal/mcp"
	"github.com/tooldock/tooldock/internal/protocol"
	"github.com/tooldock/tooldock/internal/render"
	"github.com/tooldock/tooldock/internal/spec"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}

	sub := os.Args[1]
	args := os.Args[2:]

	var err error
	switch sub {
	case "validate":
		err = cmdValidate(args)
	case "graph":
		err = cmdGraph(args)
	case "render":
		_, err = cmdRender(args)
	case "up":
		err = cmdUp(args)
	case "down":
		err = cmdDown(args)
	case "status":
		err = cmdStatus(args)
	case "logs":
		err = cmdLogs(args)
	case "mcp":
		err = cmdMCP(args)
	case "-h", "--help", "help":
		printUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "tooldock: unknown subcommand %q\n\n", sub)
		printUsage()
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "tooldock %s: %v\n", sub, err)
		os.Exit(1)
	}
}

func cmdValidate(args []string) error {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	file := fs.String("f", "tooldock.yaml", "path to tooldock.yaml")
	if err := fs.Parse(args); err != nil {
		return err
	}
	s, err := spec.Load(*file)
	if err != nil {
		return err
	}
	fmt.Printf("OK: %s (project=%s, layers=%d, pods=%d)\n", *file, s.Project, len(s.Layers), len(s.Pods))
	return nil
}

func cmdGraph(args []string) error {
	fs := flag.NewFlagSet("graph", flag.ContinueOnError)
	file := fs.String("f", "tooldock.yaml", "path to tooldock.yaml")
	pods := fs.String("pods", "", "optional comma-separated subset of pods to preview (use 'none' for 0 static pods)")
	layersFlag := fs.String("layers", "", "optional comma-separated layers to dynamically attach (<layer> or <pod>:<layer>)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	s, err := spec.Load(*file)
	if err != nil {
		return err
	}

	var podIDs []string
	var extraRequires map[string][]string
	if strings.TrimSpace(*pods) == "" && strings.TrimSpace(*layersFlag) == "" {
		podIDs = make([]string, 0, len(s.Pods))
		for id := range s.Pods {
			podIDs = append(podIDs, id)
		}
		sort.Strings(podIDs)
	} else {
		var filter []string
		if strings.TrimSpace(*pods) != "" {
			filter = []string{*pods}
		}
		globalLazy := s.Toolbus.Broker != nil && s.Toolbus.Broker.Lazy
		podIDs, err = render.SelectStaticPods(s, filter, globalLazy)
		if err != nil {
			return err
		}
		if strings.TrimSpace(*layersFlag) != "" {
			podIDs, extraRequires, err = s.PlanLayerAttachments(podIDs, []string{*layersFlag})
			if err != nil {
				return err
			}
		}
		if err := s.ValidateExportConflicts(podIDs, extraRequires); err != nil {
			return err
		}
		if len(podIDs) == 0 {
			fmt.Println("(no active pods)")
			return nil
		}
	}

	for _, id := range podIDs {
		pod := s.Pods[id]
		resolvedLayers, err := s.ResolvePodLayersWithExtra(id, extraRequires[id])
		if err != nil {
			return err
		}
		effectiveExports := s.EffectivePodExports(id, resolvedLayers)
		arch := s.EffectivePodPlatform(id)
		sharing := pod.Sharing
		if sharing == "" {
			sharing = "shared"
		}
		fmt.Printf("pod %-12s [%s, %s] image=%s\n", id, arch, sharing, pod.Image)
		if len(pod.AcceptsLayers) > 0 {
			fmt.Printf("  accepts_layers: %s (priority=%d)\n", strings.Join(pod.AcceptsLayers, ", "), pod.LayerHostPriority)
		}
		if len(resolvedLayers) == 0 {
			fmt.Printf("  layers: (none)\n")
		} else {
			names := make([]string, 0, len(resolvedLayers))
			for _, l := range resolvedLayers {
				names = append(names, fmt.Sprintf("%s@%s", l.ID, l.Spec.MountTarget))
			}
			fmt.Printf("  layers (topo): %s\n", strings.Join(names, " -> "))
		}
		if len(pod.Daemons) > 0 {
			dnames := make([]string, 0, len(pod.Daemons))
			for _, d := range pod.Daemons {
				dnames = append(dnames, d.Name)
			}
			fmt.Printf("  daemons: %s\n", strings.Join(dnames, ", "))
		}
		if len(effectiveExports) > 0 {
			enames := make([]string, 0, len(effectiveExports))
			for _, e := range effectiveExports {
				enames = append(enames, e.Name)
			}
			fmt.Printf("  exports: %s\n", strings.Join(enames, ", "))
		}
	}
	return nil
}

func cmdRender(args []string) (*render.Result, error) {
	fs := flag.NewFlagSet("render", flag.ContinueOnError)
	file := fs.String("f", "tooldock.yaml", "path to tooldock.yaml")
	outDir := fs.String("o", ".tooldock", "output directory for generated compose & configs")
	pods := fs.String("pods", "", "comma-separated subset of pods to start statically (use 'none' for 0 static pods)")
	layersFlag := fs.String("layers", "", "comma-separated layers to dynamically attach (<layer> or <pod>:<layer>)")
	noHarness := fs.Bool("no-harness", false, "omit harness service even if defined in spec")
	withBroker := fs.Bool("with-broker", false, "enable tooldock-broker sidecar for self-service on-demand mounting")
	lazy := fs.Bool("lazy", false, "opt-in transparent cold-start via tooldock-broker (disabled by default; implies --with-broker)")
	idleTimeout := fs.Int("idle-timeout", 0, "auto-unmount dynamically mounted pods after N idle seconds (0 = disabled)")
	scopeBroker := fs.Bool("scope-broker", false, "restrict broker whitelist strictly to selected pods (+ auto-activated layer hosts) and omit broker when 0 selected pods are lazy")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}

	s, err := spec.Load(*file)
	if err != nil {
		return nil, err
	}

	var filter []string
	if strings.TrimSpace(*pods) != "" {
		filter = []string{*pods}
	}
	var layerArgs []string
	if strings.TrimSpace(*layersFlag) != "" {
		layerArgs = []string{*layersFlag}
	}

	res, err := render.Render(s, render.Options{
		SpecDir:             filepath.Dir(*file),
		OutDir:              *outDir,
		PodFilter:           filter,
		Layers:              layerArgs,
		NoHarness:           *noHarness,
		WithBroker:          *withBroker,
		Lazy:                *lazy,
		IdleTimeoutSec:      *idleTimeout,
		BrokerScopeSelected: *scopeBroker,
	})
	if err != nil {
		return nil, err
	}

	fmt.Printf("Rendered %d static pod(s): %s\n", len(res.RenderedPods), strings.Join(res.RenderedPods, ", "))
	fmt.Printf("  compose : %s\n", res.ComposePath)
	fmt.Printf("  catalog : %s\n", res.CatalogPath)
	fmt.Printf("  profile : %s\n", res.ProfilePath)
	fmt.Printf("  attach  : %s\n", res.SnippetPath)
	if res.BrokerPath != "" {
		fmt.Printf("  broker  : %s\n", res.BrokerPath)
	}
	return res, nil
}

func cmdUp(args []string) error {
	res, err := cmdRender(args)
	if err != nil {
		return err
	}
	return runPassthrough("docker", "compose", "-f", res.ComposePath, "up", "-d")
}

func cmdDown(args []string) error {
	fs := flag.NewFlagSet("down", flag.ContinueOnError)
	outDir := fs.String("o", ".tooldock", "rendered output directory")
	volumes := fs.Bool("v", false, "also remove named volumes")
	if err := fs.Parse(args); err != nil {
		return err
	}
	composePath, err := requireCompose(*outDir)
	if err != nil {
		return err
	}

	// Clean up any broker-managed dynamic containers for this project before tearing down the compose stack.
	brokerCfgPath := filepath.Join(*outDir, "configs", "broker.json")
	if raw, err := os.ReadFile(brokerCfgPath); err == nil {
		var bcfg protocol.BrokerConfig
		if json.Unmarshal(raw, &bcfg) == nil && bcfg.Project != "" {
			out, err := exec.Command("docker", "ps", "-aq",
				"--filter", "label=tooldock.project="+bcfg.Project,
				"--filter", "label=tooldock.managed=true",
			).Output()
			if err == nil {
				for _, cid := range strings.Fields(string(out)) {
					_ = exec.Command("docker", "stop", "-t", "5", cid).Run()
					_ = exec.Command("docker", "rm", "-f", cid).Run()
				}
			}
		}
	}

	cmdArgs := []string{"compose", "-f", composePath, "down", "--remove-orphans"}
	if *volumes {
		cmdArgs = append(cmdArgs, "-v")
	}
	return runPassthrough("docker", cmdArgs...)
}

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	outDir := fs.String("o", ".tooldock", "rendered output directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	composePath, err := requireCompose(*outDir)
	if err != nil {
		return err
	}
	fmt.Println("== Compose Services ==")
	if err := runPassthrough("docker", "compose", "-f", composePath, "ps"); err != nil {
		return err
	}
	brokerCfgPath := filepath.Join(*outDir, "configs", "broker.json")
	if raw, err := os.ReadFile(brokerCfgPath); err == nil {
		var bcfg protocol.BrokerConfig
		if json.Unmarshal(raw, &bcfg) == nil && bcfg.Project != "" {
			fmt.Println("\n== Broker-Managed Dynamic Pods ==")
			_ = runPassthrough("docker", "ps", "-a",
				"--filter", "label=tooldock.project="+bcfg.Project,
				"--filter", "label=tooldock.managed=true",
				"--format", "table {{.Names}}\t{{.Label \"tooldock.pod\"}}\t{{.Status}}",
			)
		}
	}
	return nil
}

func cmdLogs(args []string) error {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	outDir := fs.String("o", ".tooldock", "rendered output directory")
	follow := fs.Bool("f", false, "follow log output")
	tail := fs.Int("tail", 100, "number of lines to show from the end")
	if err := fs.Parse(args); err != nil {
		return err
	}
	composePath, err := requireCompose(*outDir)
	if err != nil {
		return err
	}
	cmdArgs := []string{"compose", "-f", composePath, "logs", "--tail", strconv.Itoa(*tail)}
	if *follow {
		cmdArgs = append(cmdArgs, "-f")
	}
	cmdArgs = append(cmdArgs, fs.Args()...)
	return runPassthrough("docker", cmdArgs...)
}

func cmdMCP(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Print(`tooldock mcp - Standalone MCP JSON-RPC 2.0 server over ToolBus

Usage:
  tooldock mcp serve [--socket /run/toolbus] [--catalog /opt/tool-shims/catalog.json] [--prefix td_] [--http 127.0.0.1:8787/mcp]
`)
		return nil
	}
	if args[0] != "serve" {
		return fmt.Errorf("unknown mcp subcommand %q (expected 'serve')", args[0])
	}
	return mcp.RunServeCLI("tooldock mcp serve", args[1:], os.Stdin, os.Stdout, os.Stderr)
}

func requireCompose(outDir string) (string, error) {
	p := filepath.Join(outDir, "docker-compose.generated.yml")
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("missing %s (run 'tooldock render' or 'tooldock up' first)", p)
	}
	return p, nil
}

func runPassthrough(bin string, args ...string) error {
	cmd := exec.Command(bin, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func printUsage() {
	fmt.Print(`tooldock - Composable Docker tool-layer DAG assembler (Docker 28+)

Usage:
  tooldock validate -f <tooldock.yaml>
  tooldock graph    -f <tooldock.yaml> [--pods p1,p2|none] [--layers l1,pod:l2]
  tooldock render   -f <tooldock.yaml> [-o .tooldock] [--pods p1,p2|none] [--layers l1,pod:l2] [--with-broker] [--lazy] [--idle-timeout N] [--no-harness]
  tooldock up       -f <tooldock.yaml> [-o .tooldock] [--pods p1,p2|none] [--layers l1,pod:l2] [--with-broker] [--lazy] [--idle-timeout N] [--no-harness]
  tooldock down     [-o .tooldock] [-v]
  tooldock status   [-o .tooldock]
  tooldock logs     [-o .tooldock] [-f] [--tail 100] [service...]
  tooldock mcp      serve [--socket /run/toolbus] [--catalog <catalog.json>] [--http 127.0.0.1:8787/mcp]
`)
}
