package dockerapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const apiVersion = "v1.48"

// Client talks directly to Docker Engine over its Unix domain socket using stdlib net/http.
type Client struct {
	socketPath string
	httpClient *http.Client
}

func NewClient(socketPath string) *Client {
	if socketPath == "" {
		socketPath = "/var/run/docker.sock"
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socketPath)
		},
	}
	return &Client{
		socketPath: socketPath,
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   60 * time.Second,
		},
	}
}

type Mount struct {
	Type     string `json:"Type"`
	Source   string `json:"Source"`
	Target   string `json:"Target"`
	ReadOnly bool   `json:"ReadOnly,omitempty"`
}

type HostConfig struct {
	Init        bool     `json:"Init,omitempty"`
	CapAdd      []string `json:"CapAdd,omitempty"`
	SecurityOpt []string `json:"SecurityOpt,omitempty"`
	ShmSize     int64    `json:"ShmSize,omitempty"`
	NetworkMode string   `json:"NetworkMode,omitempty"`
	ExtraHosts  []string `json:"ExtraHosts,omitempty"`
	Mounts      []Mount  `json:"Mounts,omitempty"`
}

type EndpointSettings struct {
	Aliases []string `json:"Aliases,omitempty"`
}

type NetworkingConfig struct {
	EndpointsConfig map[string]EndpointSettings `json:"EndpointsConfig,omitempty"`
}

type CreateContainerRequest struct {
	Image            string            `json:"Image"`
	Env              []string          `json:"Env,omitempty"`
	Entrypoint       []string          `json:"Entrypoint,omitempty"`
	WorkingDir       string            `json:"WorkingDir,omitempty"`
	Labels           map[string]string `json:"Labels,omitempty"`
	HostConfig       HostConfig        `json:"HostConfig"`
	NetworkingConfig *NetworkingConfig `json:"NetworkingConfig,omitempty"`
}

type CreateContainerResponse struct {
	ID       string   `json:"Id"`
	Warnings []string `json:"Warnings"`
}

type ContainerSummary struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	State  string            `json:"State"`
	Status string            `json:"Status"`
	Labels map[string]string `json:"Labels"`
}

type ContainerInspect struct {
	ID     string `json:"Id"`
	Name   string `json:"Name"`
	Config struct {
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	State struct {
		Status   string `json:"Status"`
		Running  bool   `json:"Running"`
		ExitCode int    `json:"ExitCode"`
		Error    string `json:"Error"`
	} `json:"State"`
}

func (c *Client) CreateContainer(ctx context.Context, name, platform string, req CreateContainerRequest) (string, error) {
	q := url.Values{}
	if name != "" {
		q.Set("name", name)
	}
	if platform != "" {
		q.Set("platform", platform)
	}
	var resp CreateContainerResponse
	if err := c.doJSON(ctx, http.MethodPost, "/containers/create?"+q.Encode(), req, &resp); err != nil {
		return "", err
	}
	return resp.ID, nil
}

func (c *Client) StartContainer(ctx context.Context, idOrName string) error {
	return c.doJSON(ctx, http.MethodPost, "/containers/"+url.PathEscape(idOrName)+"/start", nil, nil)
}

type connectNetworkRequest struct {
	Container      string            `json:"Container"`
	EndpointConfig *EndpointSettings `json:"EndpointConfig,omitempty"`
}

func (c *Client) ConnectNetwork(ctx context.Context, network, container string, aliases []string) error {
	req := connectNetworkRequest{
		Container: container,
	}
	if len(aliases) > 0 {
		req.EndpointConfig = &EndpointSettings{Aliases: aliases}
	}
	return c.doJSON(ctx, http.MethodPost, "/networks/"+url.PathEscape(network)+"/connect", req, nil)
}

func (c *Client) StopContainer(ctx context.Context, idOrName string, timeoutSec int) error {
	q := fmt.Sprintf("?t=%d", timeoutSec)
	err := c.doJSON(ctx, http.MethodPost, "/containers/"+url.PathEscape(idOrName)+"/stop"+q, nil, nil)
	if err != nil && isNotModifiedOrNotFound(err) {
		return nil
	}
	return err
}

func (c *Client) RemoveContainer(ctx context.Context, idOrName string, force bool) error {
	q := ""
	if force {
		q = "?force=true"
	}
	err := c.doJSON(ctx, http.MethodDelete, "/containers/"+url.PathEscape(idOrName)+q, nil, nil)
	if err != nil && isNotFound(err) {
		return nil
	}
	return err
}

func (c *Client) InspectContainer(ctx context.Context, idOrName string) (*ContainerInspect, error) {
	var out ContainerInspect
	if err := c.doJSON(ctx, http.MethodGet, "/containers/"+url.PathEscape(idOrName)+"/json", nil, &out); err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return &out, nil
}

func (c *Client) ListManagedContainers(ctx context.Context, project string) ([]ContainerSummary, error) {
	filters := map[string][]string{
		"label": {
			"tooldock.managed=true",
			"tooldock.project=" + project,
		},
	}
	fb, _ := json.Marshal(filters)
	q := url.Values{}
	q.Set("all", "true")
	q.Set("filters", string(fb))

	var list []ContainerSummary
	if err := c.doJSON(ctx, http.MethodGet, "/containers/json?"+q.Encode(), nil, &list); err != nil {
		return nil, err
	}
	return list, nil
}

func (c *Client) ContainerLogsTail(ctx context.Context, idOrName string, tail int) string {
	path := fmt.Sprintf("/%s/containers/%s/logs?stdout=true&stderr=true&tail=%d", apiVersion, url.PathEscape(idOrName), tail)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker"+path, nil)
	if err != nil {
		return ""
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	return stripDockerLogHeaders(raw)
}

type apiError struct {
	StatusCode int
	Message    string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("docker api HTTP %d: %s", e.StatusCode, e.Message)
}

func isNotFound(err error) bool {
	if ae, ok := err.(*apiError); ok && ae.StatusCode == http.StatusNotFound {
		return true
	}
	return false
}

func isNotModifiedOrNotFound(err error) bool {
	if ae, ok := err.(*apiError); ok && (ae.StatusCode == http.StatusNotModified || ae.StatusCode == http.StatusNotFound) {
		return true
	}
	return false
}

func (c *Client) doJSON(ctx context.Context, method, relPath string, body any, out any) error {
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(b)
	}
	fullURL := "http://docker/" + apiVersion + relPath
	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var msg struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(respBytes, &msg)
		text := strings.TrimSpace(msg.Message)
		if text == "" {
			text = strings.TrimSpace(string(respBytes))
		}
		return &apiError{StatusCode: resp.StatusCode, Message: text}
	}
	if out != nil && len(respBytes) > 0 {
		if err := json.Unmarshal(respBytes, out); err != nil {
			return fmt.Errorf("decode response %s: %w", relPath, err)
		}
	}
	return nil
}

// stripDockerLogHeaders strips 8-byte multiplexed stream headers from non-TTY Docker logs.
func stripDockerLogHeaders(raw []byte) string {
	var out bytes.Buffer
	i := 0
	for i+8 <= len(raw) {
		streamType := raw[i]
		if streamType != 1 && streamType != 2 {
			return strings.TrimSpace(string(raw))
		}
		size := int(raw[i+4])<<24 | int(raw[i+5])<<16 | int(raw[i+6])<<8 | int(raw[i+7])
		i += 8
		if size < 0 || i+size > len(raw) {
			break
		}
		out.Write(raw[i : i+size])
		i += size
	}
	if out.Len() == 0 {
		return strings.TrimSpace(string(raw))
	}
	return strings.TrimSpace(out.String())
}
