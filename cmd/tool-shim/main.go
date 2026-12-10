package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/tooldock/tooldock/internal/protocol"
	"github.com/tooldock/tooldock/internal/toolbus"
)

func main() {
	os.Exit(run())
}

func run() int {
	socketDir := os.Getenv("TOOLBUS_SOCKET_DIR")
	if socketDir == "" {
		socketDir = "/run/toolbus"
	}
	clientID := toolbus.SanitizeClientID(os.Getenv("TOOLBUS_CLIENT_ID"))

	invoked := filepath.Base(os.Args[0])
	args := os.Args[1:]

	entries, err := toolbus.LoadRegistryEntries(socketDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tool-shim: load registry from %s: %v\n", socketDir, err)
		return 126
	}
	lazy, _ := toolbus.LoadLazyManifest(socketDir)

	var targetPod string
	var cmdName string
	var cmdArgs []string
	var rawExec bool
	timeoutSec := parseTimeoutEnv(os.Getenv("TOOLBUS_EXEC_TIMEOUT"))

	if invoked == "toolrun" || invoked == "tool-shim" {
		// Parse optional leading --timeout <dur|sec> flag before <pod> <cmd>
		for len(args) >= 2 && (args[0] == "--timeout" || args[0] == "-t") {
			t := parseTimeoutEnv(args[1])
			if t <= 0 {
				fmt.Fprintf(os.Stderr, "toolrun: invalid timeout %q (expected seconds or Go duration like 10s)\n", args[1])
				return 2
			}
			timeoutSec = t
			args = args[2:]
		}
		if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
			printUsage()
			return 0
		}
		if args[0] == "--list" {
			cat, _, _ := toolbus.BuildCatalogWithLazy(entries, lazy, "first")
			printList(filterPodsForClient(cat.Pods, clientID))
			return 0
		}
		if args[0] == "--catalog" {
			cat, _, _ := toolbus.BuildCatalogWithLazy(entries, lazy, "first")
			cat.Pods = filterPodsForClient(cat.Pods, clientID)
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(cat)
			return 0
		}
		if len(args) < 2 {
			fmt.Fprintf(os.Stderr, "toolrun: expected [--timeout 10s] <pod> <command> [args...]\n")
			return 2
		}
		targetPod = args[0]
		cmdName = args[1]
		cmdArgs = args[2:]
		rawExec = true
	} else {
		_, routes, _ := toolbus.BuildCatalogWithLazy(entries, lazy, "first")
		pod, ok := routes[invoked]
		if !ok {
			fmt.Fprintf(os.Stderr, "tool-shim: command %q is not currently registered on ToolBus (%s)\n", invoked, socketDir)
			return 127
		}
		targetPod = pod
		cmdName = invoked
		cmdArgs = args
		rawExec = false
	}

	// Determine effective runtime pod ID (per-client instance when sharing == "exclusive").
	effectivePod := targetPod
	if isExclusivePod(entries, lazy, targetPod) {
		effectivePod = toolbus.ExclusivePodID(targetPod, clientID)
	}

	// Client-side loop & hop-limit check before dialing or waking a lazy pod.
	targetEntry := findEntry(entries, effectivePod)
	maxHops := 8
	if targetEntry != nil && targetEntry.MaxHops > 0 {
		maxHops = targetEntry.MaxHops
	}
	if err := checkClientChain(targetPod, maxHops); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 125
	}

	// Fast warm path: dial existing socket directly (1 syscall, zero extra probe).
	// Cold / self-healing path: if pod is not running or socket is dead (e.g. SIGKILL / just idle-reaped)
	// and targetPod is lazy, wake/heal via broker.sock once and then direct-dial.
	var conn *net.UnixConn
	if targetEntry != nil {
		if c, err := dialUnixTimeout(targetEntry.Socket, 5*time.Second); err == nil {
			conn = c
		}
	}

	if conn == nil && lazy != nil && isLazyPod(lazy, targetPod) {
		if err := wakeLazyPod(lazy.BrokerSocket, targetPod, clientID); err != nil {
			fmt.Fprintf(os.Stderr, "tool-shim: cold-start pod %q failed: %v\n", targetPod, err)
			return 126
		}
		entries, err = toolbus.LoadRegistryEntries(socketDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "tool-shim: reload registry after cold-start: %v\n", err)
			return 126
		}
		targetEntry = findEntry(entries, effectivePod)
		if targetEntry != nil {
			if c, err := dialUnixTimeout(targetEntry.Socket, 5*time.Second); err == nil {
				conn = c
			} else {
				fmt.Fprintf(os.Stderr, "tool-shim: connect to pod %q (%s) after cold-start: %v\n", targetEntry.Pod, targetEntry.Socket, err)
				return 126
			}
		}
	}

	if targetEntry == nil {
		fmt.Fprintf(os.Stderr, "tool-shim: pod %q is not running or not registered in %s\n", targetPod, socketDir)
		return 127
	}
	if conn == nil {
		fmt.Fprintf(os.Stderr, "tool-shim: pod %q (%s) is unreachable (crashed or stopped)\n", targetEntry.Pod, targetEntry.Socket)
		return 126
	}
	defer conn.Close()

	return execRemoteConn(conn, targetEntry, clientID, cmdName, cmdArgs, rawExec, timeoutSec)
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

// filterPodsForClient hides other clients' private exclusive instances and deduplicates
// the lazy template entry when the current client's own exclusive instance is already running.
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

func dialUnixTimeout(socketPath string, timeout time.Duration) (*net.UnixConn, error) {
	c, err := net.DialTimeout("unix", socketPath, timeout)
	if err != nil {
		return nil, err
	}
	uc, ok := c.(*net.UnixConn)
	if !ok {
		_ = c.Close()
		return nil, fmt.Errorf("unexpected conn type for %s", socketPath)
	}
	return uc, nil
}

// wakeLazyPod asks tool-broker to mount targetPod quietly (stdout -> /dev/null so pipelines stay clean).
// Respects SIGINT/SIGTERM and a 45s bounded deadline so a hung broker never freezes the caller.
func wakeLazyPod(brokerSocket, targetPod, clientID string) error {
	conn, err := dialUnixTimeout(brokerSocket, 5*time.Second)
	if err != nil {
		return fmt.Errorf("dial broker %s: %w", brokerSocket, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(60 * time.Second))

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	stopSig := make(chan struct{})
	defer close(stopSig)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-stopSig:
		case <-sigCh:
			_ = conn.Close()
		}
	}()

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

	req := protocol.ExecRequest{
		Command:   "tooldock-mount",
		ClientID:  clientID,
		Args:      []string{"--quiet", "--no-lease", targetPod},
		UseFDPass: true,
	}
	if err := toolbus.SendMsgWithFDs(conn, req, int(devNullIn.Fd()), int(devNullOut.Fd()), int(os.Stderr.Fd())); err != nil {
		return fmt.Errorf("send mount request: %w", err)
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
		return fmt.Errorf("%s", first.Message)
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
			return fmt.Errorf("%s", msg.Message)
		}
	}
	return fmt.Errorf("broker closed connection before mount completed")
}

func execRemoteConn(conn *net.UnixConn, entry *protocol.RegistryEntry, clientID, cmdName string, cmdArgs []string, rawExec bool, timeoutSec int) int {
	cwd, _ := os.Getwd()
	isTTY := term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))

	req := protocol.ExecRequest{
		Command:    cmdName,
		ClientID:   clientID,
		RawExec:    rawExec,
		Args:       cmdArgs,
		Cwd:        cwd,
		Env:        toolbus.FilterForwardEnv(os.Environ(), entry.ForwardEnv),
		TimeoutSec: timeoutSec,
		IsTTY:      isTTY,
		UseFDPass:  !isTTY,
	}

	if isTTY {
		if cols, rows, err := term.GetSize(int(os.Stdin.Fd())); err == nil {
			req.Cols = uint16(cols)
			req.Rows = uint16(rows)
		}
		if err := toolbus.SendMsgWithFDs(conn, req); err != nil {
			fmt.Fprintf(os.Stderr, "tool-shim: send tty request: %v\n", err)
			return 126
		}
	} else {
		fds, cleanup := validStdioFDs()
		err := toolbus.SendMsgWithFDs(conn, req, fds...)
		cleanup()
		if err != nil {
			fmt.Fprintf(os.Stderr, "tool-shim: send fd-pass request: %v\n", err)
			return 126
		}
	}

	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	var firstMsg protocol.ControlMsg
	recFDs, leftover, err := toolbus.RecvMsgWithFDs(conn, &firstMsg)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "tool-shim: read start response: %v\n", err)
		return 126
	}

	if firstMsg.Type == "error" {
		for _, fd := range recFDs {
			_ = syscall.Close(fd)
		}
		fmt.Fprintf(os.Stderr, "tool-shim[%s]: %s\n", entry.Pod, firstMsg.Message)
		return 126
	}
	if firstMsg.Type != "started" {
		for _, fd := range recFDs {
			_ = syscall.Close(fd)
		}
		fmt.Fprintf(os.Stderr, "tool-shim[%s]: unexpected response %q\n", entry.Pod, firstMsg.Type)
		return 126
	}

	// Forward termination / interrupt signals to remote process group.
	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	stopSig := make(chan struct{})
	defer close(stopSig)
	defer signal.Stop(sigCh)

	go func() {
		for {
			select {
			case <-stopSig:
				return
			case sig := <-sigCh:
				_ = toolbus.SendMsgWithFDs(conn, protocol.ControlMsg{
					Type:   "signal",
					Signal: signalName(sig),
				})
			}
		}
	}()

	// If TTY mode, attach local terminal raw mode to the received PTY master fd.
	var ptyDone chan struct{}
	if isTTY {
		if len(recFDs) < 1 {
			fmt.Fprintf(os.Stderr, "tool-shim[%s]: missing pty master fd\n", entry.Pod)
			return 126
		}
		ptmx := os.NewFile(uintptr(recFDs[0]), "pty-master")
		for _, extra := range recFDs[1:] {
			_ = syscall.Close(extra)
		}

		oldState, err := term.MakeRaw(int(os.Stdin.Fd()))
		if err == nil {
			defer func() { _ = term.Restore(int(os.Stdin.Fd()), oldState) }()
		}

		winchCh := make(chan os.Signal, 2)
		signal.Notify(winchCh, syscall.SIGWINCH)
		defer signal.Stop(winchCh)
		go func() {
			for {
				select {
				case <-stopSig:
					return
				case <-winchCh:
					if cols, rows, err := term.GetSize(int(os.Stdin.Fd())); err == nil {
						_ = toolbus.SendMsgWithFDs(conn, protocol.ControlMsg{
							Type: "resize",
							Cols: uint16(cols),
							Rows: uint16(rows),
						})
					}
				}
			}
		}()

		go func() {
			_, _ = io.Copy(ptmx, os.Stdin)
		}()
		ptyDone = make(chan struct{})
		go func() {
			defer close(ptyDone)
			_, _ = io.Copy(os.Stdout, ptmx)
			_ = ptmx.Close()
		}()
	} else {
		for _, fd := range recFDs {
			_ = syscall.Close(fd)
		}
	}

	// Read control stream until exit or error.
	reader := io.MultiReader(bytes.NewReader(leftover), conn)
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 256*1024)
	exitCode := 126
	for scanner.Scan() {
		var msg protocol.ControlMsg
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}
		switch msg.Type {
		case "exit":
			exitCode = msg.Code
			if ptyDone != nil {
				select {
				case <-ptyDone:
				case <-time.After(300 * time.Millisecond):
				}
			}
			if msg.Message != "" {
				fmt.Fprintf(os.Stderr, "%s\n", msg.Message)
			}
			return exitCode
		case "error":
			fmt.Fprintf(os.Stderr, "tool-shim[%s]: %s\n", entry.Pod, msg.Message)
			return 126
		}
	}

	if ptyDone != nil {
		<-ptyDone
	}
	return exitCode
}

func validStdioFDs() ([]int, func()) {
	fds := []int{int(os.Stdin.Fd()), int(os.Stdout.Fd()), int(os.Stderr.Fd())}
	var opened []*os.File
	for i, fd := range fds {
		var st syscall.Stat_t
		if err := syscall.Fstat(fd, &st); err != nil {
			flag := os.O_RDONLY
			if i > 0 {
				flag = os.O_WRONLY
			}
			if devNull, err := os.OpenFile(os.DevNull, flag, 0); err == nil {
				fds[i] = int(devNull.Fd())
				opened = append(opened, devNull)
			}
		}
	}
	return fds, func() {
		for _, f := range opened {
			_ = f.Close()
		}
	}
}

func checkClientChain(targetPod string, podMaxHops int) error {
	chainRaw := os.Getenv("TOOLBUS_CHAIN")
	if chainRaw == "" {
		return nil
	}
	maxHops := podMaxHops
	if envMax := os.Getenv("TOOLBUS_MAX_HOPS"); envMax != "" {
		if n, err := strconv.Atoi(envMax); err == nil && n > 0 {
			maxHops = n
		}
	}
	if maxHops <= 0 {
		maxHops = 8
	}
	parts := strings.Split(chainRaw, ",")
	for _, p := range parts {
		if p == targetPod {
			return fmt.Errorf("toolbus: loop detected: %s -> %s", strings.Join(parts, " -> "), targetPod)
		}
	}
	if len(parts) >= maxHops {
		return fmt.Errorf("toolbus: max hops (%d) exceeded: %s -> %s", maxHops, strings.Join(parts, " -> "), targetPod)
	}
	return nil
}

func signalName(sig os.Signal) string {
	switch sig {
	case syscall.SIGINT:
		return "SIGINT"
	case syscall.SIGTERM:
		return "SIGTERM"
	case syscall.SIGHUP:
		return "SIGHUP"
	case syscall.SIGQUIT:
		return "SIGQUIT"
	default:
		return "SIGTERM"
	}
}

func parseTimeoutEnv(raw string) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return n
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		sec := int(d.Seconds())
		if sec <= 0 {
			sec = 1
		}
		return sec
	}
	return 0
}

func printUsage() {
	fmt.Print(`toolrun - ToolDock transparent cross-container runner

Usage:
  toolrun [--timeout 10s] <pod> <command> [args...]   Run command inside a specific ToolDock pod
  toolrun --list                                      List active/lazy pods and exported tools
  toolrun --catalog                                   Print live ToolBus catalog JSON
`)
}

func printList(entries []protocol.RegistryEntry) {
	if len(entries) == 0 {
		fmt.Println("(no active ToolDock pods registered)")
		return
	}
	for _, e := range entries {
		status := e.Status
		if status == "" {
			status = "running"
		}
		fmt.Printf("pod %-14s [%-7s] (%s)\n", e.Pod, status, e.Platform)
		for _, exp := range e.Exports {
			if exp.Summary != "" {
				fmt.Printf("  - %-18s %s\n", exp.Name, exp.Summary)
			} else {
				fmt.Printf("  - %s\n", exp.Name)
			}
		}
	}
}
