package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/tooldock/tooldock/internal/protocol"
	"github.com/tooldock/tooldock/internal/toolbus"
)

type mockExecutor struct {
	catalog *protocol.Catalog
	execFn  func(ctx context.Context, in ExecInput) (*ExecOutput, error)
}

func (m *mockExecutor) LoadCatalog(_ context.Context) (*protocol.Catalog, error) {
	if m.catalog == nil {
		return &protocol.Catalog{}, nil
	}
	return m.catalog, nil
}

func (m *mockExecutor) Execute(ctx context.Context, in ExecInput) (*ExecOutput, error) {
	if m.execFn != nil {
		return m.execFn(ctx, in)
	}
	return &ExecOutput{Stdout: "ok", ExitCode: 0}, nil
}

func TestStdioLifecycleAndTools(t *testing.T) {
	var captured ExecInput
	exec := &mockExecutor{
		catalog: &protocol.Catalog{
			Tools: []protocol.CatalogExport{
				{Name: "jq", Pod: "data", Summary: "JSON processor"},
				{Name: "rg", Pod: "search", Summary: "Fast ripgrep search"},
			},
		},
		execFn: func(_ context.Context, in ExecInput) (*ExecOutput, error) {
			captured = in
			if in.Command == "rg" && len(in.Args) > 0 && in.Args[0] == "--fail" {
				return &ExecOutput{Stderr: "pattern not found", ExitCode: 1}, nil
			}
			return &ExecOutput{Stdout: `{"ok":true}` + "\n", ExitCode: 0}, nil
		},
	}

	srv := NewServer(exec, ServerOptions{})

	inputLines := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","clientInfo":{"name":"test-client","version":"1.0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"jq","arguments":{"args":[".ok"],"stdin":"{\"ok\":true}","cwd":"/workspace","timeout_sec":15}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"rg","arguments":{"args":["--fail"]}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"does_not_exist","arguments":{}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := srv.ServeStdio(context.Background(), strings.NewReader(inputLines), &out); err != nil {
		t.Fatalf("ServeStdio: %v", err)
	}

	var resps []RPCResponse
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		var r RPCResponse
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("unmarshal response line %q: %v", sc.Text(), err)
		}
		resps = append(resps, r)
	}
	// Notification produces no response, so 6 responses total.
	if len(resps) != 6 {
		t.Fatalf("expected 6 responses, got %d (%s)", len(resps), out.String())
	}

	// 1. initialize
	initRes, ok := resps[0].Result.(map[string]any)
	if !ok || initRes["protocolVersion"] != "2025-03-26" {
		t.Fatalf("unexpected initialize result: %+v", resps[0])
	}
	infoMap, _ := initRes["serverInfo"].(map[string]any)
	if infoMap["name"] != DefaultServerName {
		t.Fatalf("unexpected serverInfo: %+v", infoMap)
	}

	// 2. ping
	if resps[1].Error != nil {
		t.Fatalf("ping failed: %+v", resps[1].Error)
	}

	// 3. tools/list
	listBytes, _ := json.Marshal(resps[2].Result)
	var listPayload struct {
		Tools []ToolDefinition `json:"tools"`
	}
	if err := json.Unmarshal(listBytes, &listPayload); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	if len(listPayload.Tools) != 2 || listPayload.Tools[0].Name != "jq" || listPayload.Tools[1].Name != "rg" {
		t.Fatalf("unexpected tools list: %+v", listPayload.Tools)
	}

	// 4. tools/call success
	callOKBytes, _ := json.Marshal(resps[3].Result)
	var callOK ToolCallResult
	if err := json.Unmarshal(callOKBytes, &callOK); err != nil {
		t.Fatalf("decode tools/call ok: %v", err)
	}
	if callOK.IsError || len(callOK.Content) != 1 || !strings.Contains(callOK.Content[0].Text, `{"ok":true}`) {
		t.Fatalf("unexpected tools/call ok result: %+v", callOK)
	}
	// Check arguments were passed properly (captured got overwritten by call 5, verify call 5 below).

	// 5. tools/call non-zero exit -> isError=true
	callErrBytes, _ := json.Marshal(resps[4].Result)
	var callErr ToolCallResult
	if err := json.Unmarshal(callErrBytes, &callErr); err != nil {
		t.Fatalf("decode tools/call err: %v", err)
	}
	if !callErr.IsError || len(callErr.Content) != 1 || !strings.Contains(callErr.Content[0].Text, "pattern not found") {
		t.Fatalf("expected isError=true with stderr text, got %+v", callErr)
	}
	if captured.Pod != "search" || captured.Command != "rg" {
		t.Fatalf("expected pod=search command=rg, got %+v", captured)
	}

	// 6. unknown tool -> JSON-RPC -32602
	if resps[5].Error == nil || resps[5].Error.Code != ErrCodeInvalidParams {
		t.Fatalf("expected invalid params error for unknown tool, got %+v", resps[5])
	}
}

func TestEmptyCatalogExposesGenericRunToolAndPrefix(t *testing.T) {
	var got ExecInput
	exec := &mockExecutor{
		catalog: &protocol.Catalog{},
		execFn: func(_ context.Context, in ExecInput) (*ExecOutput, error) {
			got = in
			return &ExecOutput{Stdout: "hello world", ExitCode: 0}, nil
		},
	}

	srv := NewServer(exec, ServerOptions{ToolPrefix: "td_"})

	listResp := srv.HandleRequest(context.Background(), &RPCRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`"list-1"`),
		Method:  "tools/list",
	})
	raw, _ := json.Marshal(listResp.Result)
	var listPayload struct {
		Tools []ToolDefinition `json:"tools"`
	}
	_ = json.Unmarshal(raw, &listPayload)
	if len(listPayload.Tools) != 1 || listPayload.Tools[0].Name != "td_tooldock_run" {
		t.Fatalf("expected fallback td_tooldock_run tool, got %+v", listPayload.Tools)
	}

	callResp := srv.HandleRequest(context.Background(), &RPCRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`"call-1"`),
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"td_tooldock_run","arguments":{"pod":"alpha","command":"echo","args":["hello","world"]}}`),
	})
	if callResp.Error != nil {
		t.Fatalf("unexpected error: %+v", callResp.Error)
	}
	if !got.RawExec || got.Pod != "alpha" || got.Command != "echo" || len(got.Args) != 2 {
		t.Fatalf("unexpected exec input: %+v", got)
	}
}

func TestStreamableHTTPTransport(t *testing.T) {
	exec := &mockExecutor{
		catalog: &protocol.Catalog{
			Tools: []protocol.CatalogExport{
				{Name: "alpha-echo", Pod: "alpha", Summary: "Echo text"},
			},
		},
		execFn: func(_ context.Context, in ExecInput) (*ExecOutput, error) {
			return &ExecOutput{Stdout: strings.Join(in.Args, " "), ExitCode: 0}, nil
		},
	}
	srv := NewServer(exec, ServerOptions{})
	ts := httptest.NewServer(srv.HTTPHandler("/mcp"))
	defer ts.Close()

	// Health check
	hResp, err := http.Get(ts.URL + "/healthz")
	if err != nil || hResp.StatusCode != http.StatusOK {
		t.Fatalf("healthz failed: status=%v err=%v", hResp, err)
	}
	_ = hResp.Body.Close()

	// Initialize
	postJSON := func(body string) (*http.Response, []byte) {
		t.Helper()
		resp, err := http.Post(ts.URL+"/mcp", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatalf("POST /mcp: %v", err)
		}
		data, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp, data
	}

	r1, b1 := postJSON(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`)
	if r1.StatusCode != http.StatusOK || !strings.Contains(string(b1), DefaultServerName) {
		t.Fatalf("unexpected initialize HTTP response: %d %s", r1.StatusCode, string(b1))
	}

	// Notification returns 202 Accepted
	r2, b2 := postJSON(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if r2.StatusCode != http.StatusAccepted || len(b2) != 0 {
		t.Fatalf("expected 202 Accepted for notification, got %d %q", r2.StatusCode, string(b2))
	}

	// tools/list
	r3, b3 := postJSON(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if r3.StatusCode != http.StatusOK || !strings.Contains(string(b3), "alpha-echo") {
		t.Fatalf("unexpected tools/list HTTP response: %d %s", r3.StatusCode, string(b3))
	}

	// tools/call
	r4, b4 := postJSON(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"alpha-echo","arguments":{"args":["hello","mcp"]}}}`)
	if r4.StatusCode != http.StatusOK || !strings.Contains(string(b4), "hello mcp") {
		t.Fatalf("unexpected tools/call HTTP response: %d %s", r4.StatusCode, string(b4))
	}
}

func TestToolBusClientOverMockUnixSocket(t *testing.T) {
	// Use /tmp short dir so macOS/Linux Unix socket path stays under 104 bytes.
	tmpDir, err := os.MkdirTemp("/tmp", "td-mcp-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	sockPath := filepath.Join(tmpDir, "alpha.sock")
	regDir := filepath.Join(tmpDir, "registry")
	if err := os.MkdirAll(regDir, 0o755); err != nil {
		t.Fatal(err)
	}

	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	// Write registry entry pointing to our mock ToolBus Unix socket.
	regEntry := protocol.RegistryEntry{
		Pod:      "alpha",
		Platform: "linux/arm64",
		Status:   "running",
		Socket:   sockPath,
		Exports: []protocol.CatalogExport{
			{Name: "upper", Pod: "alpha", Summary: "Uppercase stdin and args"},
		},
	}
	regBytes, _ := json.Marshal(regEntry)
	if err := os.WriteFile(filepath.Join(regDir, "alpha.json"), regBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// Mock ToolBus agent accepting SCM_RIGHTS stdio FDs and replying with started + exit.
	go func() {
		for {
			conn, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			go func(c *net.UnixConn) {
				defer c.Close()
				var req protocol.ExecRequest
				fds, _, err := toolbus.RecvMsgWithFDs(c, &req)
				if err != nil {
					return
				}
				if len(fds) < 3 {
					for _, fd := range fds {
						_ = syscall.Close(fd)
					}
					_ = toolbus.SendMsgWithFDs(c, protocol.ControlMsg{Type: "error", Message: "missing stdio fds"})
					return
				}
				stdinF := os.NewFile(uintptr(fds[0]), "stdin")
				stdoutF := os.NewFile(uintptr(fds[1]), "stdout")
				stderrF := os.NewFile(uintptr(fds[2]), "stderr")

				_ = toolbus.SendMsgWithFDs(c, protocol.ControlMsg{Type: "started", PID: 1234})

				inBytes, _ := io.ReadAll(stdinF)
				_ = stdinF.Close()

				if len(req.Args) > 0 && req.Args[0] == "--err" {
					_, _ = io.WriteString(stderrF, "bad flag\n")
					_ = stdoutF.Close()
					_ = stderrF.Close()
					_ = toolbus.SendMsgWithFDs(c, protocol.ControlMsg{Type: "exit", Code: 2})
					return
				}

				outText := strings.ToUpper(string(inBytes)) + " " + strings.Join(req.Args, ",")
				_, _ = io.WriteString(stdoutF, strings.TrimSpace(outText)+"\n")
				_ = stdoutF.Close()
				_ = stderrF.Close()
				_ = toolbus.SendMsgWithFDs(c, protocol.ControlMsg{Type: "exit", Code: 0})
			}(conn)
		}
	}()

	client := NewToolBusClient(ToolBusClientConfig{
		Socket:   tmpDir,
		ClientID: "test-client",
	})
	srv := NewServer(client, ServerOptions{})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Verify tools/list discovers "upper" from live registry.
	listResp := srv.HandleRequest(ctx, &RPCRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage("1"),
		Method:  "tools/list",
	})
	listJSON, _ := json.Marshal(listResp.Result)
	if !strings.Contains(string(listJSON), `"name":"upper"`) {
		t.Fatalf("expected 'upper' tool from live registry, got %s", string(listJSON))
	}

	// Execute "upper" with stdin + args over real Unix socket SCM_RIGHTS.
	callResp := srv.HandleRequest(ctx, &RPCRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage("2"),
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"upper","arguments":{"args":["arg1"],"stdin":"hello"}}`),
	})
	resBytes, _ := json.Marshal(callResp.Result)
	var callRes ToolCallResult
	_ = json.Unmarshal(resBytes, &callRes)
	if callRes.IsError || len(callRes.Content) != 1 || strings.TrimSpace(callRes.Content[0].Text) != "HELLO arg1" {
		t.Fatalf("unexpected ToolBus exec result: %+v", callRes)
	}

	// Execute failing invocation -> isError=true + stderr captured.
	errResp := srv.HandleRequest(ctx, &RPCRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage("3"),
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"upper","arguments":{"args":["--err"]}}`),
	})
	errBytes, _ := json.Marshal(errResp.Result)
	var errRes ToolCallResult
	_ = json.Unmarshal(errBytes, &errRes)
	if !errRes.IsError || len(errRes.Content) != 1 || !strings.Contains(errRes.Content[0].Text, "bad flag") {
		t.Fatalf("expected error result with stderr, got %+v", errRes)
	}
}

func TestParseHTTPListenTarget(t *testing.T) {
	addr, path, err := ParseHTTPListenTarget("127.0.0.1:8787/mcp")
	if err != nil || addr != "127.0.0.1:8787" || path != "/mcp" {
		t.Fatalf("got (%q, %q, %v)", addr, path, err)
	}
	addr, path, err = ParseHTTPListenTarget("127.0.0.1:9000")
	if err != nil || addr != "127.0.0.1:9000" || path != "/mcp" {
		t.Fatalf("got (%q, %q, %v)", addr, path, err)
	}
}

func TestToolBusClientDirectSocketAndStaticCatalog(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "td-mcp-direct-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	sockPath := filepath.Join(tmpDir, "toolbus.sock")
	catalogPath := filepath.Join(tmpDir, "catalog.json")

	cat := protocol.Catalog{
		Tools: []protocol.CatalogExport{
			{Name: "mytool", Pod: "worker", Summary: "Static catalog tool"},
		},
	}
	catBytes, _ := json.Marshal(cat)
	if err := os.WriteFile(catalogPath, catBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.AcceptUnix()
		if err != nil {
			return
		}
		defer conn.Close()
		var req protocol.ExecRequest
		fds, _, err := toolbus.RecvMsgWithFDs(conn, &req)
		if err != nil || len(fds) < 3 {
			return
		}
		stdinF := os.NewFile(uintptr(fds[0]), "stdin")
		stdoutF := os.NewFile(uintptr(fds[1]), "stdout")
		stderrF := os.NewFile(uintptr(fds[2]), "stderr")
		_ = toolbus.SendMsgWithFDs(conn, protocol.ControlMsg{Type: "started", PID: 42})
		_ = stdinF.Close()
		_, _ = io.WriteString(stdoutF, "direct:"+req.Command+":"+strings.Join(req.Args, ","))
		_ = stdoutF.Close()
		_ = stderrF.Close()
		_ = toolbus.SendMsgWithFDs(conn, protocol.ControlMsg{Type: "exit", Code: 0})
	}()

	client := NewToolBusClient(ToolBusClientConfig{
		Socket:      sockPath,
		CatalogPath: catalogPath,
	})
	srv := NewServer(client, ServerOptions{})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	listResp := srv.HandleRequest(ctx, &RPCRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage("1"),
		Method:  "tools/list",
	})
	listBytes, _ := json.Marshal(listResp.Result)
	if !strings.Contains(string(listBytes), `"name":"mytool"`) {
		t.Fatalf("expected mytool from static catalog.json, got %s", string(listBytes))
	}

	callResp := srv.HandleRequest(ctx, &RPCRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage("2"),
		Method:  "tools/call",
		Params:  json.RawMessage(`{"name":"mytool","arguments":{"args":["a","b"]}}`),
	})
	resBytes, _ := json.Marshal(callResp.Result)
	var callRes ToolCallResult
	_ = json.Unmarshal(resBytes, &callRes)
	if callRes.IsError || len(callRes.Content) != 1 || callRes.Content[0].Text != "direct:mytool:a,b" {
		t.Fatalf("unexpected direct socket result: %+v", callRes)
	}
}
