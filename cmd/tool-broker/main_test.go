package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/tooldock/tooldock/internal/dockerapi"
	"github.com/tooldock/tooldock/internal/protocol"
)

func TestBuildCreateContainerRequest_ContainerNetworkMode(t *testing.T) {
	b := &broker{cfg: protocol.BrokerConfig{Project: "prism-t1-td"}}
	spec := protocol.BrokerPodSpec{
		Pod:            "browser",
		ContainerName:  "prism-t1-td-dyn-browser",
		ServiceAlias:   "pod-browser",
		Image:          "tooldock/pod-browser:local",
		WorkingDir:     "/workspace",
		CapAdd:         []string{"SYS_ADMIN"},
		SecurityOpt:    []string{"seccomp=unconfined"},
		ShmSizeBytes:   1024 * 1024 * 1024,
		NetworkMode:    "  container:prism-t1-netpause  ",
		ComposeNetwork: "prism-t1-td_default",
		ExtraNetworks:  []string{"prism-t1-net", "bench-target-net"},
		ExtraHosts:     []string{"target.local:10.0.0.5"},
		Env:            map[string]string{"HTTP_PROXY": "http://netdock-proxy:3128"},
		Labels:         map[string]string{"prismbench.managed": "true"},
		Mounts: []protocol.BrokerMountSpec{
			{Type: "volume", Source: "prism-t1-td-toolbus-bus", Target: "/run/toolbus"},
		},
	}

	req, netMode := b.buildCreateContainerRequest(spec, "browser", "pod-browser", "trial-1", false, []string{"/opt/tooldock/bin/tool-agent"})
	if netMode != "container:prism-t1-netpause" {
		t.Fatalf("networkMode = %q, want %q", netMode, "container:prism-t1-netpause")
	}
	if req.HostConfig.NetworkMode != "container:prism-t1-netpause" {
		t.Fatalf("HostConfig.NetworkMode = %q, want %q", req.HostConfig.NetworkMode, "container:prism-t1-netpause")
	}
	if len(req.HostConfig.ExtraHosts) != 0 {
		t.Fatalf("HostConfig.ExtraHosts = %v, want empty in container network mode", req.HostConfig.ExtraHosts)
	}
	if req.NetworkingConfig != nil {
		t.Fatalf("NetworkingConfig = %+v, want nil in container network mode", req.NetworkingConfig)
	}
	if !reflect.DeepEqual(req.HostConfig.CapAdd, []string{"SYS_ADMIN"}) {
		t.Fatalf("CapAdd = %v, want [SYS_ADMIN]", req.HostConfig.CapAdd)
	}
	if req.HostConfig.ShmSize != 1024*1024*1024 {
		t.Fatalf("ShmSize = %d, want 1GiB", req.HostConfig.ShmSize)
	}
	if req.Labels["prismbench.managed"] != "true" || req.Labels["tooldock.managed"] != "true" {
		t.Fatalf("unexpected labels: %v", req.Labels)
	}

	rawJSON, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal CreateContainerRequest: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(rawJSON, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if _, hasHostname := payload["Hostname"]; hasHostname {
		t.Fatalf("unexpected Hostname field in container network mode payload: %s", rawJSON)
	}
	if _, hasNetCfg := payload["NetworkingConfig"]; hasNetCfg {
		t.Fatalf("unexpected NetworkingConfig field in container network mode payload: %s", rawJSON)
	}
	hc, _ := payload["HostConfig"].(map[string]any)
	if _, hasExtraHosts := hc["ExtraHosts"]; hasExtraHosts {
		t.Fatalf("unexpected HostConfig.ExtraHosts field in container network mode payload: %s", rawJSON)
	}
}

func TestBuildCreateContainerRequest_LegacyEmptyNetworkMode(t *testing.T) {
	b := &broker{cfg: protocol.BrokerConfig{Project: "legacy-proj"}}
	spec := protocol.BrokerPodSpec{
		Pod:            "sage",
		ContainerName:  "legacy-proj-dyn-sage",
		ServiceAlias:   "pod-sage",
		Image:          "tooldock/pod-sage:local",
		WorkingDir:     "/workspace",
		ComposeNetwork: "legacy-proj_default",
		ExtraHosts:     []string{"host.docker.internal:host-gateway"},
	}

	req, netMode := b.buildCreateContainerRequest(spec, "sage", "pod-sage", "client-a", false, []string{"/opt/tooldock/bin/tool-agent"})
	if netMode != "" {
		t.Fatalf("networkMode = %q, want empty", netMode)
	}
	if req.HostConfig.NetworkMode != "legacy-proj_default" {
		t.Fatalf("HostConfig.NetworkMode = %q, want %q", req.HostConfig.NetworkMode, "legacy-proj_default")
	}
	if !reflect.DeepEqual(req.HostConfig.ExtraHosts, []string{"host.docker.internal:host-gateway"}) {
		t.Fatalf("HostConfig.ExtraHosts = %v, want legacy extra_hosts preserved", req.HostConfig.ExtraHosts)
	}
	if req.NetworkingConfig == nil {
		t.Fatalf("NetworkingConfig = nil, want compose network endpoint")
	}
	ep, ok := req.NetworkingConfig.EndpointsConfig["legacy-proj_default"]
	if !ok || !reflect.DeepEqual(ep.Aliases, []string{"pod-sage"}) {
		t.Fatalf("unexpected NetworkingConfig.EndpointsConfig: %+v", req.NetworkingConfig.EndpointsConfig)
	}
}

func TestBuildCreateContainerRequest_HostNetworkModePreservesExtraHosts(t *testing.T) {
	b := &broker{cfg: protocol.BrokerConfig{Project: "host-proj"}}
	spec := protocol.BrokerPodSpec{
		Pod:            "net",
		Image:          "tooldock/pod-net:local",
		NetworkMode:    "host",
		ComposeNetwork: "host-proj_default",
		ExtraHosts:     []string{"custom.local:127.0.0.1"},
	}

	req, netMode := b.buildCreateContainerRequest(spec, "net", "pod-net", "client-a", false, []string{"/opt/tooldock/bin/tool-agent"})
	if netMode != "host" || req.HostConfig.NetworkMode != "host" {
		t.Fatalf("networkMode=%q HostConfig.NetworkMode=%q, want host", netMode, req.HostConfig.NetworkMode)
	}
	if req.NetworkingConfig != nil {
		t.Fatalf("NetworkingConfig = %+v, want nil when network_mode is set", req.NetworkingConfig)
	}
	if !reflect.DeepEqual(req.HostConfig.ExtraHosts, []string{"custom.local:127.0.0.1"}) {
		t.Fatalf("HostConfig.ExtraHosts = %v, want preserved for non-container network_mode", req.HostConfig.ExtraHosts)
	}
}

type recordedNetworkConnect struct {
	Network   string
	Container string
	Aliases   []string
}

type fakeDockerServer struct {
	mu           sync.Mutex
	createName   string
	createRaw    map[string]any
	createReq    dockerapi.CreateContainerRequest
	connects     []recordedNetworkConnect
	startedIDs   []string
	onStart      func(containerID string)
	containerSeq int
}

func startFakeDockerServer(t *testing.T, onStart func(containerID string)) (string, *fakeDockerServer) {
	t.Helper()
	// Use a short /tmp dir to stay well under macOS 104-byte AF_UNIX sun_path limit.
	tmpDir, err := os.MkdirTemp("/tmp", "tdb-docker-")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	sockPath := filepath.Join(tmpDir, "docker.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen fake docker sock: %v", err)
	}

	fake := &fakeDockerServer{onStart: onStart}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.48")
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"no such container"}`))
		case r.Method == http.MethodPost && path == "/containers/create":
			body, _ := io.ReadAll(r.Body)
			var raw map[string]any
			_ = json.Unmarshal(body, &raw)
			var req dockerapi.CreateContainerRequest
			_ = json.Unmarshal(body, &req)
			fake.mu.Lock()
			fake.containerSeq++
			cid := "cid-fake-" + r.URL.Query().Get("name")
			fake.createName = r.URL.Query().Get("name")
			fake.createRaw = raw
			fake.createReq = req
			fake.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Id":"` + cid + `"}`))
		case r.Method == http.MethodPost && strings.HasPrefix(path, "/networks/") && strings.HasSuffix(path, "/connect"):
			netName := strings.TrimSuffix(strings.TrimPrefix(path, "/networks/"), "/connect")
			body, _ := io.ReadAll(r.Body)
			var payload struct {
				Container      string `json:"Container"`
				EndpointConfig *struct {
					Aliases []string `json:"Aliases"`
				} `json:"EndpointConfig"`
			}
			_ = json.Unmarshal(body, &payload)
			var aliases []string
			if payload.EndpointConfig != nil {
				aliases = payload.EndpointConfig.Aliases
			}
			fake.mu.Lock()
			fake.connects = append(fake.connects, recordedNetworkConnect{
				Network:   netName,
				Container: payload.Container,
				Aliases:   aliases,
			})
			fake.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/start"):
			cid := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/start")
			fake.mu.Lock()
			fake.startedIDs = append(fake.startedIDs, cid)
			cb := fake.onStart
			fake.mu.Unlock()
			if cb != nil {
				cb(cid)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"unhandled mock docker path: ` + r.Method + " " + path + `"}`))
		}
	})

	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return sockPath, fake
}

func simulatePodRegistered(t *testing.T, socketDir, instancePodID string) {
	t.Helper()
	regDir := filepath.Join(socketDir, "registry")
	if err := os.MkdirAll(regDir, 0o755); err != nil {
		t.Fatalf("mkdir registry: %v", err)
	}
	sockPath := filepath.Join(socketDir, instancePodID+".sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen fake pod sock %s: %v", sockPath, err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	entry := protocol.RegistryEntry{
		Pod:    instancePodID,
		Status: "running",
		Socket: sockPath,
	}
	data, _ := json.Marshal(entry)
	if err := os.WriteFile(filepath.Join(regDir, instancePodID+".json"), data, 0o644); err != nil {
		t.Fatalf("write fake registry: %v", err)
	}
}

func TestMountPod_ContainerNetworkModeSkipsNetworkAttachments(t *testing.T) {
	socketDir, err := os.MkdirTemp("/tmp", "tdb-bus-")
	if err != nil {
		t.Fatalf("mkdirtemp bus: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })

	dockerSock, fake := startFakeDockerServer(t, func(string) {
		simulatePodRegistered(t, socketDir, "browser--trial1")
	})

	cfg := protocol.BrokerConfig{
		Project:         "prism-trial1-td",
		SocketDir:       socketDir,
		DockerSocket:    dockerSock,
		MountTimeoutSec: 5,
	}
	b := newBroker(cfg, false)
	t.Cleanup(b.cancel)

	spec := protocol.BrokerPodSpec{
		Pod:            "browser",
		ContainerName:  "prism-trial1-td-dyn-browser",
		ServiceAlias:   "pod-browser",
		Image:          "tooldock/pod-browser:local",
		Sharing:        "exclusive",
		Lazy:           true,
		Entrypoint:     []string{"/opt/tooldock/bin/tool-agent", "--config", "/etc/tooldock/pod.json"},
		WorkingDir:     "/workspace",
		NetworkMode:    "container:prism-trial1-netpause",
		ComposeNetwork: "prism-trial1-td_default",
		ExtraNetworks:  []string{"prism-trial1-net", "bench-target-net"},
		ExtraHosts:     []string{"target.local:10.0.0.9"},
		Mounts: []protocol.BrokerMountSpec{
			{Type: "volume", Source: "prism-trial1-td-toolbus-bus", Target: "/run/toolbus"},
		},
	}

	var out bytes.Buffer
	if err := b.mountPod(spec, "trial1", false, &out); err != nil {
		t.Fatalf("mountPod failed: %v", err)
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.createName != "prism-trial1-td-dyn-browser-trial1" {
		t.Fatalf("create container name = %q, want exclusive container name", fake.createName)
	}
	if fake.createReq.HostConfig.NetworkMode != "container:prism-trial1-netpause" {
		t.Fatalf("HostConfig.NetworkMode = %q, want container:prism-trial1-netpause", fake.createReq.HostConfig.NetworkMode)
	}
	if fake.createReq.NetworkingConfig != nil {
		t.Fatalf("NetworkingConfig = %+v, want nil", fake.createReq.NetworkingConfig)
	}
	if len(fake.createReq.HostConfig.ExtraHosts) != 0 {
		t.Fatalf("HostConfig.ExtraHosts = %v, want empty", fake.createReq.HostConfig.ExtraHosts)
	}
	if _, hasHostname := fake.createRaw["Hostname"]; hasHostname {
		t.Fatalf("unexpected Hostname in raw Docker create payload: %v", fake.createRaw)
	}
	if len(fake.connects) != 0 {
		t.Fatalf("ConnectNetwork calls = %+v, want 0 in container network mode", fake.connects)
	}
	if len(fake.startedIDs) != 1 {
		t.Fatalf("StartContainer calls = %v, want 1", fake.startedIDs)
	}
}

func TestMountPod_LegacyEmptyNetworkModeAttachesComposeAndExtraNetworks(t *testing.T) {
	socketDir, err := os.MkdirTemp("/tmp", "tdb-bus-")
	if err != nil {
		t.Fatalf("mkdirtemp bus: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })

	dockerSock, fake := startFakeDockerServer(t, func(string) {
		simulatePodRegistered(t, socketDir, "sage")
	})

	cfg := protocol.BrokerConfig{
		Project:         "legacy-td",
		SocketDir:       socketDir,
		DockerSocket:    dockerSock,
		MountTimeoutSec: 5,
	}
	b := newBroker(cfg, false)
	t.Cleanup(b.cancel)

	spec := protocol.BrokerPodSpec{
		Pod:            "sage",
		ContainerName:  "legacy-td-dyn-sage",
		ServiceAlias:   "pod-sage",
		Image:          "tooldock/pod-sage:local",
		Sharing:        "shared",
		Lazy:           true,
		Entrypoint:     []string{"/opt/tooldock/bin/tool-agent", "--config", "/etc/tooldock/pod.json"},
		WorkingDir:     "/workspace",
		ComposeNetwork: "legacy-td_default",
		ExtraNetworks:  []string{"legacy-td_default", "trial-net", "target-net", "trial-net", " "},
		ExtraHosts:     []string{"api.local:10.0.0.2"},
		Mounts: []protocol.BrokerMountSpec{
			{Type: "volume", Source: "legacy-td-toolbus-bus", Target: "/run/toolbus"},
		},
	}

	var out bytes.Buffer
	if err := b.mountPod(spec, "client1", false, &out); err != nil {
		t.Fatalf("mountPod failed: %v", err)
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.createReq.HostConfig.NetworkMode != "legacy-td_default" {
		t.Fatalf("HostConfig.NetworkMode = %q, want legacy-td_default", fake.createReq.HostConfig.NetworkMode)
	}
	if !reflect.DeepEqual(fake.createReq.HostConfig.ExtraHosts, []string{"api.local:10.0.0.2"}) {
		t.Fatalf("HostConfig.ExtraHosts = %v, want [api.local:10.0.0.2]", fake.createReq.HostConfig.ExtraHosts)
	}
	if fake.createReq.NetworkingConfig == nil {
		t.Fatalf("NetworkingConfig = nil, want compose network endpoint")
	}
	ep, ok := fake.createReq.NetworkingConfig.EndpointsConfig["legacy-td_default"]
	if !ok || !reflect.DeepEqual(ep.Aliases, []string{"pod-sage"}) {
		t.Fatalf("unexpected NetworkingConfig: %+v", fake.createReq.NetworkingConfig)
	}
	wantConnects := []recordedNetworkConnect{
		{Network: "trial-net", Container: "cid-fake-legacy-td-dyn-sage", Aliases: []string{"pod-sage"}},
		{Network: "target-net", Container: "cid-fake-legacy-td-dyn-sage", Aliases: []string{"pod-sage"}},
	}
	if !reflect.DeepEqual(fake.connects, wantConnects) {
		t.Fatalf("ConnectNetwork calls = %+v, want %+v", fake.connects, wantConnects)
	}
	if len(fake.startedIDs) != 1 {
		t.Fatalf("StartContainer calls = %v, want 1", fake.startedIDs)
	}
}
