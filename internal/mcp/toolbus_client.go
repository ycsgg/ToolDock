package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tooldock/tooldock/internal/protocol"
	"github.com/tooldock/tooldock/internal/toolbus"
)

const (
	defaultSocketDir   = "/run/toolbus"
	defaultDialTimeout = 5 * time.Second
	maxCapturedOutput  = 4 * 1024 * 1024 // 4 MiB per stream
)

// ExecInput describes a single command execution request against ToolBus.
type ExecInput struct {
	Pod        string
	Command    string
	RawExec    bool
	Args       []string
	Stdin      string
	Cwd        string
	TimeoutSec int
	Env        map[string]string
}

// ExecOutput holds the captured result of a ToolBus execution.
type ExecOutput struct {
	Stdout   string
	Stderr   string
	ExitCode int
	Message  string
}

// Executor abstracts ToolBus catalog discovery and command execution.
type Executor interface {
	LoadCatalog(ctx context.Context) (*protocol.Catalog, error)
	Execute(ctx context.Context, in ExecInput) (*ExecOutput, error)
}

// ToolBusClientConfig configures a ToolBusClient.
type ToolBusClientConfig struct {
	Socket      string // Socket directory (e.g. /run/toolbus) or direct Unix socket file path
	CatalogPath string // Optional path to static/live catalog.json
	ClientID    string // Optional TOOLBUS_CLIENT_ID
	DefaultCwd  string // Optional default working directory when call omits cwd
}

// ToolBusClient executes commands directly over ToolDock's ToolBus Unix Domain Sockets.
type ToolBusClient struct {
	socketDir    string
	directSocket string
	catalogPath  string
	clientID     string
	defaultCwd   string
}

// NewToolBusClient creates a ToolBusClient from config and environment defaults.
func NewToolBusClient(cfg ToolBusClientConfig) *ToolBusClient {
	rawSocket := strings.TrimSpace(cfg.Socket)
	if rawSocket == "" {
		rawSocket = strings.TrimSpace(os.Getenv("TOOLBUS_SOCKET_DIR"))
	}
	if rawSocket == "" {
		rawSocket = defaultSocketDir
	}

	socketDir := rawSocket
	directSocket := ""
	if looksLikeSocketFile(rawSocket) {
		directSocket = rawSocket
		socketDir = filepath.Dir(rawSocket)
	}

	clientID := strings.TrimSpace(cfg.ClientID)
	if clientID == "" {
		clientID = os.Getenv("TOOLBUS_CLIENT_ID")
	}
	clientID = toolbus.SanitizeClientID(clientID)

	return &ToolBusClient{
		socketDir:    socketDir,
		directSocket: directSocket,
		catalogPath:  strings.TrimSpace(cfg.CatalogPath),
		clientID:     clientID,
		defaultCwd:   strings.TrimSpace(cfg.DefaultCwd),
	}
}

func looksLikeSocketFile(p string) bool {
	if strings.HasSuffix(p, ".sock") {
		return true
	}
	if info, err := os.Stat(p); err == nil && !info.IsDir() {
		return true
	}
	return false
}

// LoadCatalog returns the live ToolBus catalog, falling back to a configured catalog.json file.
func (c *ToolBusClient) LoadCatalog(_ context.Context) (*protocol.Catalog, error) {
	entries, err := toolbus.LoadRegistryEntries(c.socketDir)
	if err == nil {
		lazy, _ := toolbus.LoadLazyManifest(c.socketDir)
		if len(entries) > 0 || (lazy != nil && len(lazy.Pods) > 0) {
			cat, _, _ := toolbus.BuildCatalogWithLazy(entries, lazy, "first")
			cat.Pods = filterPodsForClient(cat.Pods, c.clientID)
			return &cat, nil
		}
	}

	// Fallback to explicit --catalog path, then <socketDir>/catalog.json.
	candidates := make([]string, 0, 2)
	if c.catalogPath != "" {
		candidates = append(candidates, c.catalogPath)
	}
	candidates = append(candidates, filepath.Join(c.socketDir, "catalog.json"))

	for _, p := range candidates {
		if cat, readErr := readCatalogFile(p); readErr == nil && cat != nil {
			return cat, nil
		}
	}

	return &protocol.Catalog{}, nil
}

func readCatalogFile(path string) (*protocol.Catalog, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cat protocol.Catalog
	if err := json.Unmarshal(raw, &cat); err != nil {
		return nil, err
	}
	return &cat, nil
}

// Execute runs a command on the target ToolDock Pod over its ToolBus Unix socket.
func (c *ToolBusClient) Execute(ctx context.Context, in ExecInput) (*ExecOutput, error) {
	if strings.TrimSpace(in.Command) == "" {
		return nil, fmt.Errorf("command must not be empty")
	}

	entries, _ := toolbus.LoadRegistryEntries(c.socketDir)
	lazy, _ := toolbus.LoadLazyManifest(c.socketDir)
	_, routes, _ := toolbus.BuildCatalogWithLazy(entries, lazy, "first")

	targetPod := strings.TrimSpace(in.Pod)
	if targetPod == "" {
		if p, ok := routes[in.Command]; ok {
			targetPod = p
		} else if cat, err := c.LoadCatalog(ctx); err == nil && cat != nil {
			targetPod = lookupPodInCatalog(cat, in.Command)
		}
	}

	effectivePod := targetPod
	if targetPod != "" && isExclusivePod(entries, lazy, targetPod) {
		effectivePod = toolbus.ExclusivePodID(targetPod, c.clientID)
	}

	var targetEntry *protocol.RegistryEntry
	var conn *net.UnixConn

	if effectivePod != "" {
		targetEntry = findEntry(entries, effectivePod)
		if targetEntry != nil && targetEntry.Socket != "" {
			if dialed, err := dialUnixContext(ctx, targetEntry.Socket, defaultDialTimeout); err == nil {
				conn = dialed
			}
		}
	}

	// Transparent cold-start if pod is declared lazy in broker manifest.
	if conn == nil && targetPod != "" && lazy != nil && isLazyPod(lazy, targetPod) {
		if err := wakeLazyPod(ctx, lazy.BrokerSocket, targetPod, c.clientID); err != nil {
			return nil, fmt.Errorf("cold-start pod %q: %w", targetPod, err)
		}
		entries, _ = toolbus.LoadRegistryEntries(c.socketDir)
		targetEntry = findEntry(entries, effectivePod)
		if targetEntry != nil && targetEntry.Socket != "" {
			dialed, err := dialUnixContext(ctx, targetEntry.Socket, defaultDialTimeout)
			if err != nil {
				return nil, fmt.Errorf("connect to pod %q (%s) after cold-start: %w", targetEntry.Pod, targetEntry.Socket, err)
			}
			conn = dialed
		}
	}

	// Fallback: direct pod socket in socketDir (e.g. <socketDir>/<pod>.sock).
	if conn == nil && effectivePod != "" {
		candidateSock := filepath.Join(c.socketDir, effectivePod+".sock")
		if dialed, err := dialUnixContext(ctx, candidateSock, defaultDialTimeout); err == nil {
			conn = dialed
		}
	}

	// Fallback: explicit --socket file path (single-socket mode).
	if conn == nil && c.directSocket != "" {
		dialed, err := dialUnixContext(ctx, c.directSocket, defaultDialTimeout)
		if err != nil {
			return nil, fmt.Errorf("connect to ToolBus socket %s: %w", c.directSocket, err)
		}
		conn = dialed
	}

	if conn == nil {
		if targetPod == "" {
			return nil, fmt.Errorf("command %q is not registered on ToolBus (%s)", in.Command, c.socketDir)
		}
		return nil, fmt.Errorf("pod %q is not running or unreachable on ToolBus (%s)", targetPod, c.socketDir)
	}
	defer conn.Close()

	var forwardEnvPatterns []string
	if targetEntry != nil {
		forwardEnvPatterns = targetEntry.ForwardEnv
	}

	cwd := strings.TrimSpace(in.Cwd)
	if cwd == "" {
		cwd = c.defaultCwd
	}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}

	envMap := toolbus.FilterForwardEnv(os.Environ(), forwardEnvPatterns)
	for k, v := range in.Env {
		envMap[k] = v
	}

	req := protocol.ExecRequest{
		Command:    in.Command,
		ClientID:   c.clientID,
		RawExec:    in.RawExec,
		Args:       in.Args,
		Cwd:        cwd,
		Env:        envMap,
		TimeoutSec: in.TimeoutSec,
		IsTTY:      false,
		UseFDPass:  true,
	}

	return execOverUnixConn(ctx, conn, req, in.Stdin)
}

func execOverUnixConn(ctx context.Context, conn *net.UnixConn, req protocol.ExecRequest, stdinData string) (*ExecOutput, error) {
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create stdin pipe: %w", err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		return nil, fmt.Errorf("create stdout pipe: %w", err)
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, fmt.Errorf("create stderr pipe: %w", err)
	}

	sendErr := toolbus.SendMsgWithFDs(conn, req, int(stdinR.Fd()), int(stdoutW.Fd()), int(stderrW.Fd()))
	// Close the ends passed to the remote agent immediately so EOF propagates cleanly.
	_ = stdinR.Close()
	_ = stdoutW.Close()
	_ = stderrW.Close()
	if sendErr != nil {
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stderrR.Close()
		return nil, fmt.Errorf("send ToolBus exec request: %w", sendErr)
	}

	var wg sync.WaitGroup
	wg.Add(3)

	go func() {
		defer wg.Done()
		if stdinData != "" {
			_, _ = io.WriteString(stdinW, stdinData)
		}
		_ = stdinW.Close()
	}()

	var stdoutStr, stderrStr string
	go func() {
		defer wg.Done()
		stdoutStr = readBounded(stdoutR, maxCapturedOutput)
		_ = stdoutR.Close()
	}()
	go func() {
		defer wg.Done()
		stderrStr = readBounded(stderrR, maxCapturedOutput)
		_ = stderrR.Close()
	}()

	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	var firstMsg protocol.ControlMsg
	recFDs, leftover, err := toolbus.RecvMsgWithFDs(conn, &firstMsg)
	_ = conn.SetReadDeadline(time.Time{})
	for _, fd := range recFDs {
		_ = syscall.Close(fd)
	}
	if err != nil {
		_ = conn.Close()
		wg.Wait()
		return nil, fmt.Errorf("read ToolBus start response: %w", err)
	}

	if firstMsg.Type == "error" {
		_ = conn.Close()
		wg.Wait()
		return &ExecOutput{
			Stdout:   stdoutStr,
			Stderr:   stderrStr,
			ExitCode: 126,
			Message:  firstMsg.Message,
		}, nil
	}
	if firstMsg.Type != "started" {
		_ = conn.Close()
		wg.Wait()
		return nil, fmt.Errorf("unexpected ToolBus handshake response %q", firstMsg.Type)
	}

	done := make(chan struct{})
	go func() {
		select {
		case <-done:
		case <-ctx.Done():
			_ = toolbus.SendMsgWithFDs(conn, protocol.ControlMsg{
				Type:   "signal",
				Signal: "SIGTERM",
			})
		}
	}()

	reader := io.MultiReader(bytes.NewReader(leftover), conn)
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 256*1024)

	exitCode := 126
	exitMsg := ""
	gotTerminal := false

	for scanner.Scan() {
		var msg protocol.ControlMsg
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}
		switch msg.Type {
		case "exit":
			exitCode = msg.Code
			exitMsg = msg.Message
			gotTerminal = true
		case "error":
			exitCode = 126
			exitMsg = msg.Message
			gotTerminal = true
		}
		if gotTerminal {
			break
		}
	}

	close(done)
	_ = conn.Close()
	wg.Wait()

	if !gotTerminal && ctx.Err() != nil {
		return nil, ctx.Err()
	}

	return &ExecOutput{
		Stdout:   stdoutStr,
		Stderr:   stderrStr,
		ExitCode: exitCode,
		Message:  exitMsg,
	}, nil
}

func readBounded(r io.Reader, limit int64) string {
	lr := &io.LimitedReader{R: r, N: limit + 1}
	data, _ := io.ReadAll(lr)
	// Drain any remaining bytes so the remote writer never blocks on a full pipe buffer.
	if int64(len(data)) > limit {
		_, _ = io.Copy(io.Discard, r)
		return string(data[:limit]) + "\n[output truncated]"
	}
	return string(data)
}

func dialUnixContext(ctx context.Context, socketPath string, timeout time.Duration) (*net.UnixConn, error) {
	d := net.Dialer{Timeout: timeout}
	c, err := d.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return nil, err
	}
	uc, ok := c.(*net.UnixConn)
	if !ok {
		_ = c.Close()
		return nil, fmt.Errorf("unexpected connection type for %s", socketPath)
	}
	return uc, nil
}

func wakeLazyPod(ctx context.Context, brokerSocket, targetPod, clientID string) error {
	conn, err := dialUnixContext(ctx, brokerSocket, defaultDialTimeout)
	if err != nil {
		return fmt.Errorf("dial broker %s: %w", brokerSocket, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(45 * time.Second))

	devNullIn, err := os.OpenFile(os.DevNull, os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer devNullIn.Close()
	devNullOut, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer devNullOut.Close()
	devNullErr, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer devNullErr.Close()

	req := protocol.ExecRequest{
		Command:   "tooldock-mount",
		ClientID:  clientID,
		Args:      []string{"--quiet", "--no-lease", targetPod},
		UseFDPass: true,
	}
	if err := toolbus.SendMsgWithFDs(conn, req, int(devNullIn.Fd()), int(devNullOut.Fd()), int(devNullErr.Fd())); err != nil {
		return fmt.Errorf("send broker mount request: %w", err)
	}

	var first protocol.ControlMsg
	recFDs, leftover, err := toolbus.RecvMsgWithFDs(conn, &first)
	for _, fd := range recFDs {
		_ = syscall.Close(fd)
	}
	if err != nil {
		return fmt.Errorf("read broker response: %w", err)
	}
	if first.Type == "error" {
		return errors.New(first.Message)
	}

	reader := io.MultiReader(bytes.NewReader(leftover), conn)
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 256*1024)
	for scanner.Scan() {
		var msg protocol.ControlMsg
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}
		switch msg.Type {
		case "exit":
			if msg.Code != 0 {
				return fmt.Errorf("broker mount exited with code %d", msg.Code)
			}
			return nil
		case "error":
			return errors.New(msg.Message)
		}
	}
	return fmt.Errorf("broker closed connection before mount completed")
}

func lookupPodInCatalog(cat *protocol.Catalog, command string) string {
	for _, t := range cat.Tools {
		if t.Name == command && t.Pod != "" {
			return t.Pod
		}
	}
	for _, p := range cat.Pods {
		for _, exp := range p.Exports {
			if exp.Name == command {
				if exp.Pod != "" {
					return exp.Pod
				}
				return p.Pod
			}
		}
	}
	return ""
}

func findEntry(entries []protocol.RegistryEntry, pod string) *protocol.RegistryEntry {
	for i := range entries {
		if entries[i].Pod == pod {
			return &entries[i]
		}
	}
	return nil
}

func isLazyPod(m *protocol.LazyManifest, pod string) bool {
	for _, p := range m.Pods {
		if p.Pod == pod {
			return true
		}
	}
	return false
}

func isExclusivePod(entries []protocol.RegistryEntry, m *protocol.LazyManifest, pod string) bool {
	if m != nil {
		for _, p := range m.Pods {
			if p.Pod == pod && p.Sharing == "exclusive" {
				return true
			}
		}
	}
	for _, e := range entries {
		if (e.BasePod == pod || e.Pod == pod) && e.Sharing == "exclusive" {
			return true
		}
	}
	return false
}

func filterPodsForClient(pods []protocol.RegistryEntry, clientID string) []protocol.RegistryEntry {
	ownExclusiveRunning := make(map[string]bool)
	for _, p := range pods {
		if p.ClientID == clientID && p.BasePod != "" {
			ownExclusiveRunning[p.BasePod] = true
		}
	}
	var out []protocol.RegistryEntry
	for _, p := range pods {
		if p.ClientID != "" && p.ClientID != clientID {
			continue
		}
		if p.Status == "lazy" && p.Sharing == "exclusive" && ownExclusiveRunning[p.Pod] {
			continue
		}
		out = append(out, p)
	}
	return out
}
