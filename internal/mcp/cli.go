package mcp

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os/signal"
	"syscall"
)

// RunServeCLI parses standard MCP server flags and runs the ToolDock MCP server
// over stdio (default) or Streamable HTTP (when --http is set).
func RunServeCLI(progName string, args []string, stdin io.Reader, stdout io.Writer, stderr io.Writer) error {
	fs := flag.NewFlagSet(progName, flag.ContinueOnError)
	fs.SetOutput(stderr)

	socket := fs.String("socket", "", "ToolBus socket directory (e.g. /run/toolbus) or Unix socket path")
	catalog := fs.String("catalog", "", "Path to ToolDock catalog.json (fallback when live registry is unavailable)")
	clientID := fs.String("client-id", "", "ToolBus client ID (defaults to TOOLBUS_CLIENT_ID)")
	cwd := fs.String("cwd", "", "Default working directory for tool execution")
	prefix := fs.String("prefix", "", "Optional prefix prepended to exposed MCP tool names")
	exposeRun := fs.Bool("expose-run", false, "Always expose generic tooldock_run tool alongside catalog tools")
	httpAddr := fs.String("http", "", "Serve Streamable HTTP instead of stdio (e.g. 127.0.0.1:8787/mcp)")
	showVersion := fs.Bool("version", false, "Print version and exit")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if *showVersion {
		fmt.Fprintf(stdout, "%s %s\n", DefaultServerName, DefaultServerVersion)
		return nil
	}

	client := NewToolBusClient(ToolBusClientConfig{
		Socket:      *socket,
		CatalogPath: *catalog,
		ClientID:    *clientID,
		DefaultCwd:  *cwd,
	})
	srv := NewServer(client, ServerOptions{
		ToolPrefix:    *prefix,
		ExposeRunTool: *exposeRun,
	})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *httpAddr != "" {
		addr, endpoint, err := ParseHTTPListenTarget(*httpAddr)
		if err != nil {
			return err
		}
		fmt.Fprintf(stderr, "toolbus-mcp: listening on http://%s%s\n", addr, endpoint)
		return srv.ServeHTTP(ctx, *httpAddr)
	}

	return srv.ServeStdio(ctx, stdin, stdout)
}
