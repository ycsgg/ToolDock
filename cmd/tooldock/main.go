package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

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
		err = cmdRender(args)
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
	if err := fs.Parse(args); err != nil {
		return err
	}
	s, err := spec.Load(*file)
	if err != nil {
		return err
	}

	podIDs := make([]string, 0, len(s.Pods))
	for id := range s.Pods {
		podIDs = append(podIDs, id)
	}
	sort.Strings(podIDs)

	for _, id := range podIDs {
		pod := s.Pods[id]
		layers, err := s.ResolvePodLayers(id)
		if err != nil {
			return err
		}
		arch := pod.Platform
		if arch == "" {
			arch = s.Toolbus.HarnessArch
		}
		fmt.Printf("pod %-12s [%s] image=%s\n", id, arch, pod.Image)
		if len(layers) == 0 {
			fmt.Printf("  layers: (none)\n")
		} else {
			names := make([]string, 0, len(layers))
			for _, l := range layers {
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
		if len(pod.Exports) > 0 {
			enames := make([]string, 0, len(pod.Exports))
			for _, e := range pod.Exports {
				enames = append(enames, e.Name)
			}
			fmt.Printf("  exports: %s\n", strings.Join(enames, ", "))
		}
	}
	return nil
}

func cmdRender(args []string) error {
	fs := flag.NewFlagSet("render", flag.ContinueOnError)
	file := fs.String("f", "tooldock.yaml", "path to tooldock.yaml")
	outDir := fs.String("o", ".tooldock", "output directory for generated compose & configs")
	pods := fs.String("pods", "", "comma-separated subset of pods to start statically (use 'none' for 0 static pods)")
	noHarness := fs.Bool("no-harness", false, "omit harness service even if defined in spec")
	withBroker := fs.Bool("with-broker", false, "enable tooldock-broker sidecar for self-service on-demand mounting")
	lazy := fs.Bool("lazy", false, "enable transparent cold-start via tooldock-broker (implies --with-broker)")
	idleTimeout := fs.Int("idle-timeout", 0, "auto-unmount dynamically mounted pods after N idle seconds (0 = disabled)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	s, err := spec.Load(*file)
	if err != nil {
		return err
	}

	var filter []string
	if strings.TrimSpace(*pods) != "" {
		filter = []string{*pods}
	}

	res, err := render.Render(s, render.Options{
		SpecDir:        filepath.Dir(*file),
		OutDir:         *outDir,
		PodFilter:      filter,
		NoHarness:      *noHarness,
		WithBroker:     *withBroker,
		Lazy:           *lazy,
		IdleTimeoutSec: *idleTimeout,
	})
	if err != nil {
		return err
	}

	fmt.Printf("Rendered %d static pod(s): %s\n", len(res.RenderedPods), strings.Join(res.RenderedPods, ", "))
	fmt.Printf("  compose : %s\n", res.ComposePath)
	fmt.Printf("  catalog : %s\n", res.CatalogPath)
	fmt.Printf("  profile : %s\n", res.ProfilePath)
	fmt.Printf("  attach  : %s\n", res.SnippetPath)
	if res.BrokerPath != "" {
		fmt.Printf("  broker  : %s\n", res.BrokerPath)
	}
	return nil
}

func printUsage() {
	fmt.Print(`tooldock - Composable Docker tool-layer DAG assembler (Docker 28+)

Usage:
  tooldock validate -f <tooldock.yaml>
  tooldock graph    -f <tooldock.yaml>
  tooldock render   -f <tooldock.yaml> [-o .tooldock] [--pods p1,p2|none] [--with-broker] [--lazy] [--idle-timeout N] [--no-harness]
`)
}
