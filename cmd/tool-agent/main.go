package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/creack/pty"

	"github.com/tooldock/tooldock/internal/protocol"
	"github.com/tooldock/tooldock/internal/toolbus"
)

type agent struct {
	cfg           protocol.PodConfig
	podEnv        map[string]string
	exportsByName map[string]protocol.ExportSpec
	podArchSlug   string
	localShimDir  string
	socketPath    string
	regPath       string
	lockPath      string
	activityPath  string
	traceFile     string
	trialID       string

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	activeExecs atomic.Int64
	mu          sync.Mutex
	activeProcs map[int]struct{}
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	cfgPath := flag.String("config", "/etc/tooldock/pod.json", "path to pod config json")
	podIDOverride := flag.String("pod-id", "", "optional runtime pod ID override (for exclusive per-client pods)")
	basePodOverride := flag.String("base-pod", "", "optional base pod ID (for exclusive per-client pods)")
	clientIDOverride := flag.String("client-id", "", "optional owning client ID (for exclusive per-client pods)")
	flag.Parse()

	raw, err := os.ReadFile(*cfgPath)
	if err != nil {
		log.Fatalf("tool-agent: read config %s: %v", *cfgPath, err)
	}
	var cfg protocol.PodConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		log.Fatalf("tool-agent: parse config %s: %v", *cfgPath, err)
	}
	if *podIDOverride != "" {
		cfg.Pod = *podIDOverride
	}
	if *basePodOverride != "" {
		cfg.BasePod = *basePodOverride
	}
	if *clientIDOverride != "" {
		cfg.ClientID = *clientIDOverride
	}
	applyDefaults(&cfg)

	a := newAgent(cfg)
	if err := a.run(); err != nil {
		log.Fatalf("tool-agent[%s]: %v", cfg.Pod, err)
	}
}

func applyDefaults(cfg *protocol.PodConfig) {
	if cfg.SocketDir == "" {
		cfg.SocketDir = "/run/toolbus"
	}
	if cfg.ShimDir == "" {
		cfg.ShimDir = "/opt/tool-shims/bin"
	}
	if cfg.ToolbusRoot == "" {
		cfg.ToolbusRoot = "/opt/tooldock"
	}
	if cfg.WorkspacePath == "" {
		cfg.WorkspacePath = "/workspace"
	}
	if cfg.ConflictPolicy == "" {
		cfg.ConflictPolicy = "error"
	}
	if cfg.MaxHops <= 0 {
		cfg.MaxHops = 8
	}
	if cfg.Platform == "" {
		cfg.Platform = runtime.GOOS + "/" + runtime.GOARCH
	}
	if cfg.HarnessArch == "" {
		cfg.HarnessArch = cfg.Platform
	}
}

func newAgent(cfg protocol.PodConfig) *agent {
	podArchSlug := toolbus.ArchSlug(runtime.GOOS + "/" + runtime.GOARCH)
	harnessArchSlug := toolbus.ArchSlug(cfg.HarnessArch)

	// Merge container's native environment with DAG layer + pod env steps.
	baseEnv := toolbus.EnvironToMap(os.Environ())
	podEnv := toolbus.ApplyEnvSteps(baseEnv, cfg.EnvSteps)
	podEnv["TOOLBUS_SOCKET_DIR"] = cfg.SocketDir
	podEnv["TOOLBUS_POD"] = cfg.Pod

	localShimDir := cfg.ShimDir
	if podArchSlug != harnessArchSlug {
		localShimDir = "/tmp/tooldock-shims"
	}
	// Append shim dir at end of PATH so pod's native tools take priority, while cross-pod tools & toolrun work.
	if curPath := podEnv["PATH"]; curPath != "" {
		podEnv["PATH"] = curPath + ":" + localShimDir
	} else {
		podEnv["PATH"] = localShimDir
	}

	exportsByName := make(map[string]protocol.ExportSpec, len(cfg.Exports))
	for _, exp := range cfg.Exports {
		exportsByName[exp.Name] = exp
	}

	traceFile := strings.TrimSpace(os.Getenv("TOOLBUS_TRACE_FILE"))
	trialID := strings.TrimSpace(os.Getenv("TOOLBUS_TRIAL_ID"))
	delete(podEnv, "TOOLBUS_TRACE_FILE")
	delete(podEnv, "TOOLBUS_TRIAL_ID")

	ctx, cancel := context.WithCancel(context.Background())
	return &agent{
		cfg:           cfg,
		podEnv:        podEnv,
		exportsByName: exportsByName,
		podArchSlug:   podArchSlug,
		localShimDir:  localShimDir,
		socketPath:    filepath.Join(cfg.SocketDir, cfg.Pod+".sock"),
		regPath:       filepath.Join(cfg.SocketDir, "registry", cfg.Pod+".json"),
		lockPath:      filepath.Join(cfg.SocketDir, ".lock"),
		activityPath:  filepath.Join(cfg.SocketDir, "activity", cfg.Pod+".json"),
		traceFile:     traceFile,
		trialID:       trialID,
		ctx:           ctx,
		cancel:        cancel,
		activeProcs:   make(map[int]struct{}),
	}
}

func (a *agent) run() error {
	if err := os.MkdirAll(filepath.Join(a.cfg.SocketDir, "registry"), 0o777); err != nil {
		return fmt.Errorf("mkdir registry: %w", err)
	}
	_ = os.Chmod(a.cfg.SocketDir, 0o777)

	// If configured to run child commands as a non-root UID/GID and workspace is root-owned
	// (e.g. a freshly created Docker named volume), chown the workspace root so tools can write to it.
	if cred := a.childCredential(); cred != nil {
		if info, err := os.Stat(a.cfg.WorkspacePath); err == nil && info.IsDir() {
			if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid == 0 {
				_ = os.Chown(a.cfg.WorkspacePath, int(cred.Uid), int(cred.Gid))
			}
		}
	}

	// Start supervised daemons before advertising tools on the bus.
	defer a.cancel()
	if err := a.startDaemons(); err != nil {
		return fmt.Errorf("start daemons: %w", err)
	}

	// Bind Unix domain socket.
	_ = os.Remove(a.socketPath)
	addr := &net.UnixAddr{Name: a.socketPath, Net: "unix"}
	ln, err := net.ListenUnix("unix", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", a.socketPath, err)
	}
	if err := os.Chmod(a.socketPath, 0o666); err != nil {
		log.Printf("tool-agent[%s]: warn chmod socket: %v", a.cfg.Pod, err)
	}

	if err := a.register(); err != nil {
		_ = ln.Close()
		return fmt.Errorf("register: %w", err)
	}
	a.writeActivity()
	a.syncLocalArchShims()

	log.Printf("tool-agent[%s]: ready on %s (arch=%s, exports=%d, daemons=%d)",
		a.cfg.Pod, a.socketPath, a.podArchSlug, len(a.cfg.Exports), len(a.cfg.Daemons))

	// Graceful shutdown on SIGINT / SIGTERM.
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		sig := <-sigCh
		log.Printf("tool-agent[%s]: received %s, shutting down", a.cfg.Pod, sig)
		a.cancel()
		_ = ln.Close()
		a.terminateActiveProcs(syscall.SIGTERM)
	}()

	for {
		conn, err := ln.AcceptUnix()
		if err != nil {
			if a.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				break
			}
			log.Printf("tool-agent[%s]: accept error: %v", a.cfg.Pod, err)
			continue
		}
		a.wg.Add(1)
		go func(c *net.UnixConn) {
			defer a.wg.Done()
			a.handleConn(c)
		}(conn)
	}

	// Deregister immediately so Harness sees this pod go offline while in-flight procs wind down.
	a.deregister()

	// Wait briefly for in-flight execs & daemons to exit gracefully, then SIGKILL stragglers.
	done := make(chan struct{})
	go func() {
		a.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		a.terminateActiveProcs(syscall.SIGKILL)
		select {
		case <-done:
		case <-time.After(1 * time.Second):
			log.Printf("tool-agent[%s]: shutdown wait timed out", a.cfg.Pod)
		}
	}
	// Remove activity file once more after all handlers have exited to guarantee no stale file remains.
	_ = os.Remove(a.activityPath)
	return nil
}

func (a *agent) trackProc(pid int) {
	a.mu.Lock()
	a.activeProcs[pid] = struct{}{}
	a.mu.Unlock()
}

func (a *agent) untrackProc(pid int) {
	a.mu.Lock()
	delete(a.activeProcs, pid)
	a.mu.Unlock()
}

func (a *agent) terminateActiveProcs(sig syscall.Signal) {
	a.mu.Lock()
	pids := make([]int, 0, len(a.activeProcs))
	for pid := range a.activeProcs {
		pids = append(pids, pid)
	}
	a.mu.Unlock()
	for _, pid := range pids {
		_ = syscall.Kill(-pid, sig)
	}
}

func (a *agent) register() error {
	routePod := a.cfg.Pod
	sharing := "shared"
	if a.cfg.BasePod != "" {
		routePod = a.cfg.BasePod
	}
	if a.cfg.ClientID != "" {
		sharing = "exclusive"
	}
	exports := make([]protocol.CatalogExport, 0, len(a.cfg.Exports))
	for _, exp := range a.cfg.Exports {
		exports = append(exports, protocol.CatalogExport{
			Name:    exp.Name,
			Pod:     routePod,
			Summary: exp.Summary,
		})
	}
	entry := protocol.RegistryEntry{
		Pod:        a.cfg.Pod,
		BasePod:    a.cfg.BasePod,
		ClientID:   a.cfg.ClientID,
		Sharing:    sharing,
		Status:     "running",
		Platform:   a.cfg.Platform,
		Socket:     a.socketPath,
		StartedAt:  time.Now().UTC().Format(time.RFC3339),
		PID:        os.Getpid(),
		MaxHops:    a.cfg.MaxHops,
		ForwardEnv: a.cfg.ForwardEnv,
		Exports:    exports,
	}
	data, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return err
	}

	return toolbus.WithFileLock(a.lockPath, func() error {
		if err := toolbus.AtomicWriteFile(a.regPath, data, 0o644); err != nil {
			return err
		}
		return a.syncBusLocked()
	})
}

func (a *agent) deregister() {
	_ = os.Remove(a.socketPath)
	_ = os.Remove(a.activityPath)
	_ = toolbus.WithFileLock(a.lockPath, func() error {
		_ = os.Remove(a.regPath)
		return a.syncBusLocked()
	})
}

func (a *agent) writeActivity() {
	if a.ctx.Err() != nil {
		return
	}
	payload := fmt.Sprintf(`{"pod":%q,"active":%d,"last_used_unix":%d}`, a.cfg.Pod, a.activeExecs.Load(), time.Now().Unix())
	_ = toolbus.AtomicWriteFile(a.activityPath, []byte(payload), 0o644)
}

func (a *agent) syncBusLocked() error {
	entries, err := toolbus.LoadRegistryEntries(a.cfg.SocketDir)
	if err != nil {
		return err
	}
	lazy, _ := toolbus.LoadLazyManifest(a.cfg.SocketDir)
	cat, routes, warnings := toolbus.BuildCatalogWithLazy(entries, lazy, a.cfg.ConflictPolicy)
	for _, w := range warnings {
		log.Printf("tool-agent[%s]: %s", a.cfg.Pod, w)
	}

	harnessSlug := toolbus.ArchSlug(a.cfg.HarnessArch)
	shimSrc := filepath.Join(a.cfg.ToolbusRoot, "arch", harnessSlug, "tool-shim")
	if _, err := os.Stat(shimSrc); err != nil {
		shimSrc = filepath.Join(a.cfg.ToolbusRoot, "bin", "tool-shim")
	}
	if err := toolbus.SyncShimsDir(a.cfg.ShimDir, shimSrc, routes); err != nil {
		return err
	}

	catBytes, err := json.MarshalIndent(cat, "", "  ")
	if err != nil {
		return err
	}
	return toolbus.AtomicWriteFile(filepath.Join(a.cfg.SocketDir, "catalog.json"), catBytes, 0o644)
}

func (a *agent) syncLocalArchShims() {
	if a.localShimDir == a.cfg.ShimDir {
		return
	}
	entries, err := toolbus.LoadRegistryEntries(a.cfg.SocketDir)
	if err != nil {
		return
	}
	lazy, _ := toolbus.LoadLazyManifest(a.cfg.SocketDir)
	_, routes, _ := toolbus.BuildCatalogWithLazy(entries, lazy, a.cfg.ConflictPolicy)
	localSrc := filepath.Join(a.cfg.ToolbusRoot, "arch", a.podArchSlug, "tool-shim")
	if _, err := os.Stat(localSrc); err != nil {
		localSrc = filepath.Join(a.cfg.ToolbusRoot, "bin", "tool-shim")
	}
	if err := toolbus.SyncShimsDir(a.localShimDir, localSrc, routes); err != nil {
		log.Printf("tool-agent[%s]: warn sync local arch shims: %v", a.cfg.Pod, err)
	}
}

func (a *agent) startDaemons() error {
	for _, d := range a.cfg.Daemons {
		if len(d.Cmd) == 0 {
			continue
		}
		d := d
		a.wg.Add(1)
		go func() {
			defer a.wg.Done()
			a.superviseDaemon(d)
		}()

		if len(d.ReadyCmd) > 0 {
			timeout := time.Duration(d.ReadyTimeoutSec) * time.Second
			if timeout <= 0 {
				timeout = 15 * time.Second
			}
			deadline := time.Now().Add(timeout)
			ready := false
			for time.Now().Before(deadline) {
				if a.ctx.Err() != nil {
					return a.ctx.Err()
				}
				if a.runReadyCheck(d.ReadyCmd, d.Env) {
					ready = true
					break
				}
				time.Sleep(200 * time.Millisecond)
			}
			if !ready {
				return fmt.Errorf("daemon %q failed readiness check within %s", d.Name, timeout)
			}
			log.Printf("tool-agent[%s]: daemon %q is ready", a.cfg.Pod, d.Name)
		}
	}
	return nil
}

func (a *agent) runReadyCheck(readyCmd []string, extraEnv map[string]string) bool {
	ctx, cancel := context.WithTimeout(a.ctx, 2*time.Second)
	defer cancel()
	env := a.mergedEnv(extraEnv, nil)
	bin := resolveBin(readyCmd[0], env["PATH"])
	cmd := exec.CommandContext(ctx, bin, readyCmd[1:]...)
	cmd.Env = toolbus.MapToEnviron(env)
	if _, err := os.Stat(a.cfg.WorkspacePath); err == nil {
		cmd.Dir = a.cfg.WorkspacePath
	}
	return cmd.Run() == nil
}

func (a *agent) superviseDaemon(d protocol.DaemonSpec) {
	restartPolicy := d.Restart
	if restartPolicy == "" {
		restartPolicy = "on-failure"
	}
	backoff := 500 * time.Millisecond

	for {
		if a.ctx.Err() != nil {
			return
		}
		env := a.mergedEnv(d.Env, nil)
		bin := resolveBin(d.Cmd[0], env["PATH"])
		cmd := exec.Command(bin, d.Cmd[1:]...)
		cmd.Env = toolbus.MapToEnviron(env)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if _, err := os.Stat(a.cfg.WorkspacePath); err == nil {
			cmd.Dir = a.cfg.WorkspacePath
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

		if err := cmd.Start(); err != nil {
			log.Printf("tool-agent[%s]: daemon %q start failed: %v", a.cfg.Pod, d.Name, err)
			if restartPolicy == "never" {
				return
			}
			select {
			case <-a.ctx.Done():
				return
			case <-time.After(backoff):
				backoff = min(backoff*2, 5*time.Second)
				continue
			}
		}

		pid := cmd.Process.Pid
		startedAt := time.Now()
		log.Printf("tool-agent[%s]: daemon %q started (pid=%d)", a.cfg.Pod, d.Name, pid)

		waitDone := make(chan error, 1)
		go func() {
			waitDone <- cmd.Wait()
		}()

		var waitErr error
		select {
		case <-a.ctx.Done():
			_ = syscall.Kill(-pid, syscall.SIGTERM)
			select {
			case <-waitDone:
			case <-time.After(3 * time.Second):
				_ = syscall.Kill(-pid, syscall.SIGKILL)
				<-waitDone
			}
			return
		case waitErr = <-waitDone:
		}

		if a.ctx.Err() != nil {
			return
		}
		if time.Since(startedAt) >= 10*time.Second {
			backoff = 500 * time.Millisecond
		}
		log.Printf("tool-agent[%s]: daemon %q exited: %v", a.cfg.Pod, d.Name, waitErr)
		if restartPolicy == "never" || (restartPolicy == "on-failure" && waitErr == nil) {
			return
		}
		select {
		case <-a.ctx.Done():
			return
		case <-time.After(backoff):
			backoff = min(backoff*2, 5*time.Second)
		}
	}
}

func (a *agent) handleConn(conn *net.UnixConn) {
	defer conn.Close()
	a.activeExecs.Add(1)
	a.writeActivity()
	defer func() {
		a.activeExecs.Add(-1)
		a.writeActivity()
	}()

	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	var req protocol.ExecRequest
	fds, leftover, err := toolbus.RecvMsgWithFDs(conn, &req)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		if !errors.Is(err, io.EOF) {
			_ = sendControl(conn, protocol.ControlMsg{Type: "error", Message: err.Error()})
		}
		return
	}
	closePassedFDs := func() {
		for _, fd := range fds {
			_ = syscall.Close(fd)
		}
		fds = nil
	}
	defer closePassedFDs()

	// Defense-in-depth loop & max-hops check.
	chainPodID := a.cfg.Pod
	if a.cfg.BasePod != "" {
		chainPodID = a.cfg.BasePod
	}
	if err := checkChain(req.Env["TOOLBUS_CHAIN"], chainPodID, a.cfg.MaxHops); err != nil {
		_ = sendControl(conn, protocol.ControlMsg{Type: "error", Message: err.Error()})
		return
	}

	// Keep cross-arch local shim dir fresh if pod arch != harness arch.
	a.syncLocalArchShims()

	bin, args, exportEnv, exportTimeout, err := a.resolveCommand(req)
	if err != nil {
		_ = sendControl(conn, protocol.ControlMsg{Type: "error", Message: err.Error()})
		return
	}

	timeoutSec := a.cfg.ExecTimeoutSec
	if exportTimeout > 0 {
		timeoutSec = exportTimeout
	}
	if req.TimeoutSec > 0 {
		timeoutSec = req.TimeoutSec
	}

	// Re-filter forwarded env on server side for defense in depth.
	allowedClientEnv := filterMap(req.Env, a.cfg.ForwardEnv)
	childEnv := a.mergedEnv(allowedClientEnv, exportEnv)
	childEnv["TOOLBUS_CHAIN"] = appendChain(req.Env["TOOLBUS_CHAIN"], chainPodID)

	// Per-client TMPDIR isolation inside shared pods when caller did not set TMPDIR explicitly.
	clientID := strings.TrimSpace(req.ClientID)
	if clientID == "" {
		clientID = strings.TrimSpace(allowedClientEnv["TOOLBUS_CLIENT_ID"])
	}
	var ownedTmpDir string
	if clientID != "" {
		sanitized := toolbus.SanitizeClientID(clientID)
		childEnv["TOOLBUS_CLIENT_ID"] = sanitized
		if allowedClientEnv["TMPDIR"] == "" {
			tmpDir := filepath.Join("/tmp", "tooldock-"+sanitized)
			if err := os.MkdirAll(tmpDir, 0o700); err == nil {
				childEnv["TMPDIR"] = tmpDir
				ownedTmpDir = tmpDir
			}
		}
	}

	cred := a.childCredential()
	if cred != nil {
		uid, gid := int(cred.Uid), int(cred.Gid)
		homeDir := filepath.Join("/tmp", fmt.Sprintf("tooldock-home-%d", uid))
		if err := os.MkdirAll(homeDir, 0o755); err == nil {
			_ = os.Chown(homeDir, uid, gid)
			childEnv["HOME"] = homeDir
		}
		if ownedTmpDir != "" {
			_ = os.Chown(ownedTmpDir, uid, gid)
		}
	}

	resolvedBin := resolveBin(bin, childEnv["PATH"])
	cmd := exec.Command(resolvedBin, args...)
	cmd.Env = toolbus.MapToEnviron(childEnv)
	cmd.Dir = a.resolveCwd(req.Cwd)

	startTime := time.Now().UTC()
	var (
		exitCode int
		timedOut bool
		errMsg   string
	)
	if req.IsTTY {
		exitCode, timedOut, errMsg = a.execTTY(conn, cmd, req, cred, timeoutSec, leftover)
	} else {
		exitCode, timedOut, errMsg = a.execPipe(conn, cmd, fds, cred, timeoutSec, leftover)
		fds = nil // ownership transferred to execPipe
	}
	a.appendTraceEvent(req, args, startTime, exitCode, timedOut, errMsg)
}

type toolTraceRecord struct {
	Seq        int       `json:"seq"`
	TS         time.Time `json:"ts"`
	TrialID    string    `json:"trial_id,omitempty"`
	Stream     string    `json:"stream"`
	Pod        string    `json:"pod"`
	Cmd        string    `json:"cmd"`
	Args       []string  `json:"args,omitempty"`
	ExitCode   int       `json:"exit_code"`
	DurationMS int64     `json:"duration_ms"`
	TimedOut   bool      `json:"timed_out,omitempty"`
	Error      string    `json:"error,omitempty"`
}

func (a *agent) appendTraceEvent(req protocol.ExecRequest, args []string, startTime time.Time, exitCode int, timedOut bool, errMsg string) {
	if a.traceFile == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(a.traceFile), 0o755)
	f, err := os.OpenFile(a.traceFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()

	// Maintain a shared monotonic sequence counter across all pods writing to the same trace file.
	seqPath := a.traceFile + ".seq"
	seq := 1
	if raw, err := os.ReadFile(seqPath); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && n >= 0 {
			seq = n + 1
		}
	}
	_ = os.WriteFile(seqPath, []byte(strconv.Itoa(seq)), 0o644)

	podName := a.cfg.Pod
	if a.cfg.BasePod != "" {
		podName = a.cfg.BasePod
	}
	cmdName := req.Command
	if cmdName == "" && len(args) > 0 {
		cmdName = args[0]
	}
	trimmedArgs := make([]string, 0, min(len(args), 16))
	for i, arg := range args {
		if i >= 16 {
			trimmedArgs = append(trimmedArgs, fmt.Sprintf("...(+%d more)", len(args)-i))
			break
		}
		if len(arg) > 256 {
			arg = arg[:256] + "..."
		}
		trimmedArgs = append(trimmedArgs, arg)
	}
	tid := a.trialID
	if tid == "" {
		tid = strings.TrimSpace(req.ClientID)
	}
	rec := toolTraceRecord{
		Seq:        seq,
		TS:         startTime,
		TrialID:    tid,
		Stream:     "tool",
		Pod:        podName,
		Cmd:        cmdName,
		Args:       trimmedArgs,
		ExitCode:   exitCode,
		DurationMS: time.Since(startTime).Milliseconds(),
		TimedOut:   timedOut,
		Error:      errMsg,
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	line = append(line, '\n')
	_, _ = f.Write(line)
}

func (a *agent) childCredential() *syscall.Credential {
	if a.cfg.RunAsUID == nil || a.cfg.RunAsGID == nil {
		return nil
	}
	if os.Geteuid() != 0 {
		return nil
	}
	uid := *a.cfg.RunAsUID
	gid := *a.cfg.RunAsGID
	if uid < 0 || gid < 0 || (uid == 0 && gid == 0) {
		return nil
	}
	return &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
}

func (a *agent) execPipe(conn *net.UnixConn, cmd *exec.Cmd, fds []int, cred *syscall.Credential, timeoutSec int, leftover []byte) (int, bool, string) {
	if len(fds) < 3 {
		for _, fd := range fds {
			_ = syscall.Close(fd)
		}
		msg := fmt.Sprintf("expected 3 stdio fds, got %d", len(fds))
		_ = sendControl(conn, protocol.ControlMsg{Type: "error", Message: msg})
		return 1, false, msg
	}

	stdinFile := os.NewFile(uintptr(fds[0]), "stdin")
	stdoutFile := os.NewFile(uintptr(fds[1]), "stdout")
	stderrFile := os.NewFile(uintptr(fds[2]), "stderr")
	for _, extra := range fds[3:] {
		_ = syscall.Close(extra)
	}
	closeStdio := func() {
		_ = stdinFile.Close()
		_ = stdoutFile.Close()
		_ = stderrFile.Close()
	}

	cmd.Stdin = stdinFile
	cmd.Stdout = stdoutFile
	cmd.Stderr = stderrFile
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid:    true,
		Credential: cred,
	}

	if err := cmd.Start(); err != nil {
		closeStdio()
		msg := fmt.Sprintf("start %s: %v", cmd.Path, err)
		_ = sendControl(conn, protocol.ControlMsg{Type: "error", Message: msg})
		return 127, false, msg
	}
	// Child inherited its own dup of stdio fds; close parent copies immediately so EOF propagates properly.
	closeStdio()

	pid := cmd.Process.Pid
	a.trackProc(pid)
	defer a.untrackProc(pid)
	if err := sendControl(conn, protocol.ControlMsg{Type: "started", PID: pid}); err != nil {
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		_ = cmd.Wait()
		return 1, false, err.Error()
	}

	done := make(chan struct{})
	var timedOut atomic.Bool
	go a.readControlLoop(conn, leftover, pid, nil, done)
	if timeoutSec > 0 {
		go a.enforceTimeout(pid, timeoutSec, &timedOut, done)
	}

	waitErr := cmd.Wait()
	close(done)
	// Reap any orphaned background grandchildren (e.g. `sh -c "sleep 60 &"`) still holding
	// inherited stdout/stderr pipe FDs open so Harness command substitution never hangs.
	reapProcessGroup(pid)

	exitMsg := protocol.ControlMsg{
		Type: "exit",
		Code: exitCodeFromErr(waitErr),
	}
	if timedOut.Load() {
		exitMsg.Code = 124
		exitMsg.Message = fmt.Sprintf("tool-agent[%s]: command timed out after %ds", a.cfg.Pod, timeoutSec)
	}
	_ = sendControl(conn, exitMsg)
	return exitMsg.Code, timedOut.Load(), exitMsg.Message
}

func (a *agent) execTTY(conn *net.UnixConn, cmd *exec.Cmd, req protocol.ExecRequest, cred *syscall.Credential, timeoutSec int, leftover []byte) (int, bool, string) {
	rows, cols := req.Rows, req.Cols
	if rows == 0 {
		rows = 24
	}
	if cols == 0 {
		cols = 80
	}

	var ptmx *os.File
	var err error
	if cred != nil {
		var tty *os.File
		ptmx, tty, err = pty.Open()
		if err != nil {
			msg := fmt.Sprintf("pty open: %v", err)
			_ = sendControl(conn, protocol.ControlMsg{Type: "error", Message: msg})
			return 1, false, msg
		}
		_ = pty.Setsize(ptmx, &pty.Winsize{Rows: rows, Cols: cols})
		_ = os.Chown(tty.Name(), int(cred.Uid), int(cred.Gid))
		cmd.Stdin = tty
		cmd.Stdout = tty
		cmd.Stderr = tty
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Setsid:     true,
			Setctty:    true,
			Credential: cred,
		}
		if err = cmd.Start(); err != nil {
			_ = tty.Close()
			_ = ptmx.Close()
			msg := fmt.Sprintf("pty start %s: %v", cmd.Path, err)
			_ = sendControl(conn, protocol.ControlMsg{Type: "error", Message: msg})
			return 127, false, msg
		}
		_ = tty.Close()
	} else {
		ptmx, err = pty.StartWithSize(cmd, &pty.Winsize{Rows: rows, Cols: cols})
		if err != nil {
			msg := fmt.Sprintf("pty start %s: %v", cmd.Path, err)
			_ = sendControl(conn, protocol.ControlMsg{Type: "error", Message: msg})
			return 127, false, msg
		}
	}
	defer ptmx.Close()

	pid := cmd.Process.Pid
	a.trackProc(pid)
	defer a.untrackProc(pid)
	if err := toolbus.SendMsgWithFDs(conn, protocol.ControlMsg{Type: "started", PID: pid}, int(ptmx.Fd())); err != nil {
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		_ = cmd.Wait()
		return 1, false, err.Error()
	}

	done := make(chan struct{})
	var timedOut atomic.Bool
	go a.readControlLoop(conn, leftover, pid, ptmx, done)
	if timeoutSec > 0 {
		go a.enforceTimeout(pid, timeoutSec, &timedOut, done)
	}

	waitErr := cmd.Wait()
	close(done)
	reapProcessGroup(pid)

	// Wait briefly to let final PTY output flush before sending exit frame.
	time.Sleep(15 * time.Millisecond)
	exitMsg := protocol.ControlMsg{
		Type: "exit",
		Code: exitCodeFromErr(waitErr),
	}
	if timedOut.Load() {
		exitMsg.Code = 124
		exitMsg.Message = fmt.Sprintf("tool-agent[%s]: command timed out after %ds", a.cfg.Pod, timeoutSec)
	}
	_ = sendControl(conn, exitMsg)
	return exitMsg.Code, timedOut.Load(), exitMsg.Message
}

func reapProcessGroup(pid int) {
	if syscall.Kill(-pid, 0) != nil {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	for i := 0; i < 10; i++ {
		if syscall.Kill(-pid, 0) != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}

func (a *agent) enforceTimeout(pid, timeoutSec int, timedOut *atomic.Bool, done <-chan struct{}) {
	timer := time.NewTimer(time.Duration(timeoutSec) * time.Second)
	defer timer.Stop()
	select {
	case <-done:
		return
	case <-timer.C:
		timedOut.Store(true)
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		grace := time.NewTimer(2 * time.Second)
		defer grace.Stop()
		select {
		case <-done:
		case <-grace.C:
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	}
}

func (a *agent) readControlLoop(conn *net.UnixConn, leftover []byte, pid int, ptmx *os.File, done <-chan struct{}) {
	reader := io.MultiReader(bytes.NewReader(leftover), conn)
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 256*1024)
	for scanner.Scan() {
		var msg protocol.ControlMsg
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}
		switch msg.Type {
		case "signal":
			if sig := parseSignal(msg.Signal); sig != 0 {
				_ = syscall.Kill(-pid, sig)
			}
		case "resize":
			if ptmx != nil && msg.Rows > 0 && msg.Cols > 0 {
				_ = pty.Setsize(ptmx, &pty.Winsize{Rows: msg.Rows, Cols: msg.Cols})
			}
		}
	}
	// If client disconnected while child is still running, terminate the child's process group.
	select {
	case <-done:
	default:
		_ = syscall.Kill(-pid, syscall.SIGTERM)
	}
}

func (a *agent) resolveCommand(req protocol.ExecRequest) (string, []string, map[string]string, int, error) {
	if exp, ok := a.exportsByName[req.Command]; ok {
		args := make([]string, 0, len(exp.PrependArgs)+len(req.Args))
		args = append(args, exp.PrependArgs...)
		args = append(args, req.Args...)
		return exp.Bin, args, exp.Env, exp.TimeoutSec, nil
	}
	if req.RawExec {
		if req.Command == "" {
			return "", nil, nil, 0, fmt.Errorf("empty command")
		}
		return req.Command, req.Args, nil, 0, nil
	}
	return "", nil, nil, 0, fmt.Errorf("command %q is not exported by pod %q", req.Command, a.cfg.Pod)
}

func (a *agent) resolveCwd(reqCwd string) string {
	if reqCwd != "" {
		if info, err := os.Stat(reqCwd); err == nil && info.IsDir() {
			return reqCwd
		}
	}
	if info, err := os.Stat(a.cfg.WorkspacePath); err == nil && info.IsDir() {
		return a.cfg.WorkspacePath
	}
	return "/"
}

func (a *agent) mergedEnv(overlay1, overlay2 map[string]string) map[string]string {
	out := make(map[string]string, len(a.podEnv)+len(overlay1)+len(overlay2))
	for k, v := range a.podEnv {
		out[k] = v
	}
	for k, v := range overlay1 {
		out[k] = v
	}
	for k, v := range overlay2 {
		out[k] = v
	}
	return out
}

func resolveBin(bin, pathEnv string) string {
	if strings.Contains(bin, "/") {
		return bin
	}
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			continue
		}
		cand := filepath.Join(dir, bin)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return cand
		}
	}
	return bin
}

func filterMap(src map[string]string, extraPatterns []string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	patterns := make([]string, 0, len(toolbus.DefaultForwardEnvPatterns)+len(extraPatterns))
	patterns = append(patterns, toolbus.DefaultForwardEnvPatterns...)
	patterns = append(patterns, extraPatterns...)

	out := make(map[string]string)
	for k, v := range src {
		for _, p := range patterns {
			if toolbus.MatchEnvPattern(k, p) {
				out[k] = v
				break
			}
		}
	}
	return out
}

func checkChain(chainRaw, targetPod string, maxHops int) error {
	if chainRaw == "" {
		return nil
	}
	parts := strings.Split(chainRaw, ",")
	if envMax := os.Getenv("TOOLBUS_MAX_HOPS"); envMax != "" {
		if n, err := strconv.Atoi(envMax); err == nil && n > 0 {
			maxHops = n
		}
	}
	if maxHops <= 0 {
		maxHops = 8
	}
	for _, p := range parts {
		if p == targetPod {
			return fmt.Errorf("toolbus loop detected: %s -> %s", strings.Join(parts, " -> "), targetPod)
		}
	}
	if len(parts) >= maxHops {
		return fmt.Errorf("toolbus max hops (%d) exceeded: %s -> %s", maxHops, strings.Join(parts, " -> "), targetPod)
	}
	return nil
}

func appendChain(chainRaw, selfPod string) string {
	if chainRaw == "" {
		return selfPod
	}
	return chainRaw + "," + selfPod
}

func sendControl(conn *net.UnixConn, msg protocol.ControlMsg) error {
	return toolbus.SendMsgWithFDs(conn, msg)
}

func parseSignal(name string) syscall.Signal {
	switch strings.ToUpper(name) {
	case "SIGINT", "INT":
		return syscall.SIGINT
	case "SIGTERM", "TERM":
		return syscall.SIGTERM
	case "SIGHUP", "HUP":
		return syscall.SIGHUP
	case "SIGKILL", "KILL":
		return syscall.SIGKILL
	case "SIGQUIT", "QUIT":
		return syscall.SIGQUIT
	default:
		return 0
	}
}

func exitCodeFromErr(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok {
			if ws.Signaled() {
				return 128 + int(ws.Signal())
			}
			return ws.ExitStatus()
		}
		return exitErr.ExitCode()
	}
	return 127
}
