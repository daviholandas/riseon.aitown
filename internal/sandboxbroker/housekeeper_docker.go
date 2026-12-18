package sandboxbroker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// housekeeperPayload builds the Docker Engine create body of a housekeeper run. It is a pure function of the
// policy-fixed spec: there is deliberately no Cmd (the image's own entrypoint is the runner), no Mounts or Binds
// (the only writable paths are tmpfs), no published ports, no extra capabilities and no privileged flag.
func housekeeperPayload(spec HousekeeperSpec, extraHosts []string) map[string]any {
	hostConfig := map[string]any{
		"Runtime":        spec.Runtime,
		"NetworkMode":    spec.Network,
		"CapDrop":        []string{"ALL"},
		"SecurityOpt":    []string{"no-new-privileges:true"},
		"ReadonlyRootfs": true,
		"Privileged":     false,
		"Memory":         spec.MemoryBytes,
		"MemorySwap":     spec.MemoryBytes, // no swap
		"NanoCpus":       spec.NanoCPUs,
		"PidsLimit":      spec.PidsLimit,
		// Kept (not AutoRemove): the exit code and timings stay inspectable until the scheduler or the reaper
		// removes the container.
		"AutoRemove":    false,
		"RestartPolicy": map[string]any{"Name": "no"},
		"Tmpfs":         spec.Tmpfs,
	}
	if len(extraHosts) > 0 {
		hostConfig["ExtraHosts"] = extraHosts
	}
	return map[string]any{
		"Image":           spec.Image,
		"WorkingDir":      spec.Workdir,
		"Env":             spec.Env,
		"User":            "1000:1000",
		"AttachStdin":     false,
		"AttachStdout":    false,
		"AttachStderr":    false,
		"OpenStdin":       false,
		"NetworkDisabled": false,
		"StopTimeout":     10,
		"Labels": map[string]string{
			ManagedByLabel:           HousekeeperManagedByValue,
			"aitown.io/profile":      "housekeeper",
			HousekeeperRunIDLabel:    spec.RunID,
			HousekeeperDefectLabel:   spec.DefectID,
			HousekeeperDeadlineLabel: strconv.FormatInt(spec.Deadline.Unix(), 10),
		},
		"HostConfig": hostConfig,
	}
}

// CreateOneShot creates and starts a housekeeper run. Every name in spec.PinHosts is pinned into /etc/hosts (gVisor
// has no Docker DNS); a name that cannot be resolved on the run network refuses the run instead of starting a
// container that can reach nothing.
func (c *DockerClient) CreateOneShot(ctx context.Context, spec HousekeeperSpec) (HousekeeperRun, error) {
	var hosts []string
	for _, name := range spec.PinHosts {
		ip, err := c.containerIP(ctx, name, spec.Network)
		if err != nil {
			return HousekeeperRun{}, fmt.Errorf("pin %q on network %q: %w", name, spec.Network, err)
		}
		hosts = append(hosts, name+":"+ip)
	}

	var createResp struct {
		ID string `json:"Id"`
	}
	endpoint := fmt.Sprintf("%s/v1.45/containers/create?name=%s", c.baseURL, url.QueryEscape(spec.Name))
	if err := c.doJSONTimeout(ctx, startTimeout, http.MethodPost, endpoint, housekeeperPayload(spec, hosts), &createResp); err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.status == http.StatusConflict {
			return HousekeeperRun{}, ErrRunExists
		}
		return HousekeeperRun{}, fmt.Errorf("create container: %w", err)
	}
	startEndpoint := fmt.Sprintf("%s/v1.45/containers/%s/start", c.baseURL, url.PathEscape(createResp.ID))
	if err := c.doJSONTimeout(ctx, startTimeout, http.MethodPost, startEndpoint, nil, nil); err != nil {
		_ = c.Remove(context.WithoutCancel(ctx), createResp.ID)
		return HousekeeperRun{}, fmt.Errorf("start container: %w", err)
	}
	return HousekeeperRun{
		ID:       createResp.ID,
		Name:     spec.Name,
		RunID:    spec.RunID,
		DefectID: spec.DefectID,
		Image:    spec.Image,
		Runtime:  spec.Runtime,
		State:    "running",
		Deadline: spec.Deadline,
		Managed:  true,
	}, nil
}

// inspectRaw is the subset of container inspect the housekeeper profile reads.
type inspectRaw struct {
	ID     string `json:"Id"`
	Name   string `json:"Name"`
	Config struct {
		Image  string            `json:"Image"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	HostConfig struct {
		Runtime string `json:"Runtime"`
	} `json:"HostConfig"`
	State struct {
		Status     string `json:"Status"`
		ExitCode   int    `json:"ExitCode"`
		OOMKilled  bool   `json:"OOMKilled"`
		StartedAt  string `json:"StartedAt"`
		FinishedAt string `json:"FinishedAt"`
	} `json:"State"`
}

func (raw inspectRaw) toRun() HousekeeperRun {
	deadline := time.Time{}
	if sec, err := strconv.ParseInt(raw.Config.Labels[HousekeeperDeadlineLabel], 10, 64); err == nil && sec > 0 {
		deadline = time.Unix(sec, 0)
	}
	return HousekeeperRun{
		ID:         raw.ID,
		Name:       strings.TrimPrefix(raw.Name, "/"),
		RunID:      raw.Config.Labels[HousekeeperRunIDLabel],
		DefectID:   raw.Config.Labels[HousekeeperDefectLabel],
		Image:      raw.Config.Image,
		Runtime:    raw.HostConfig.Runtime,
		State:      raw.State.Status,
		ExitCode:   raw.State.ExitCode,
		OOMKilled:  raw.State.OOMKilled,
		StartedAt:  parseDockerTime(raw.State.StartedAt),
		FinishedAt: parseDockerTime(raw.State.FinishedAt),
		Deadline:   deadline,
		Managed:    raw.Config.Labels[ManagedByLabel] == HousekeeperManagedByValue && raw.Config.Labels[HousekeeperRunIDLabel] != "",
	}
}

// parseDockerTime parses a Docker timestamp; the zero value ("0001-01-01T00:00:00Z") and errors yield time.Time{}.
func parseDockerTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || t.Year() <= 1 {
		return time.Time{}
	}
	return t
}

// InspectRun inspects the container of a run id.
func (c *DockerClient) InspectRun(ctx context.Context, runID string) (HousekeeperRun, error) {
	endpoint := fmt.Sprintf("%s/v1.45/containers/%s/json", c.baseURL, url.PathEscape(HousekeeperNamePrefix+runID))
	var raw inspectRaw
	if err := c.doJSON(ctx, http.MethodGet, endpoint, nil, &raw); err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.status == http.StatusNotFound {
			return HousekeeperRun{}, ErrNotFound
		}
		return HousekeeperRun{}, err
	}
	return raw.toRun(), nil
}

// ListRuns lists every housekeeper container (finished ones included) with its inspect data.
func (c *DockerClient) ListRuns(ctx context.Context) ([]HousekeeperRun, error) {
	filters := url.QueryEscape(`{"label":["` + ManagedByLabel + `=` + HousekeeperManagedByValue + `"]}`)
	endpoint := fmt.Sprintf("%s/v1.45/containers/json?all=true&filters=%s", c.baseURL, filters)
	var items []struct {
		ID string `json:"Id"`
	}
	if err := c.doJSON(ctx, http.MethodGet, endpoint, nil, &items); err != nil {
		return nil, err
	}
	out := make([]HousekeeperRun, 0, len(items))
	for _, it := range items {
		var raw inspectRaw
		if err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("%s/v1.45/containers/%s/json", c.baseURL, url.PathEscape(it.ID)), nil, &raw); err != nil {
			var ae *apiError
			if errors.As(err, &ae) && ae.status == http.StatusNotFound {
				continue // removed between list and inspect
			}
			return nil, err
		}
		out = append(out, raw.toRun())
	}
	return out, nil
}
