package gost

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// ServiceStatsSnapshot holds aggregated stats fetched from GOST's loopback API.
type ServiceStatsSnapshot struct {
	Services     map[string]ServiceRuntimeStats `json:"services,omitempty"`
	TotalConns   uint64                         `json:"totalConns"`
	CurrentConns uint64                         `json:"currentConns"`
	TotalErrs    uint64                         `json:"totalErrs"`
	InputBytes   uint64                         `json:"inputBytes"`
	OutputBytes  uint64                         `json:"outputBytes"`
}

// ServiceRuntimeStats is the per-service runtime info from GOST v3 API.
type ServiceRuntimeStats struct {
	State        string `json:"state"`
	TotalConns   uint64 `json:"totalConns"`
	CurrentConns uint64 `json:"currentConns"`
	TotalErrs    uint64 `json:"totalErrs"`
	InputBytes   uint64 `json:"inputBytes"`
	OutputBytes  uint64 `json:"outputBytes"`
}

type apiClient struct {
	cfg  InternalAPIConfig
	http *http.Client
}

func newAPIClient(cfg InternalAPIConfig) *apiClient {
	return &apiClient{
		cfg:  cfg,
		http: &http.Client{Timeout: 4 * time.Second},
	}
}

func (c *apiClient) do(ctx context.Context, method, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://"+c.cfg.Addr+path, nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(c.cfg.Username, c.cfg.Password)
	return c.http.Do(req)
}

func (c *apiClient) Reload(ctx context.Context) error {
	resp, err := c.do(ctx, http.MethodPost, "/config/reload")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("gost API reload HTTP %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

func (c *apiClient) Stats(ctx context.Context) (*ServiceStatsSnapshot, error) {
	resp, err := c.do(ctx, http.MethodGet, "/config?format=json")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("gost API config HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Services []struct {
			Name   string `json:"name"`
			Status *struct {
				State string `json:"state"`
				Stats *struct {
					TotalConns   uint64 `json:"totalConns"`
					CurrentConns uint64 `json:"currentConns"`
					TotalErrs    uint64 `json:"totalErrs"`
					InputBytes   uint64 `json:"inputBytes"`
					OutputBytes  uint64 `json:"outputBytes"`
				} `json:"stats"`
			} `json:"status"`
		} `json:"services"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&payload); err != nil {
		return nil, err
	}
	snap := &ServiceStatsSnapshot{
		Services: make(map[string]ServiceRuntimeStats, len(payload.Services)),
	}
	for _, svc := range payload.Services {
		rs := ServiceRuntimeStats{}
		if svc.Status != nil {
			rs.State = svc.Status.State
			if svc.Status.Stats != nil {
				rs.TotalConns = svc.Status.Stats.TotalConns
				rs.CurrentConns = svc.Status.Stats.CurrentConns
				rs.TotalErrs = svc.Status.Stats.TotalErrs
				rs.InputBytes = svc.Status.Stats.InputBytes
				rs.OutputBytes = svc.Status.Stats.OutputBytes
			}
		}
		snap.Services[svc.Name] = rs
		snap.TotalConns += rs.TotalConns
		snap.CurrentConns += rs.CurrentConns
		snap.TotalErrs += rs.TotalErrs
		snap.InputBytes += rs.InputBytes
		snap.OutputBytes += rs.OutputBytes
	}
	return snap, nil
}
