package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/tooldock/tooldock/internal/protocol"
)

const (
	DefaultProtocolVersion = "2025-03-26"
	DefaultServerName      = "tooldock-mcp"
	DefaultServerVersion   = "0.1.0"
	GenericRunToolName     = "tooldock_run"

	// Standard JSON-RPC 2.0 error codes.
	ErrCodeParse          = -32700
	ErrCodeInvalidRequest = -32600
	ErrCodeMethodNotFound = -32601
	ErrCodeInvalidParams  = -32602
	ErrCodeInternal       = -32603
)

// RPCRequest represents a JSON-RPC 2.0 request or notification.
type RPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// IsNotification reports whether the request omits an id (and expects no response).
func (r *RPCRequest) IsNotification() bool {
	trimmed := strings.TrimSpace(string(r.ID))
	return trimmed == ""
}

// RPCResponse represents a JSON-RPC 2.0 response.
type RPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError represents a JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// ToolDefinition is an MCP tool descriptor returned by tools/list.
type ToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema"`
}

// ToolContentItem is a single content block inside tools/call results.
type ToolContentItem struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

// ToolCallResult is the MCP tools/call result payload.
type ToolCallResult struct {
	Content []ToolContentItem `json:"content"`
	IsError bool              `json:"isError,omitempty"`
}

// ServerOptions configures an MCP Server.
type ServerOptions struct {
	ServerName    string
	ServerVersion string
	ToolPrefix    string
	ExposeRunTool bool // Always expose tooldock_run in addition to catalog tools (always exposed when catalog is empty)
}

// Server implements a standalone MCP JSON-RPC 2.0 server backed by a ToolDock Executor.
type Server struct {
	exec          Executor
	serverName    string
	serverVersion string
	toolPrefix    string
	exposeRunTool bool
}

// NewServer creates a new ToolDock MCP Server.
func NewServer(exec Executor, opts ServerOptions) *Server {
	name := strings.TrimSpace(opts.ServerName)
	if name == "" {
		name = DefaultServerName
	}
	ver := strings.TrimSpace(opts.ServerVersion)
	if ver == "" {
		ver = DefaultServerVersion
	}
	return &Server{
		exec:          exec,
		serverName:    name,
		serverVersion: ver,
		toolPrefix:    strings.TrimSpace(opts.ToolPrefix),
		exposeRunTool: opts.ExposeRunTool,
	}
}

// HandleRaw parses and dispatches a single JSON-RPC 2.0 payload (single object or batch array).
// Returns (nil, nil) when all messages in the payload were notifications.
func (s *Server) HandleRaw(ctx context.Context, raw []byte) ([]byte, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, nil
	}

	// Support JSON-RPC 2.0 batch requests.
	if strings.HasPrefix(trimmed, "[") {
		var reqs []json.RawMessage
		if err := json.Unmarshal([]byte(trimmed), &reqs); err != nil {
			return marshalResponse(errorResponse(nullID(), ErrCodeParse, "parse error: "+err.Error()))
		}
		if len(reqs) == 0 {
			return marshalResponse(errorResponse(nullID(), ErrCodeInvalidRequest, "empty batch"))
		}
		var responses []*RPCResponse
		for _, item := range reqs {
			resp := s.handleSingleBytes(ctx, item)
			if resp != nil {
				responses = append(responses, resp)
			}
		}
		if len(responses) == 0 {
			return nil, nil
		}
		return json.Marshal(responses)
	}

	resp := s.handleSingleBytes(ctx, []byte(trimmed))
	if resp == nil {
		return nil, nil
	}
	return marshalResponse(resp)
}

func (s *Server) handleSingleBytes(ctx context.Context, data []byte) *RPCResponse {
	var req RPCRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return errorResponse(nullID(), ErrCodeParse, "parse error: "+err.Error())
	}
	return s.HandleRequest(ctx, &req)
}

// HandleRequest processes a decoded JSON-RPC 2.0 request and returns the response,
// or nil if the message is a notification.
func (s *Server) HandleRequest(ctx context.Context, req *RPCRequest) *RPCResponse {
	if req == nil {
		return errorResponse(nullID(), ErrCodeInvalidRequest, "nil request")
	}
	if req.JSONRPC != "2.0" || strings.TrimSpace(req.Method) == "" {
		if req.IsNotification() {
			return nil
		}
		return errorResponse(req.ID, ErrCodeInvalidRequest, "invalid JSON-RPC 2.0 request")
	}

	switch req.Method {
	case "initialize":
		return s.handleInitialize(req)
	case "notifications/initialized":
		return nil
	case "ping":
		if req.IsNotification() {
			return nil
		}
		return resultResponse(req.ID, map[string]any{})
	case "tools/list":
		return s.handleToolsList(ctx, req)
	case "tools/call":
		return s.handleToolsCall(ctx, req)
	default:
		if strings.HasPrefix(req.Method, "notifications/") && req.IsNotification() {
			return nil
		}
		if req.IsNotification() {
			return nil
		}
		return errorResponse(req.ID, ErrCodeMethodNotFound, fmt.Sprintf("method not found: %s", req.Method))
	}
}

func (s *Server) handleInitialize(req *RPCRequest) *RPCResponse {
	protocolVersion := DefaultProtocolVersion
	if len(req.Params) > 0 {
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if err := json.Unmarshal(req.Params, &p); err == nil && strings.TrimSpace(p.ProtocolVersion) != "" {
			protocolVersion = strings.TrimSpace(p.ProtocolVersion)
		}
	}
	return resultResponse(req.ID, map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities": map[string]any{
			"tools": map[string]any{
				"listChanged": false,
			},
		},
		"serverInfo": map[string]any{
			"name":    s.serverName,
			"version": s.serverVersion,
		},
	})
}

func (s *Server) handleToolsList(ctx context.Context, req *RPCRequest) *RPCResponse {
	exports, err := s.collectExports(ctx)
	if err != nil {
		return errorResponse(req.ID, ErrCodeInternal, "load catalog: "+err.Error())
	}

	tools := make([]ToolDefinition, 0, len(exports)+1)
	for _, exp := range exports {
		desc := strings.TrimSpace(exp.Summary)
		if desc == "" {
			desc = fmt.Sprintf("Execute %q inside ToolDock", exp.Name)
		}
		if exp.Pod != "" && !strings.Contains(desc, exp.Pod) {
			desc = fmt.Sprintf("%s (pod: %s)", desc, exp.Pod)
		}
		tools = append(tools, ToolDefinition{
			Name:        s.exposedName(exp.Name),
			Description: desc,
			InputSchema: catalogToolSchema(),
		})
	}

	if len(tools) == 0 || s.exposeRunTool {
		tools = append(tools, ToolDefinition{
			Name:        s.exposedName(GenericRunToolName),
			Description: "Execute a command on a ToolDock pod via ToolBus",
			InputSchema: genericRunToolSchema(),
		})
	}

	return resultResponse(req.ID, map[string]any{
		"tools": tools,
	})
}

type toolCallParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments,omitempty"`
}

func (s *Server) handleToolsCall(ctx context.Context, req *RPCRequest) *RPCResponse {
	var params toolCallParams
	if len(req.Params) == 0 {
		return errorResponse(req.ID, ErrCodeInvalidParams, "missing params")
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return errorResponse(req.ID, ErrCodeInvalidParams, "invalid params: "+err.Error())
	}
	toolName := strings.TrimSpace(params.Name)
	if toolName == "" {
		return errorResponse(req.ID, ErrCodeInvalidParams, "missing tool name")
	}
	argsMap := params.Arguments
	if argsMap == nil {
		argsMap = map[string]any{}
	}

	cmdArgs, err := parseStringSliceArg(argsMap, "args")
	if err != nil {
		return errorResponse(req.ID, ErrCodeInvalidParams, err.Error())
	}
	stdinStr, err := parseStringArg(argsMap, "stdin")
	if err != nil {
		return errorResponse(req.ID, ErrCodeInvalidParams, err.Error())
	}
	cwdStr, err := parseStringArg(argsMap, "cwd")
	if err != nil {
		return errorResponse(req.ID, ErrCodeInvalidParams, err.Error())
	}
	timeoutSec, err := parseIntArg(argsMap, "timeout_sec")
	if err != nil {
		return errorResponse(req.ID, ErrCodeInvalidParams, err.Error())
	}

	var execIn ExecInput
	if toolName == s.exposedName(GenericRunToolName) || toolName == GenericRunToolName {
		cmdName, err := parseStringArg(argsMap, "command")
		if err != nil {
			return errorResponse(req.ID, ErrCodeInvalidParams, err.Error())
		}
		if strings.TrimSpace(cmdName) == "" {
			return errorResponse(req.ID, ErrCodeInvalidParams, "tooldock_run requires non-empty string 'command'")
		}
		podName, err := parseStringArg(argsMap, "pod")
		if err != nil {
			return errorResponse(req.ID, ErrCodeInvalidParams, err.Error())
		}
		execIn = ExecInput{
			Pod:        strings.TrimSpace(podName),
			Command:    strings.TrimSpace(cmdName),
			RawExec:    strings.TrimSpace(podName) != "",
			Args:       cmdArgs,
			Stdin:      stdinStr,
			Cwd:        cwdStr,
			TimeoutSec: timeoutSec,
		}
	} else {
		exports, err := s.collectExports(ctx)
		if err != nil {
			return errorResponse(req.ID, ErrCodeInternal, "load catalog: "+err.Error())
		}
		var matched *protocol.CatalogExport
		for i := range exports {
			if s.exposedName(exports[i].Name) == toolName {
				matched = &exports[i]
				break
			}
		}
		if matched == nil {
			return errorResponse(req.ID, ErrCodeInvalidParams, fmt.Sprintf("unknown tool: %s", toolName))
		}
		execIn = ExecInput{
			Pod:        matched.Pod,
			Command:    matched.Name,
			RawExec:    false,
			Args:       cmdArgs,
			Stdin:      stdinStr,
			Cwd:        cwdStr,
			TimeoutSec: timeoutSec,
		}
	}

	out, err := s.exec.Execute(ctx, execIn)
	if err != nil {
		return resultResponse(req.ID, ToolCallResult{
			Content: []ToolContentItem{{Type: "text", Text: err.Error()}},
			IsError: true,
		})
	}

	return resultResponse(req.ID, formatExecResult(out))
}

func (s *Server) collectExports(ctx context.Context) ([]protocol.CatalogExport, error) {
	if s.exec == nil {
		return nil, nil
	}
	cat, err := s.exec.LoadCatalog(ctx)
	if err != nil {
		return nil, err
	}
	if cat == nil {
		return nil, nil
	}

	seen := map[string]bool{}
	var out []protocol.CatalogExport
	add := func(exp protocol.CatalogExport) {
		name := strings.TrimSpace(exp.Name)
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		exp.Name = name
		out = append(out, exp)
	}

	for _, t := range cat.Tools {
		add(t)
	}
	for _, p := range cat.Pods {
		for _, exp := range p.Exports {
			if exp.Pod == "" {
				exp.Pod = p.Pod
			}
			add(exp)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func (s *Server) exposedName(rawName string) string {
	name := sanitizeToolName(rawName)
	if s.toolPrefix == "" {
		return name
	}
	return sanitizeToolName(s.toolPrefix) + name
}

func sanitizeToolName(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

func catalogToolSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"args": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Command-line arguments passed to the tool",
			},
			"stdin": map[string]any{
				"type":        "string",
				"description": "Optional standard input text passed to the command",
			},
			"cwd": map[string]any{
				"type":        "string",
				"description": "Optional working directory path inside the shared workspace",
			},
			"timeout_sec": map[string]any{
				"type":        "integer",
				"minimum":     1,
				"description": "Optional execution timeout in seconds",
			},
		},
		"additionalProperties": false,
	}
}

func genericRunToolSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"pod": map[string]any{
				"type":        "string",
				"description": "Optional target ToolDock pod name (when omitted, resolves exported command automatically)",
			},
			"command": map[string]any{
				"type":        "string",
				"description": "Command name or binary path to execute",
			},
			"args": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Command-line arguments passed to the command",
			},
			"stdin": map[string]any{
				"type":        "string",
				"description": "Optional standard input text",
			},
			"cwd": map[string]any{
				"type":        "string",
				"description": "Optional working directory path",
			},
			"timeout_sec": map[string]any{
				"type":        "integer",
				"minimum":     1,
				"description": "Optional execution timeout in seconds",
			},
		},
		"required":             []string{"command"},
		"additionalProperties": false,
	}
}

func formatExecResult(out *ExecOutput) ToolCallResult {
	if out == nil {
		return ToolCallResult{
			Content: []ToolContentItem{{Type: "text", Text: "(no output)"}},
		}
	}
	isErr := out.ExitCode != 0
	var parts []string
	if out.Stdout != "" {
		parts = append(parts, out.Stdout)
	}
	if out.Stderr != "" {
		if len(parts) > 0 {
			parts = append(parts, "--- stderr ---\n"+out.Stderr)
		} else {
			parts = append(parts, out.Stderr)
		}
	}
	if out.Message != "" {
		parts = append(parts, out.Message)
	}
	text := strings.Join(parts, "\n")
	if text == "" {
		if isErr {
			text = fmt.Sprintf("command exited with code %d", out.ExitCode)
		} else {
			text = "(no output)"
		}
	} else if isErr && !strings.Contains(text, fmt.Sprintf("exit code %d", out.ExitCode)) {
		text = fmt.Sprintf("%s\n[exit code: %d]", strings.TrimRight(text, "\n"), out.ExitCode)
	}
	return ToolCallResult{
		Content: []ToolContentItem{{Type: "text", Text: text}},
		IsError: isErr,
	}
}

func parseStringSliceArg(m map[string]any, key string) ([]string, error) {
	raw, ok := m[key]
	if !ok || raw == nil {
		return nil, nil
	}
	switch v := raw.(type) {
	case []string:
		return v, nil
	case []any:
		out := make([]string, 0, len(v))
		for i, elem := range v {
			s, ok := elem.(string)
			if !ok {
				return nil, fmt.Errorf("argument %q[%d] must be a string", key, i)
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("argument %q must be an array of strings", key)
	}
}

func parseStringArg(m map[string]any, key string) (string, error) {
	raw, ok := m[key]
	if !ok || raw == nil {
		return "", nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("argument %q must be a string", key)
	}
	return s, nil
}

func parseIntArg(m map[string]any, key string) (int, error) {
	raw, ok := m[key]
	if !ok || raw == nil {
		return 0, nil
	}
	switch v := raw.(type) {
	case float64:
		if v < 0 || v != float64(int(v)) {
			return 0, fmt.Errorf("argument %q must be a positive integer", key)
		}
		return int(v), nil
	case int:
		if v < 0 {
			return 0, fmt.Errorf("argument %q must be a positive integer", key)
		}
		return v, nil
	default:
		return 0, fmt.Errorf("argument %q must be an integer", key)
	}
}

func resultResponse(id json.RawMessage, result any) *RPCResponse {
	return &RPCResponse{
		JSONRPC: "2.0",
		ID:      normalizeID(id),
		Result:  result,
	}
}

func errorResponse(id json.RawMessage, code int, msg string) *RPCResponse {
	return &RPCResponse{
		JSONRPC: "2.0",
		ID:      normalizeID(id),
		Error: &RPCError{
			Code:    code,
			Message: msg,
		},
	}
}

func normalizeID(id json.RawMessage) json.RawMessage {
	if len(strings.TrimSpace(string(id))) == 0 {
		return nullID()
	}
	return id
}

func nullID() json.RawMessage {
	return json.RawMessage("null")
}

func marshalResponse(resp *RPCResponse) ([]byte, error) {
	return json.Marshal(resp)
}
