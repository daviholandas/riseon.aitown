package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// GenericSSHProvider supports any Ubuntu 24.04 VPS without cloud-specific API automation.
type GenericSSHProvider struct {
	HubHost   string
	SpokeHost string
}

// Name implements VPSProvider.
func (g GenericSSHProvider) Name() string { return "generic" }

// Inspect implements VPSProvider by returning configured host endpoints.
func (g GenericSSHProvider) Inspect(_ context.Context, vpsID string) (VPSInfo, error) {
	id := strings.TrimSpace(vpsID)
	if id == "" {
		return VPSInfo{}, errors.New("vps id or role (hub|spoke) is required")
	}
	host := id
	switch strings.ToLower(id) {
	case "hub":
		host = g.HubHost
	case "spoke":
		host = g.SpokeHost
	}
	return VPSInfo{
		ID:       id,
		Hostname: host,
		State:    "unmanaged-api",
		OS:       "ubuntu-24.04",
	}, nil
}

// Recreate fails closed because generic SSH nodes lack automated OS reinstall APIs.
func (GenericSSHProvider) Recreate(_ context.Context, req RecreateRequest) error {
	return fmt.Errorf("provider generic does not support automated VPS recreate for %q; reinstall Ubuntu 24.04 via provider console", req.VPSID)
}
