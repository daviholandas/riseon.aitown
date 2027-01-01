package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The node metrics route is a private host endpoint: it must never go through the GitHub egress proxy the
// container's HTTP_PROXY points at, which refuses it and would leave the panel silently empty.
var metricsTransport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	return t
}()

var metricsClient = &http.Client{Timeout: 5 * time.Second, Transport: metricsTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

type nodeMetrics struct {
	Name    string     `json:"name"`
	Up      *bool      `json:"up"`
	CPU     *float64   `json:"cpu_pct"`
	Memory  *float64   `json:"mem_pct"`
	Disk    *float64   `json:"disk_pct"`
	Backup  *time.Time `json:"last_backup_at"`
	Restore *time.Time `json:"last_restore_test_at"`
}

func (s *Service) metrics(w http.ResponseWriter, r *http.Request) {
	done, interventions := s.metricOperations(utcNow().AddDate(0, 0, -30), "")
	durations := map[string]any{}
	for _, stage := range stages {
		durations[stage] = nil
	}

	reply(w, 200, map[string]any{"window_days": 30, "operations": map[string]any{
		"done": done, "without_owner_fix_pct": nil, "first_pass_checks_pct": nil, "median_lead_time_hours": nil,
		"stage_hours": durations, "deploys_failed": nil, "owner_interventions": interventions, "provider_switches": nil,
	}, "nodes": s.nodeStates(r.Context())})
}

// nodeStates is what the metrics store knows of the two servers. It is shared by the dashboard and Telegram.
func (s *Service) nodeStates(ctx context.Context) []nodeMetrics {
	nodes := []nodeMetrics{{Name: "bright"}, {Name: "handover"}}
	if s.cfg.MetricsURL != "" {
		queries := []string{
			`max by(node_role)(up{job="node-exporter"})`,
			`100 * (1 - avg by(node_role)(rate(node_cpu_seconds_total{mode="idle"}[5m])))`,
			`100 * (1 - max by(node_role)(node_memory_MemAvailable_bytes) / max by(node_role)(node_memory_MemTotal_bytes))`,
			`100 * (1 - max by(node_role)(node_filesystem_avail_bytes{mountpoint="/"}) / max by(node_role)(node_filesystem_size_bytes{mountpoint="/"}))`,
			`max by(node_role)(aitown_backup_last_success_timestamp_seconds or (aitown_backup_last_run_timestamp_seconds and on(node_role, backup) (aitown_backup_last_run_success == 1)))`,
			`max by(node_role)(aitown_backup_drill_last_success_timestamp_seconds)`,
		}
		values := make([]map[string]float64, len(queries))
		var wg sync.WaitGroup
		for n, q := range queries {
			wg.Go(func() { values[n], _ = s.queryMetric(ctx, q) })
		}
		wg.Wait()
		for n := range nodes {
			node := &nodes[n]
			num := func(index int) *float64 {
				v, ok := values[index][node.Name]
				if !ok {
					return nil
				}
				return &v
			}
			stamp := func(index int) *time.Time {
				v := num(index)
				if v == nil || *v <= 0 || *v > 253402300799 {
					return nil
				}
				return ptr(time.Unix(int64(*v), 0).UTC())
			}
			if up := num(0); up != nil {
				node.Up = ptr(*up > 0)
			}
			node.CPU, node.Memory, node.Disk = num(1), num(2), num(3)
			node.Backup, node.Restore = stamp(4), stamp(5)
		}
	}
	return nodes
}

// metricOperations is shared by the dashboard and Telegram.
func (s *Service) metricOperations(window time.Time, repo string) (done, interventions int) {
	s.viewMu.RLock()
	defer s.viewMu.RUnlock()
	for _, detail := range s.details {
		if repo != "" && !strings.EqualFold(detail.Repo, repo) {
			continue
		}
		if detail.Stage == "done" && !detail.StageSince.Before(window) {
			done++
		}
		for _, event := range detail.Events {
			if event.Kind == "blocked" && !event.At.Before(window) {
				interventions++
			}
		}
	}
	return done, interventions
}

func (s *Service) queryMetric(ctx context.Context, query string) (map[string]float64, error) {
	u, err := url.Parse(s.cfg.MetricsURL)
	if err != nil || u.User != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.Fragment != "" || u.RawQuery != "" {
		return nil, errors.New("invalid VictoriaMetrics URL")
	}
	if !strings.HasSuffix(u.Path, "/api/v1/query") {
		u.Path = strings.TrimRight(u.Path, "/") + "/api/v1/query"
	}
	u.RawQuery = url.Values{"query": {query}}.Encode()
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return nil, err
	}
	if s.cfg.MetricsToken != "" {
		req.Header.Set("Authorization", "Bearer "+s.cfg.MetricsToken)
	}
	res, err := metricsClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, errors.New("VictoriaMetrics request failed")
	}
	var data struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Value  []json.RawMessage `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&data) != nil || data.Status != "success" {
		return nil, errors.New("invalid VictoriaMetrics response")
	}
	vals := map[string]float64{}
	for _, v := range data.Data.Result {
		if len(v.Value) != 2 {
			continue
		}
		var value string
		if json.Unmarshal(v.Value[1], &value) != nil {
			continue
		}
		f, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			continue
		}
		vals[v.Metric["node_role"]] = f
	}
	return vals, nil
}
