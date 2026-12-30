package sandboxbroker

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// SandboxInfo summarizes a running sandbox container.
type SandboxInfo struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	TaskID  string `json:"task_id"`
	Image   string `json:"image"`
	Runtime string `json:"runtime"`
	State   string `json:"state"`
}

// ExecResult captures command execution output inside a sandbox.
type ExecResult struct {
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	// TimedOut is set when the exec deadline elapsed and the in-container timeout killed the command.
	TimedOut bool `json:"timed_out,omitempty"`
}

// ContainerInfo is the subset of container inspect data the broker authorizes against.
type ContainerInfo struct {
	ID      string
	Name    string
	Labels  map[string]string
	Runtime string
	State   string
}

// ErrNotFound is returned by Inspect when the container does not exist.
var ErrNotFound = errors.New("container not found")

const controlTimeout = 30 * time.Second
const startTimeout = 90 * time.Second

type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string { return e.msg }

// ContainerRuntime abstracts container operations for unit testing and production Docker API calls.
type ContainerRuntime interface {
	CreateAndStart(ctx context.Context, spec ValidatedSpec) (SandboxInfo, error)
	Exec(ctx context.Context, id string, req ExecRequest) (ExecResult, error)
	Remove(ctx context.Context, id string) error
	// Inspect returns container metadata, or ErrNotFound.
	Inspect(ctx context.Context, id string) (ContainerInfo, error)
	List(ctx context.Context) ([]SandboxInfo, error)
}

// DockerClient communicates with the Docker Engine REST API over a Unix socket (or HTTP TCP endpoint).
type DockerClient struct {
	httpClient *http.Client
	baseURL    string
}

// NewDockerClient creates a Docker Engine API client targeting unix:///var/run/docker.sock or tcp/http URL.
func NewDockerClient(dockerEndpoint string) *DockerClient {
	if dockerEndpoint == "" {
		dockerEndpoint = "/var/run/docker.sock"
	}
	if strings.HasPrefix(dockerEndpoint, "http://") || strings.HasPrefix(dockerEndpoint, "https://") {
		return &DockerClient{
			httpClient: &http.Client{},
			baseURL:    strings.TrimRight(dockerEndpoint, "/"),
		}
	}
	sockPath := strings.TrimPrefix(dockerEndpoint, "unix://")
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
		},
	}
	return &DockerClient{
		httpClient: &http.Client{Transport: transport},
		baseURL:    "http://docker",
	}
}

func (c *DockerClient) CreateAndStart(ctx context.Context, spec ValidatedSpec) (SandboxInfo, error) {
	payload := map[string]any{
		"Image":      spec.Image,
		"Cmd":        []string{"sleep", fmt.Sprintf("%d", spec.TTLSeconds)},
		"WorkingDir": "/",
		"Env":        spec.Env,
		// Keep the idle PID 1 under a different unprivileged UID from worker execs.
		"User":            "65534:65534",
		"AttachStdin":     false,
		"AttachStdout":    false,
		"AttachStderr":    false,
		"OpenStdin":       false,
		"NetworkDisabled": false,
		"Labels": map[string]string{
			ManagedByLabel: ManagedByValue,
			TaskIDLabel:    spec.TaskID,
		},
		"HostConfig": map[string]any{
			"Runtime":        spec.Runtime,
			"NetworkMode":    spec.Network,
			"Mounts":         dockerMounts(spec.Mounts),
			"CapDrop":        []string{"ALL"},
			"SecurityOpt":    []string{"no-new-privileges:true"},
			"ReadonlyRootfs": true,
			"Memory":         spec.MemoryBytes,
			"NanoCpus":       spec.NanoCPUs,
			"PidsLimit":      spec.PidsLimit,
			"AutoRemove":     true,
			"Tmpfs":          spec.Tmpfs,
		},
	}
	if spec.ProxyHost != "" {
		// Without this entry a gVisor sandbox cannot resolve the proxy at all (no embedded DNS under runsc), so
		// every proxied request fails. A lookup failure keeps the old behavior instead of refusing the sandbox.
		if ip, err := c.containerIP(ctx, spec.ProxyHost, spec.Network); err == nil {
			payload["HostConfig"].(map[string]any)["ExtraHosts"] = []string{spec.ProxyHost + ":" + ip}
		} else {
			log.Printf("sandbox %s: cannot pin egress proxy %q on network %q: %v", spec.Name, spec.ProxyHost, spec.Network, err)
		}
	}

	var createResp struct {
		ID string `json:"Id"`
	}
	endpoint := fmt.Sprintf("%s/v1.45/containers/create?name=%s", c.baseURL, url.QueryEscape(spec.Name))
	if err := c.doJSONTimeout(ctx, startTimeout, http.MethodPost, endpoint, payload, &createResp); err != nil {
		return SandboxInfo{}, fmt.Errorf("create container: %w", err)
	}

	startEndpoint := fmt.Sprintf("%s/v1.45/containers/%s/start", c.baseURL, url.PathEscape(createResp.ID))
	if err := c.doJSONTimeout(ctx, startTimeout, http.MethodPost, startEndpoint, nil, nil); err != nil {
		_ = c.Remove(context.WithoutCancel(ctx), createResp.ID)
		return SandboxInfo{}, fmt.Errorf("start container: %w", err)
	}

	return SandboxInfo{
		ID:      createResp.ID,
		Name:    spec.Name,
		TaskID:  spec.TaskID,
		Image:   spec.Image,
		Runtime: spec.Runtime,
		State:   "running",
	}, nil
}

func (c *DockerClient) Exec(ctx context.Context, id string, req ExecRequest) (ExecResult, error) {
	if len(req.Command) == 0 {
		return ExecResult{}, fmt.Errorf("exec command cannot be empty")
	}
	envList, err := validateEnv(req.Env)
	if err != nil {
		return ExecResult{}, err
	}

	execPayload := map[string]any{
		"AttachStdout": true,
		"AttachStderr": true,
		"Cmd":          req.Command,
		"Env":          envList,
		"User":         "1000:1000",
	}
	if strings.TrimSpace(req.Workdir) != "" {
		execPayload["WorkingDir"] = req.Workdir
	}

	var execCreate struct {
		ID string `json:"Id"`
	}
	// Stream start has no client timeout; ctx (set by the server from timeout_seconds) bounds it.
	// The command itself is wrapped with coreutils timeout, which kills it inside the container.
	createURL := fmt.Sprintf("%s/v1.45/containers/%s/exec", c.baseURL, url.PathEscape(id))
	if err := c.doJSON(ctx, http.MethodPost, createURL, execPayload, &execCreate); err != nil {
		return ExecResult{}, fmt.Errorf("create exec: %w", err)
	}

	startURL := fmt.Sprintf("%s/v1.45/exec/%s/start", c.baseURL, url.PathEscape(execCreate.ID))
	bodyBytes, _ := json.Marshal(map[string]any{"Detach": false, "Tty": false})
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, startURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return ExecResult{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return ExecResult{}, fmt.Errorf("start exec: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	rawStream, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return ExecResult{}, fmt.Errorf("read exec stream: %w", err)
	}
	if resp.StatusCode >= 300 {
		return ExecResult{}, fmt.Errorf("exec start failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(rawStream)))
	}

	stdout, stderr := demuxDockerStream(rawStream)

	var inspect struct {
		ExitCode int `json:"ExitCode"`
	}
	inspectURL := fmt.Sprintf("%s/v1.45/exec/%s/json", c.baseURL, url.PathEscape(execCreate.ID))
	// Use a fresh short context so the exit code is still read if the stream context just expired.
	inspectCtx, cancelInspect := context.WithTimeout(context.WithoutCancel(ctx), controlTimeout)
	defer cancelInspect()
	if err := c.doJSON(inspectCtx, http.MethodGet, inspectURL, nil, &inspect); err != nil {
		return ExecResult{}, fmt.Errorf("inspect exec: %w", err)
	}

	return ExecResult{
		ExitCode: inspect.ExitCode,
		Stdout:   stdout,
		Stderr:   stderr,
	}, nil
}

func (c *DockerClient) Remove(ctx context.Context, id string) error {
	endpoint := fmt.Sprintf("%s/v1.45/containers/%s?force=true", c.baseURL, url.PathEscape(id))
	return c.doJSON(ctx, http.MethodDelete, endpoint, nil, nil)
}

// containerIP returns the IP address of container name on network (Docker's own view, not DNS).
func (c *DockerClient) containerIP(ctx context.Context, name, network string) (string, error) {
	endpoint := fmt.Sprintf("%s/v1.45/containers/%s/json", c.baseURL, url.PathEscape(name))
	var raw struct {
		NetworkSettings struct {
			Networks map[string]struct {
				IPAddress string `json:"IPAddress"`
			} `json:"Networks"`
		} `json:"NetworkSettings"`
	}
	if err := c.doJSON(ctx, http.MethodGet, endpoint, nil, &raw); err != nil {
		return "", err
	}
	n, ok := raw.NetworkSettings.Networks[network]
	if !ok {
		return "", fmt.Errorf("container %q is not attached to network %q", name, network)
	}
	ip := net.ParseIP(n.IPAddress)
	if ip == nil {
		return "", fmt.Errorf("container %q has no valid address on network %q", name, network)
	}
	return ip.String(), nil
}

func (c *DockerClient) Inspect(ctx context.Context, id string) (ContainerInfo, error) {
	endpoint := fmt.Sprintf("%s/v1.45/containers/%s/json", c.baseURL, url.PathEscape(id))
	var raw struct {
		ID     string `json:"Id"`
		Name   string `json:"Name"`
		Config struct {
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
		HostConfig struct {
			Runtime string `json:"Runtime"`
		} `json:"HostConfig"`
		State struct {
			Status string `json:"Status"`
		} `json:"State"`
	}
	if err := c.doJSON(ctx, http.MethodGet, endpoint, nil, &raw); err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.status == http.StatusNotFound {
			return ContainerInfo{}, ErrNotFound
		}
		return ContainerInfo{}, err
	}
	return ContainerInfo{
		ID:      raw.ID,
		Name:    strings.TrimPrefix(raw.Name, "/"),
		Labels:  raw.Config.Labels,
		Runtime: raw.HostConfig.Runtime,
		State:   raw.State.Status,
	}, nil
}

func dockerMounts(in []MountSpec) []map[string]any {
	out := make([]map[string]any, 0, len(in))
	for _, m := range in {
		entry := map[string]any{"Type": m.Type, "Source": m.Source, "Target": m.Target, "ReadOnly": m.ReadOnly}
		if m.Type == "volume" {
			vo := map[string]any{"NoCopy": true}
			if m.Subpath != "" {
				vo["Subpath"] = m.Subpath
			}
			entry["VolumeOptions"] = vo
		}
		out = append(out, entry)
	}
	return out
}

func (c *DockerClient) List(ctx context.Context) ([]SandboxInfo, error) {
	filters := url.QueryEscape(`{"label":["aitown.io/managed-by=sandbox-broker"]}`)
	endpoint := fmt.Sprintf("%s/v1.45/containers/json?all=true&filters=%s", c.baseURL, filters)
	var raw []struct {
		ID     string            `json:"Id"`
		Names  []string          `json:"Names"`
		Image  string            `json:"Image"`
		State  string            `json:"State"`
		Labels map[string]string `json:"Labels"`
	}
	if err := c.doJSON(ctx, http.MethodGet, endpoint, nil, &raw); err != nil {
		return nil, err
	}
	out := make([]SandboxInfo, 0, len(raw))
	for _, item := range raw {
		name := ""
		if len(item.Names) > 0 {
			name = strings.TrimPrefix(item.Names[0], "/")
		}
		out = append(out, SandboxInfo{
			ID:      item.ID,
			Name:    name,
			TaskID:  item.Labels["aitown.io/task-id"],
			Image:   item.Image,
			Runtime: "runsc",
			State:   item.State,
		})
	}
	return out, nil
}

func (c *DockerClient) doJSON(ctx context.Context, method, endpoint string, payload any, out any) error {
	return c.doJSONTimeout(ctx, controlTimeout, method, endpoint, payload, out)
}

func (c *DockerClient) doJSONTimeout(ctx context.Context, timeout time.Duration, method, endpoint string, payload any, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return &apiError{status: resp.StatusCode, msg: fmt.Sprintf("docker API %s %s returned %d: %s", method, endpoint, resp.StatusCode, strings.TrimSpace(string(respBytes)))}
	}
	if out != nil && len(respBytes) > 0 {
		if err := json.Unmarshal(respBytes, out); err != nil {
			return fmt.Errorf("decode docker response: %w", err)
		}
	}
	return nil
}

// demuxDockerStream separates multiplexed Docker stdout (type 1) and stderr (type 2) frames.
func demuxDockerStream(data []byte) (string, string) {
	var outBuf, errBuf bytes.Buffer
	offset := 0
	for offset+8 <= len(data) {
		streamType := data[offset]
		frameLen := int(binary.BigEndian.Uint32(data[offset+4 : offset+8]))
		offset += 8
		if frameLen < 0 || offset+frameLen > len(data) {
			break
		}
		chunk := data[offset : offset+frameLen]
		switch streamType {
		case 1:
			outBuf.Write(chunk)
		case 2:
			errBuf.Write(chunk)
		}
		offset += frameLen
	}
	if outBuf.Len() == 0 && errBuf.Len() == 0 && len(data) > 0 && offset == 0 {
		return string(data), ""
	}
	return outBuf.String(), errBuf.String()
}
