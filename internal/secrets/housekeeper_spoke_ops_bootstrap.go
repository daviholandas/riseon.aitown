package secrets

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	// HousekeeperSpokeOpsProfile is the optional root-only Hub profile read by `aitown-hk-ops spoke-*`.
	HousekeeperSpokeOpsProfile = "hub-housekeeper-spoke-ops"

	spokeOpsTokenCommand = "sudo -n k3s kubectl -n monitoring create token housekeeper-ops --duration=8760h"
	spokeOpsTokenKey     = "SPOKE_OPS_TOKEN"
	spokeOpsCAKey        = "SPOKE_OPS_CA"
)

// BootstrapHousekeeperOpsOptions configures the provisioning of the Spoke credential of the fixed Housekeeper actions.
type BootstrapHousekeeperOpsOptions struct {
	Repo string
	// RunSpoke runs a command on the Spoke and returns its stdout (hardened SSH).
	RunSpoke func(ctx context.Context, command string) (string, error)
	RunSops  CommandRunner
	// AgeRecipient resolves the recipient; it is only called when the profile does not exist yet.
	AgeRecipient func() (string, error)
}

// BootstrapHousekeeperOpsReport never carries secret values.
type BootstrapHousekeeperOpsReport struct {
	Status       string `json:"status"`
	Profile      string `json:"profile"`
	Created      bool   `json:"created"`
	TokenExpires string `json:"token_expires,omitempty"`
}

// BootstrapHousekeeperOps mints a bounded `housekeeper-ops` token, reads the K3s CA and stores both encrypted.
// Rerun it to rotate the token.
func BootstrapHousekeeperOps(ctx context.Context, opts BootstrapHousekeeperOpsOptions) (BootstrapHousekeeperOpsReport, error) {
	rep := BootstrapHousekeeperOpsReport{Profile: HousekeeperSpokeOpsProfile}
	if opts.RunSpoke == nil {
		return rep, errors.New("a Spoke command runner is required")
	}
	prof, err := FindProfile(opts.Repo, HousekeeperSpokeOpsProfile)
	if err != nil {
		return rep, err
	}
	_, statErr := os.Stat(prof.FilePath)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return rep, statErr
	}
	exists := statErr == nil

	// Remote errors are not wrapped: they could echo command output.
	token, err := opts.RunSpoke(ctx, spokeOpsTokenCommand)
	token = strings.TrimSpace(token)
	if err != nil || !jwtRE.MatchString(token) {
		return rep, errors.New("could not mint the housekeeper-ops token on the Spoke (is spoke/policies/rbac-housekeeper-ops.yaml synced?)")
	}
	ca, err := opts.RunSpoke(ctx, observerCACommand)
	ca = strings.TrimSpace(ca)
	if pem, decErr := base64.StdEncoding.DecodeString(ca); err != nil || decErr != nil || !x509.NewCertPool().AppendCertsFromPEM(pem) {
		return rep, errors.New("could not read the K3s API CA on the Spoke")
	}
	fields := map[string]string{spokeOpsTokenKey: token, spokeOpsCAKey: ca}

	if exists {
		err = updateEncryptedStringData(ctx, opts.RunSops, prof.FilePath, fields)
	} else {
		err = createSpokeOpsProfile(ctx, opts, prof, fields)
	}
	if err != nil {
		return rep, err
	}
	rep.Created = !exists
	rep.Status = "encrypted"
	rep.TokenExpires = jwtExpiry(token)
	return rep, nil
}

// createSpokeOpsProfile fills the example manifest in memory; plaintext never reaches the disk.
func createSpokeOpsProfile(ctx context.Context, opts BootstrapHousekeeperOpsOptions, prof Profile, fields map[string]string) error {
	raw, err := os.ReadFile(filepath.Join(opts.Repo, "secrets", "examples", HousekeeperSpokeOpsProfile+".example.yaml"))
	if err != nil {
		return fmt.Errorf("read %s example template: %w", prof.Name, err)
	}
	var doc map[string]any
	if yaml.Unmarshal(raw, &doc) != nil || doc == nil {
		return fmt.Errorf("cannot parse %s example template", prof.Name)
	}
	doc["stringData"] = fields
	plain, err := yaml.Marshal(doc)
	if err != nil {
		return fmt.Errorf("cannot build %s", prof.Name)
	}
	if opts.AgeRecipient == nil {
		return errors.New("an age recipient is required to create the profile")
	}
	recipient, err := opts.AgeRecipient()
	if err != nil {
		return err
	}
	return EncryptYAMLProfile(ctx, opts.RunSops, prof, recipient, plain)
}
