package mcp

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const maxHTTPRequestBytes = 4 * 1024 * 1024 // 4 MiB

// ServeStdio serves newline-delimited JSON-RPC 2.0 MCP messages over r and w.
// All protocol responses are written to w; never write diagnostic logs to w.
func (s *Server) ServeStdio(ctx context.Context, r io.Reader, w io.Writer) error {
	br := bufio.NewReaderSize(r, 64*1024)
	var writeMu sync.Mutex

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				respBytes, handleErr := s.HandleRaw(ctx, trimmed)
				if handleErr != nil {
					return handleErr
				}
				if len(respBytes) > 0 {
					writeMu.Lock()
					_, werr := w.Write(append(respBytes, '\n'))
					writeMu.Unlock()
					if werr != nil {
						return werr
					}
				}
			}
		}

		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// HTTPHandler returns an http.Handler implementing MCP Streamable HTTP transport
// on the configured endpointPath (defaults to "/mcp") plus a /healthz check.
func (s *Server) HTTPHandler(endpointPath string) http.Handler {
	endpoint := strings.TrimSpace(endpointPath)
	if endpoint == "" {
		endpoint = "/mcp"
	}
	if !strings.HasPrefix(endpoint, "/") {
		endpoint = "/" + endpoint
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc(endpoint, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			body, err := io.ReadAll(io.LimitReader(r.Body, maxHTTPRequestBytes+1))
			if err != nil {
				http.Error(w, "failed to read request body", http.StatusBadRequest)
				return
			}
			if int64(len(body)) > maxHTTPRequestBytes {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			respBytes, err := s.HandleRaw(r.Context(), body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if len(respBytes) == 0 {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(respBytes)
		case http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case http.MethodGet:
			w.Header().Set("Allow", "POST, DELETE")
			http.Error(w, "SSE stream not offered; send JSON-RPC requests via POST", http.StatusMethodNotAllowed)
		default:
			w.Header().Set("Allow", "POST, DELETE")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
	return mux
}

// ParseHTTPListenTarget splits an --http argument such as "127.0.0.1:8787/mcp" or "127.0.0.1:8787"
// into (listenAddr, endpointPath).
func ParseHTTPListenTarget(spec string) (string, string, error) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return "", "", fmt.Errorf("empty http listen address")
	}
	trimmed = strings.TrimPrefix(trimmed, "http://")
	trimmed = strings.TrimPrefix(trimmed, "https://")

	addr := trimmed
	path := "/mcp"
	if idx := strings.IndexByte(trimmed, '/'); idx >= 0 {
		addr = trimmed[:idx]
		path = trimmed[idx:]
		if path == "" || path == "/" {
			path = "/mcp"
		}
	}
	if addr == "" {
		return "", "", fmt.Errorf("invalid http listen address %q", spec)
	}
	return addr, path, nil
}

// ServeHTTP starts a Streamable HTTP MCP server at listenSpec (e.g. "127.0.0.1:8787/mcp")
// and shuts it down gracefully when ctx is cancelled.
func (s *Server) ServeHTTP(ctx context.Context, listenSpec string) error {
	addr, endpoint, err := ParseHTTPListenTarget(listenSpec)
	if err != nil {
		return err
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	httpSrv := &http.Server{
		Handler:           s.HTTPHandler(endpoint),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
		return nil
	case err := <-errCh:
		return err
	}
}
