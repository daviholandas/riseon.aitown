// Package provider abstracts VPS host and public DNS control plane providers.
package provider

import "context"

// VPSInfo summarizes the runtime state of a managed VPS node.
type VPSInfo struct {
	ID       string `json:"id"`
	Hostname string `json:"hostname,omitempty"`
	State    string `json:"state"`
	IPv4     string `json:"ipv4,omitempty"`
	IPv6     string `json:"ipv6,omitempty"`
	OS       string `json:"os,omitempty"`
}

// RecreateRequest parameterizes a clean VPS OS reinstall.
type RecreateRequest struct {
	VPSID               string
	TemplateID          int
	PostInstallScriptID int
	Password            string
}

// VPSProvider exposes lifecycle operations supported by an infrastructure API or SSH fallback.
type VPSProvider interface {
	Name() string
	Inspect(ctx context.Context, vpsID string) (VPSInfo, error)
	Recreate(ctx context.Context, req RecreateRequest) error
}
