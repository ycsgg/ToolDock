package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"

	"github.com/tooldock/tooldock/internal/dockerapi"
	"github.com/tooldock/tooldock/internal/protocol"
	"github.com/tooldock/tooldock/internal/toolbus"
)

const brokerPodID = "broker"

var brokerExports = []protocol.CatalogExport{
	{
		Name:    "tooldock-available",
		Pod:     brokerPodID,
		Summary: "List whitelisted ToolDock pods/tools available to mount (--json for machine-readable output)",
	},
	{
		Name:    "tooldock-mount",
		Pod:     brokerPodID,
		Summary: "Dynamically start and mount one or more whitelisted ToolDock pods: tooldock-mount <pod> [pod2...]",
	},
	{
		Name:    "tooldock-unmount",
		Pod:     brokerPodID,
		Summary: "Stop and unmount one or more broker-managed ToolDock pods: tooldock-unmount <pod> [pod2...]",
	},
}

type broker struct {
	cfg        protocol.BrokerConfig
	docker     *dockerapi.Client
	socketPath string
	regPath    string
	lazyPath   string
	lockPath   string

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	opMu   sync.Mutex
	leases map[string]map[string]bool // shared podID -> set of clientIDs
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	cfgPath := flag.String("config", "/etc/tooldock/broker.json", "path to broker config json")
	flag.Parse()

	raw, err := os.ReadFile(*cfgPath)
	if err != nil {
		log.Fatalf("tool-broker: read config %s: %v", *cfgPath, err)
	}
	var cfg protocol.BrokerConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		log.Fatalf("tool-broker: parse config %s: %v", *cfgPath, err)
	}
	applyDefaults(&cfg)

	b := newBroker(cfg)
	if err := b.run(); err != nil {
		log.Fatalf("tool-broker: %v", err)
	}
}

func applyDefaults(cfg *protocol.BrokerConfig) {
	if cfg.SocketDir == "" {
		cfg.SocketDir = "/run/toolbus"
	}
	if cfg.ShimDir == "" {
		cfg.ShimDir = "/opt/tool-shims/bin"
	}
	if cfg.ToolbusRoot == "" {
		cfg.ToolbusRoot = "/opt/tooldock"
	}
	if cfg.ConflictPolicy == "" {
		cfg.ConflictPolicy = "error"
	}
	if cfg.MaxHops <= 0 {
		cfg.MaxHops = 8
	}
	if cfg.DockerSocket == "" {
		cfg.DockerSocket = "/var/run/docker.sock"
	}
	if cfg.MountTimeoutSec <= 0 {
		cfg.MountTimeoutSec = 30
	}
	if cfg.HarnessArch == "" {
		cfg.HarnessArch = runtime.GOOS + "/" + runtime.GOARCH
	}
}

func newBroker(cfg protocol.BrokerConfig) *broker {
	ctx, cancel := context.WithCancel(context.Background())
	return &broker{
		cfg:        cfg,
		docker:     dockerapi.NewClient(cfg.DockerSocket),
		socketPath: filepath.Join(cfg.SocketDir, brokerPodID+".sock"),
		regPath:    filepath.Join(cfg.SocketDir, "registry", brokerPodID+".json"),
		lazyPath:   filepath.Join(cfg.SocketDir, "lazy.json"),
		lockPath:   filepath.Join(cfg.SocketDir, ".lock"),
		ctx:        ctx,
		cancel:     cancel,
		leases:     make(map[string]map[string]bool),
	}
}

func (b *broker) run() error {
	if err := os.MkdirAll(filepath.Join(b.cfg.SocketDir, "registry"), 0o777); err != nil {
		return fmt.Errorf("mkdir registry: %w", err)
	}
	_ = os.Chmod(b.cfg.SocketDir, 0o777)

	_ = os.Remove(b.socketPath)
	addr := &net.UnixAddr{Name: b.socketPath, Net: "unix"}
	ln, err := net.ListenUnix("unix", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", b.socketPath, err)
	}
	if err := os.Chmod(b.socketPath, 0o666); err != nil {
		log.Printf("tool-broker: warn chmod socket: %v", err)
	}

	if err := b.register(); err != nil {
		_ = ln.Close()
		return fmt.Errorf("register: %w", err)
	}

	lazyCount := 0
	for _, p := range b.cfg.Pods {
		if p.Lazy {
			lazyCount++
		}
	}
	log.Printf("tool-broker: ready on %s (project=%s, whitelisted_pods=%d, lazy_pods=%d, max_active=%d, idle_timeout=%ds)",
		b.socketPath, b.cfg.Project, len(b.cfg.Pods), lazyCount, b.cfg.MaxActivePods, b.cfg.IdleTimeoutSec)

	if b.hasAnyIdleTimeout() {
		b.wg.Add(1)
		go func() {
			defer b.wg.Done()
			b.idleReaperLoop()
		}()
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		sig := <-sigCh
		log.Printf("tool-broker: received %s, cleaning up managed pods", sig)
		b.cancel()
		_ = ln.Close()
	}()

	for {
		conn, err := ln.AcceptUnix()
		if err != nil {
			if b.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				break
			}
			log.Printf("tool-broker: accept error: %v", err)
			continue
		}
		b.wg.Add(1)
		go func(c *net.UnixConn) {
			defer b.wg.Done()
			b.handleConn(c)
		}(conn)
	}

	b.cleanupManagedContainers()
	b.deregister()

	done := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	return nil
}

func (b *broker) register() error {
	entry := protocol.RegistryEntry{
		Pod:       brokerPodID,
		Status:    "running",
		Platform:  runtime.GOOS + "/" + runtime.GOARCH,
		Socket:    b.socketPath,
		StartedAt: time.Now().UTC().Format(time.RFC3339),
		PID:       os.Getpid(),
		MaxHops:   b.cfg.MaxHops,
		Exports:   brokerExports,
	}
	data, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return err
	}

	var lazyPods []protocol.LazyPodEntry
	for _, id := range sortedPodIDs(b.cfg.Pods) {
		p := b.cfg.Pods[id]
		if !p.Lazy {
			continue
		}
		lazyPods = append(lazyPods, protocol.LazyPodEntry{
			Pod:      p.Pod,
			Platform: p.Platform,
			Sharing:  p.Sharing,
			Exports:  p.Exports,
		})
	}
	var lazyBytes []byte
	if len(lazyPods) > 0 {
		manifest := protocol.LazyManifest{
			BrokerSocket: b.socketPath,
			Pods:         lazyPods,
		}
		lazyBytes, err = json.MarshalIndent(manifest, "", "  ")
		if err != nil {
			return err
		}
	}

	return toolbus.WithFileLock(b.lockPath, func() error {
		if len(lazyBytes) > 0 {
			if err := toolbus.AtomicWriteFile(b.lazyPath, lazyBytes, 0o644); err != nil {
				return err
			}
		} else {
			_ = os.Remove(b.lazyPath)
		}
		if err := toolbus.AtomicWriteFile(b.regPath, data, 0o644); err != nil {
			return err
		}
		return b.syncBusLocked()
	})
}

func (b *broker) deregister() {
	_ = os.Remove(b.socketPath)
	_ = toolbus.WithFileLock(b.lockPath, func() error {
		_ = os.Remove(b.lazyPath)
		_ = os.Remove(b.regPath)
		return b.syncBusLocked()
	})
}

func (b *broker) syncBusLocked() error {
	entries, err := toolbus.LoadRegistryEntries(b.cfg.SocketDir)
	if err != nil {
		return err
	}
	lazy, _ := toolbus.LoadLazyManifest(b.cfg.SocketDir)
	cat, routes, warnings := toolbus.BuildCatalogWithLazy(entries, lazy, b.cfg.ConflictPolicy)
	for _, w := range warnings {
		log.Printf("tool-broker: %s", w)
	}
	catBytes, err := json.MarshalIndent(cat, "", "  ")
	if err != nil {
		return err
	}
	if err := toolbus.AtomicWriteFile(filepath.Join(b.cfg.SocketDir, "catalog.json"), catBytes, 0o644); err != nil {
		return err
	}
	harnessSlug := toolbus.ArchSlug(b.cfg.HarnessArch)
	shimSrc := filepath.Join(b.cfg.ToolbusRoot, "arch", harnessSlug, "tool-shim")
	if _, err := os.Stat(shimSrc); err != nil {
		shimSrc = filepath.Join(b.cfg.ToolbusRoot, "bin", "tool-shim")
	}
	return toolbus.SyncShimsDir(b.cfg.ShimDir, shimSrc, routes)
}

func (b *broker) handleConn(conn *net.UnixConn) {
	defer conn.Close()

	var req protocol.ExecRequest
	fds, _, err := toolbus.RecvMsgWithFDs(conn, &req)
	if err != nil {
		if !errors.Is(err, io.EOF) {
			_ = toolbus.SendMsgWithFDs(conn, protocol.ControlMsg{Type: "error", Message: err.Error()})
		}
		return
	}

	var stdout, stderr io.Writer
	var cleanup func()

	if req.IsTTY {
		for _, fd := range fds {
			_ = syscall.Close(fd)
		}
		ptmx, tty, err := pty.Open()
		if err != nil {
			_ = toolbus.SendMsgWithFDs(conn, protocol.ControlMsg{Type: "error", Message: fmt.Sprintf("open pty: %v", err)})
			return
		}
		if err := toolbus.SendMsgWithFDs(conn, protocol.ControlMsg{Type: "started", PID: os.Getpid()}, int(ptmx.Fd())); err != nil {
			_ = ptmx.Close()
			_ = tty.Close()
			return
		}
		stdout = tty
		stderr = tty
		cleanup = func() {
			_ = tty.Close()
			time.Sleep(15 * time.Millisecond)
			_ = ptmx.Close()
		}
	} else {
		if len(fds) < 3 {
			for _, fd := range fds {
				_ = syscall.Close(fd)
			}
			_ = toolbus.SendMsgWithFDs(conn, protocol.ControlMsg{Type: "error", Message: fmt.Sprintf("expected 3 stdio fds, got %d", len(fds))})
			return
		}
		stdinFile := os.NewFile(uintptr(fds[0]), "stdin")
		stdoutFile := os.NewFile(uintptr(fds[1]), "stdout")
		stderrFile := os.NewFile(uintptr(fds[2]), "stderr")
		for _, extra := range fds[3:] {
			_ = syscall.Close(extra)
		}
		_ = stdinFile.Close()
		if err := toolbus.SendMsgWithFDs(conn, protocol.ControlMsg{Type: "started", PID: os.Getpid()}); err != nil {
			_ = stdoutFile.Close()
			_ = stderrFile.Close()
			return
		}
		stdout = stdoutFile
		stderr = stderrFile
		cleanup = func() {
			_ = stdoutFile.Close()
			_ = stderrFile.Close()
		}
	}

	clientID := toolbus.SanitizeClientID(req.ClientID)
	if req.ClientID == "" && req.Env["TOOLBUS_CLIENT_ID"] != "" {
		clientID = toolbus.SanitizeClientID(req.Env["TOOLBUS_CLIENT_ID"])
	}
	code := b.dispatch(req.Command, req.Args, clientID, stdout, stderr)
	cleanup()
	_ = toolbus.SendMsgWithFDs(conn, protocol.ControlMsg{Type: "exit", Code: code})
}

func (b *broker) dispatch(cmd string, args []string, clientID string, stdout, stderr io.Writer) int {
	switch cmd {
	case "tooldock-available":
		return b.cmdAvailable(args, clientID, stdout, stderr)
	case "tooldock-mount":
		return b.cmdMount(args, clientID, stdout, stderr)
	case "tooldock-unmount":
		return b.cmdUnmount(args, clientID, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "tool-broker: unknown command %q (allowed: tooldock-available, tooldock-mount, tooldock-unmount)\n", cmd)
		return 127
	}
}

type availablePodInfo struct {
	Pod      string                   `json:"pod"`
	Status   string                   `json:"status"` // mounted | lazy | available
	Sharing  string                   `json:"sharing,omitempty"`
	Platform string                   `json:"platform,omitempty"`
	Layers   []string                 `json:"layers,omitempty"`
	Exports  []protocol.CatalogExport `json:"exports,omitempty"`
}

func (b *broker) cmdAvailable(args []string, clientID string, stdout, stderr io.Writer) int {
	asJSON := false
	for _, a := range args {
		if a == "--json" {
			asJSON = true
		} else if a == "-h" || a == "--help" {
			fmt.Fprintln(stdout, "Usage: tooldock-available [--json]")
			return 0
		}
	}

	activeMap := b.activePodSet()
	podIDs := sortedPodIDs(b.cfg.Pods)
	infos := make([]availablePodInfo, 0, len(podIDs))
	for _, id := range podIDs {
		spec := b.cfg.Pods[id]
		sharing := spec.Sharing
		if sharing == "" {
			sharing = "shared"
		}
		checkID := id
		if sharing == "exclusive" {
			checkID = toolbus.ExclusivePodID(id, clientID)
		}
		status := "available"
		if activeMap[checkID] {
			status = "mounted"
		} else if spec.Lazy {
			status = "lazy"
		}
		infos = append(infos, availablePodInfo{
			Pod:      id,
			Status:   status,
			Sharing:  sharing,
			Platform: spec.Platform,
			Layers:   spec.Layers,
			Exports:  spec.Exports,
		})
	}

	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(infos); err != nil {
			fmt.Fprintf(stderr, "encode json: %v\n", err)
			return 1
		}
		return 0
	}

	if len(infos) == 0 {
		fmt.Fprintln(stdout, "(no whitelisted pods configured)")
		return 0
	}
	for _, info := range infos {
		fmt.Fprintf(stdout, "pod %-14s [%-9s] (%s, %s)\n", info.Pod, info.Status, info.Sharing, info.Platform)
		for _, exp := range info.Exports {
			if exp.Summary != "" {
				fmt.Fprintf(stdout, "  - %-18s %s\n", exp.Name, exp.Summary)
			} else {
				fmt.Fprintf(stdout, "  - %s\n", exp.Name)
			}
		}
	}
	return 0
}

func (b *broker) cmdMount(args []string, clientID string, stdout, stderr io.Writer) int {
	quiet := false
	var podIDs []string
	for _, a := range args {
		switch a {
		case "-h", "--help":
			fmt.Fprintln(stdout, "Usage: tooldock-mount [--quiet] <pod> [pod2 ...]")
			return 0
		case "-q", "--quiet":
			quiet = true
		default:
			if s := strings.TrimSpace(a); s != "" {
				podIDs = append(podIDs, s)
			}
		}
	}
	if len(podIDs) == 0 {
		fmt.Fprintln(stderr, "Usage: tooldock-mount [--quiet] <pod> [pod2 ...]")
		return 2
	}

	out := stdout
	if quiet {
		out = io.Discard
	}

	b.opMu.Lock()
	defer b.opMu.Unlock()

	for _, podID := range podIDs {
		spec, ok := b.cfg.Pods[podID]
		if !ok {
			fmt.Fprintf(stderr, "tooldock-mount: pod %q is not in whitelist (run tooldock-available to inspect allowed pods)\n", podID)
			return 1
		}
		if err := b.mountPodLocked(spec, clientID, out); err != nil {
			fmt.Fprintf(stderr, "tooldock-mount: pod %q failed: %v\n", podID, err)
			return 1
		}
	}
	return 0
}

func (b *broker) addLeaseLocked(podID, clientID string) {
	if b.leases[podID] == nil {
		b.leases[podID] = make(map[string]bool)
	}
	b.leases[podID][clientID] = true
}

func (b *broker) releaseLeaseLocked(podID, clientID string) []string {
	if b.leases[podID] != nil {
		delete(b.leases[podID], clientID)
	}
	var remaining []string
	for cid := range b.leases[podID] {
		remaining = append(remaining, cid)
	}
	sort.Strings(remaining)
	return remaining
}

func (b *broker) mountPodLocked(spec protocol.BrokerPodSpec, clientID string, stdout io.Writer) error {
	isExclusive := spec.Sharing == "exclusive"
	instancePodID := spec.Pod
	containerName := spec.ContainerName
	serviceAlias := spec.ServiceAlias
	entrypoint := append([]string(nil), spec.Entrypoint...)

	if isExclusive {
		instancePodID = toolbus.ExclusivePodID(spec.Pod, clientID)
		containerName = spec.ContainerName + "-" + clientID
		serviceAlias = spec.ServiceAlias + "-" + clientID
		entrypoint = append(entrypoint,
			"--pod-id", instancePodID,
			"--base-pod", spec.Pod,
			"--client-id", clientID,
		)
	}

	active := b.activePodSet()
	if active[instancePodID] {
		if !isExclusive {
			b.addLeaseLocked(spec.Pod, clientID)
		}
		fmt.Fprintf(stdout, "already mounted: %s\n", spec.Pod)
		return nil
	}
	if b.cfg.MaxActivePods > 0 && len(active) >= b.cfg.MaxActivePods {
		return fmt.Errorf("max_active_pods limit (%d) reached; unmount an unused pod first", b.cfg.MaxActivePods)
	}

	ctx, cancel := context.WithTimeout(b.ctx, time.Duration(b.cfg.MountTimeoutSec)*time.Second)
	defer cancel()

	// Check for an existing container with the same name.
	existing, err := b.docker.InspectContainer(ctx, containerName)
	if err != nil {
		return fmt.Errorf("inspect existing container: %w", err)
	}
	if existing != nil {
		if !b.isManagedByMe(existing.Config.Labels) {
			return fmt.Errorf("container %q already exists and is not managed by this broker", containerName)
		}
		if existing.State.Running {
			if err := b.waitForPodRegistered(ctx, instancePodID, existing.ID); err != nil {
				return err
			}
			if !isExclusive {
				b.addLeaseLocked(spec.Pod, clientID)
			}
			fmt.Fprintf(stdout, "mounted: %s (%s)\n", spec.Pod, exportNamesSummary(spec.Exports))
			return nil
		}
		_ = b.docker.RemoveContainer(ctx, existing.ID, true)
	}

	mounts := make([]dockerapi.Mount, 0, len(spec.Mounts))
	for _, m := range spec.Mounts {
		mounts = append(mounts, dockerapi.Mount{
			Type:     m.Type,
			Source:   m.Source,
			Target:   m.Target,
			ReadOnly: m.ReadOnly,
		})
	}

	labels := map[string]string{
		"tooldock.managed":  "true",
		"tooldock.project":  b.cfg.Project,
		"tooldock.pod":      instancePodID,
		"tooldock.base_pod": spec.Pod,
	}
	if isExclusive {
		labels["tooldock.client"] = clientID
	}

	createReq := dockerapi.CreateContainerRequest{
		Image:      spec.Image,
		Entrypoint: entrypoint,
		WorkingDir: spec.WorkingDir,
		Labels:     labels,
		HostConfig: dockerapi.HostConfig{
			Init:        true,
			CapAdd:      spec.CapAdd,
			SecurityOpt: spec.SecurityOpt,
			ShmSize:     spec.ShmSizeBytes,
			NetworkMode: spec.NetworkMode,
			Mounts:      mounts,
		},
	}

	if spec.NetworkMode == "" && spec.ComposeNetwork != "" {
		createReq.HostConfig.NetworkMode = spec.ComposeNetwork
		createReq.NetworkingConfig = &dockerapi.NetworkingConfig{
			EndpointsConfig: map[string]dockerapi.EndpointSettings{
				spec.ComposeNetwork: {Aliases: []string{serviceAlias}},
			},
		}
	}

	log.Printf("tool-broker: mounting pod %q (instance=%s, image=%s, container=%s, client=%s)",
		spec.Pod, instancePodID, spec.Image, containerName, clientID)
	containerID, err := b.docker.CreateContainer(ctx, containerName, spec.Platform, createReq)
	if err != nil {
		return fmt.Errorf("create container: %w", err)
	}
	if err := b.docker.StartContainer(ctx, containerID); err != nil {
		_ = b.docker.RemoveContainer(context.Background(), containerID, true)
		return fmt.Errorf("start container: %w", err)
	}

	if err := b.waitForPodRegistered(ctx, instancePodID, containerID); err != nil {
		logs := b.docker.ContainerLogsTail(context.Background(), containerID, 30)
		_ = b.docker.RemoveContainer(context.Background(), containerID, true)
		if logs != "" {
			return fmt.Errorf("%w\ncontainer logs:\n%s", err, logs)
		}
		return err
	}

	if !isExclusive {
		b.addLeaseLocked(spec.Pod, clientID)
	}
	fmt.Fprintf(stdout, "mounted: %s (%s)\n", spec.Pod, exportNamesSummary(spec.Exports))
	return nil
}

func (b *broker) waitForPodRegistered(ctx context.Context, podID, containerID string) error {
	regFile := filepath.Join(b.cfg.SocketDir, "registry", podID+".json")
	sockFile := filepath.Join(b.cfg.SocketDir, podID+".sock")

	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	for {
		if _, err1 := os.Stat(regFile); err1 == nil {
			if _, err2 := os.Stat(sockFile); err2 == nil {
				return nil
			}
		}

		// Fail fast if container crashed instead of waiting until timeout.
		if info, err := b.docker.InspectContainer(ctx, containerID); err == nil && info != nil {
			if !info.State.Running && info.State.Status != "created" {
				return fmt.Errorf("pod container exited prematurely (status=%s, exit_code=%d)", info.State.Status, info.State.ExitCode)
			}
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("timed out waiting for pod %q to register on ToolBus", podID)
		case <-ticker.C:
		}
	}
}

func (b *broker) cmdUnmount(args []string, clientID string, stdout, stderr io.Writer) int {
	force := false
	var podIDs []string
	for _, a := range args {
		switch a {
		case "-h", "--help":
			fmt.Fprintln(stdout, "Usage: tooldock-unmount [--force] <pod> [pod2 ...]")
			return 0
		case "-f", "--force":
			force = true
		default:
			if s := strings.TrimSpace(a); s != "" {
				podIDs = append(podIDs, s)
			}
		}
	}
	if len(podIDs) == 0 {
		fmt.Fprintln(stderr, "Usage: tooldock-unmount [--force] <pod> [pod2 ...]")
		return 2
	}

	b.opMu.Lock()
	defer b.opMu.Unlock()

	for _, podID := range podIDs {
		spec, ok := b.cfg.Pods[podID]
		if !ok {
			fmt.Fprintf(stderr, "tooldock-unmount: pod %q is not in whitelist\n", podID)
			return 1
		}
		if err := b.unmountPodLocked(spec, clientID, force, stdout); err != nil {
			fmt.Fprintf(stderr, "tooldock-unmount: pod %q failed: %v\n", podID, err)
			return 1
		}
	}
	return 0
}

func (b *broker) unmountPodLocked(spec protocol.BrokerPodSpec, clientID string, force bool, stdout io.Writer) error {
	isExclusive := spec.Sharing == "exclusive"
	instancePodID := spec.Pod
	containerName := spec.ContainerName
	if isExclusive {
		instancePodID = toolbus.ExclusivePodID(spec.Pod, clientID)
		containerName = spec.ContainerName + "-" + clientID
	} else if !force {
		remaining := b.releaseLeaseLocked(spec.Pod, clientID)
		if len(remaining) > 0 {
			fmt.Fprintf(stdout, "released lease: %s (still held by: %s)\n", spec.Pod, strings.Join(remaining, ", "))
			return nil
		}
	}

	if !isExclusive {
		delete(b.leases, spec.Pod)
	}

	return b.stopManagedPodLocked(spec.Pod, instancePodID, containerName, stdout)
}

func (b *broker) stopManagedPodLocked(basePod, instancePodID, containerName string, stdout io.Writer) error {
	ctx, cancel := context.WithTimeout(b.ctx, 15*time.Second)
	defer cancel()

	existing, err := b.docker.InspectContainer(ctx, containerName)
	if err != nil {
		return fmt.Errorf("inspect container: %w", err)
	}
	if existing == nil {
		if b.activePodSet()[instancePodID] {
			return fmt.Errorf("pod %q is statically managed by compose (not dynamically mounted by broker)", basePod)
		}
		fmt.Fprintf(stdout, "not mounted: %s\n", basePod)
		return nil
	}
	if !b.isManagedByMe(existing.Config.Labels) {
		return fmt.Errorf("refusing to touch container %q not managed by this broker", containerName)
	}

	log.Printf("tool-broker: unmounting pod %q (instance=%s, container=%s)", basePod, instancePodID, containerName)
	if err := b.docker.StopContainer(ctx, existing.ID, 5); err != nil {
		return fmt.Errorf("stop container: %w", err)
	}
	if err := b.docker.RemoveContainer(ctx, existing.ID, true); err != nil {
		return fmt.Errorf("remove container: %w", err)
	}

	// Ensure registry & shims reflect removal even if container was force-killed.
	regFile := filepath.Join(b.cfg.SocketDir, "registry", instancePodID+".json")
	sockFile := filepath.Join(b.cfg.SocketDir, instancePodID+".sock")
	actFile := filepath.Join(b.cfg.SocketDir, "activity", instancePodID+".json")
	_ = os.Remove(sockFile)
	_ = os.Remove(actFile)
	_ = toolbus.WithFileLock(b.lockPath, func() error {
		_ = os.Remove(regFile)
		return b.syncBusLocked()
	})

	fmt.Fprintf(stdout, "unmounted: %s\n", basePod)
	return nil
}

func (b *broker) hasAnyIdleTimeout() bool {
	if b.cfg.IdleTimeoutSec > 0 {
		return true
	}
	for _, p := range b.cfg.Pods {
		if p.IdleTimeoutSec > 0 {
			return true
		}
	}
	return false
}

func (b *broker) effectiveIdleTimeout(spec protocol.BrokerPodSpec) int {
	if spec.IdleTimeoutSec > 0 {
		return spec.IdleTimeoutSec
	}
	return b.cfg.IdleTimeoutSec
}

func (b *broker) idleReaperLoop() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-b.ctx.Done():
			return
		case <-ticker.C:
			b.reapIdlePods()
		}
	}
}

type podActivity struct {
	Pod          string `json:"pod"`
	Active       int64  `json:"active"`
	LastUsedUnix int64  `json:"last_used_unix"`
}

func (b *broker) reapIdlePods() {
	b.opMu.Lock()
	defer b.opMu.Unlock()

	ctx, cancel := context.WithTimeout(b.ctx, 10*time.Second)
	containers, err := b.docker.ListManagedContainers(ctx, b.cfg.Project)
	cancel()
	if err != nil {
		return
	}

	now := time.Now()
	for _, c := range containers {
		if c.State != "running" {
			continue
		}
		instancePodID := c.Labels["tooldock.pod"]
		basePod := c.Labels["tooldock.base_pod"]
		if basePod == "" {
			basePod = instancePodID
		}
		spec, ok := b.cfg.Pods[basePod]
		if !ok {
			continue
		}
		timeoutSec := b.effectiveIdleTimeout(spec)
		if timeoutSec <= 0 {
			continue
		}

		active, lastUsed := b.readPodActivity(instancePodID)
		if active > 0 {
			continue
		}
		if now.Sub(lastUsed) >= time.Duration(timeoutSec)*time.Second {
			containerName := spec.ContainerName
			if cid := c.Labels["tooldock.client"]; cid != "" {
				containerName = spec.ContainerName + "-" + cid
			} else {
				delete(b.leases, basePod)
			}
			log.Printf("tool-broker: idle-reaping pod %q (instance=%s, idle=%.1fs >= %ds)",
				basePod, instancePodID, now.Sub(lastUsed).Seconds(), timeoutSec)
			if err := b.stopManagedPodLocked(basePod, instancePodID, containerName, io.Discard); err != nil {
				log.Printf("tool-broker: idle-reap pod %q failed: %v", instancePodID, err)
			}
		}
	}
}

func (b *broker) readPodActivity(podID string) (int64, time.Time) {
	actPath := filepath.Join(b.cfg.SocketDir, "activity", podID+".json")
	if raw, err := os.ReadFile(actPath); err == nil {
		var act podActivity
		if json.Unmarshal(raw, &act) == nil && act.LastUsedUnix > 0 {
			return act.Active, time.Unix(act.LastUsedUnix, 0)
		}
	}
	regPath := filepath.Join(b.cfg.SocketDir, "registry", podID+".json")
	if info, err := os.Stat(regPath); err == nil {
		return 0, info.ModTime()
	}
	return 0, time.Now()
}

func (b *broker) cleanupManagedContainers() {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	list, err := b.docker.ListManagedContainers(ctx, b.cfg.Project)
	if err != nil {
		log.Printf("tool-broker: list managed containers on shutdown: %v", err)
		return
	}
	for _, c := range list {
		log.Printf("tool-broker: stopping managed container %s", c.ID[:min(12, len(c.ID))])
		_ = b.docker.StopContainer(ctx, c.ID, 3)
		_ = b.docker.RemoveContainer(ctx, c.ID, true)
	}
}

func (b *broker) activePodSet() map[string]bool {
	entries, err := toolbus.LoadRegistryEntries(b.cfg.SocketDir)
	if err != nil {
		return nil
	}
	out := make(map[string]bool, len(entries))
	for _, e := range entries {
		if e.Pod == brokerPodID {
			continue
		}
		out[e.Pod] = true
	}
	return out
}

func (b *broker) isManagedByMe(labels map[string]string) bool {
	return labels["tooldock.managed"] == "true" && labels["tooldock.project"] == b.cfg.Project
}

func sortedPodIDs(m map[string]protocol.BrokerPodSpec) []string {
	ids := make([]string, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func exportNamesSummary(exports []protocol.CatalogExport) string {
	if len(exports) == 0 {
		return "no exports"
	}
	names := make([]string, 0, len(exports))
	for _, e := range exports {
		names = append(names, e.Name)
	}
	return "tools: " + strings.Join(names, ", ")
}
