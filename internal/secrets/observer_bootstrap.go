package secrets

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	observerTokenCommand = "sudo -n k3s kubectl -n monitoring create token hermes-observer --duration=8760h"
	observerCACommand    = `sudo -n k3s kubectl config view --raw -o jsonpath='{.clusters[0].cluster.certificate-authority-data}'`
	vmReaderUser         = "hub-reader"
	vmWriterUser         = "hub-metrics"
)

var jwtRE = regexp.MustCompile(`^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$`)

// BootstrapObserverOptions configures the provisioning of the Spoke read credentials used by the factory Monitor.
type BootstrapObserverOptions struct {
	Repo string
	// RunSpoke runs a command on the Spoke and returns its stdout (hardened SSH).
	RunSpoke func(ctx context.Context, command string) (string, error)
	RunSops  CommandRunner
}

// BootstrapObserverReport never carries secret values.
type BootstrapObserverReport struct {
	Status          string   `json:"status"`
	UpdatedProfiles []string `json:"updated_profiles"`
	ReadUserAdded   bool     `json:"read_user_added"`
	TokenExpires    string   `json:"token_expires,omitempty"`
}

// BootstrapObserver mints a bounded `hermes-observer` token, reads the K3s CA, ensures the query-only vmauth user
// and stores all three in the existing SOPS profiles. Rerun it to rotate the observer token.
func BootstrapObserver(ctx context.Context, opts BootstrapObserverOptions) (BootstrapObserverReport, error) {
	var rep BootstrapObserverReport
	if opts.RunSpoke == nil {
		return rep, errors.New("a Spoke command runner is required")
	}
	gwPath, gwData, err := decryptStringData(ctx, opts, CredentialGatewayProfile)
	if err != nil {
		return rep, err
	}
	vmPath, vmData, err := decryptStringData(ctx, opts, "spoke-vmauth")
	if err != nil {
		return rep, err
	}
	authYAML, readToken, added, err := ensureVMReader(vmData["auth.yml"])
	if err != nil {
		return rep, err
	}

	// Remote errors are not wrapped: they could echo command output.
	token, err := opts.RunSpoke(ctx, observerTokenCommand)
	token = strings.TrimSpace(token)
	if err != nil || !jwtRE.MatchString(token) {
		return rep, errors.New("could not mint the hermes-observer token on the Spoke (is spoke/policies/rbac-hermes.yaml synced?)")
	}
	ca, err := opts.RunSpoke(ctx, observerCACommand)
	ca = strings.TrimSpace(ca)
	if pem, decErr := base64.StdEncoding.DecodeString(ca); err != nil || decErr != nil || !x509.NewCertPool().AppendCertsFromPEM(pem) {
		return rep, errors.New("could not read the K3s API CA on the Spoke")
	}

	if added {
		vmData["auth.yml"] = authYAML
		if err := updateEncryptedStringData(ctx, opts.RunSops, vmPath, vmData); err != nil {
			return rep, err
		}
		rep.UpdatedProfiles = append(rep.UpdatedProfiles, "spoke-vmauth")
		rep.ReadUserAdded = true
	}
	gwData[observerTokenKey], gwData[observerCAKey], gwData[vmReadTokenKey] = token, ca, readToken
	if err := updateEncryptedStringData(ctx, opts.RunSops, gwPath, gwData); err != nil {
		return rep, err
	}
	rep.UpdatedProfiles = append(rep.UpdatedProfiles, CredentialGatewayProfile)
	rep.Status = "encrypted"
	rep.TokenExpires = jwtExpiry(token)
	return rep, nil
}

func decryptStringData(ctx context.Context, opts BootstrapObserverOptions, name string) (string, map[string]string, error) {
	prof, err := FindProfile(opts.Repo, name)
	if err != nil {
		return "", nil, err
	}
	if _, err := os.Stat(prof.FilePath); err != nil {
		return "", nil, fmt.Errorf("profile %s is missing; run aitown configure secrets init first", name)
	}
	plain, err := Decrypt(ctx, opts.RunSops, prof.FilePath)
	if err != nil {
		return "", nil, fmt.Errorf("cannot decrypt %s", name)
	}
	var doc struct {
		StringData map[string]string `yaml:"stringData"`
	}
	if yaml.Unmarshal([]byte(plain), &doc) != nil {
		return "", nil, fmt.Errorf("cannot parse %s", name)
	}
	if doc.StringData == nil {
		doc.StringData = map[string]string{}
	}
	return prof.FilePath, doc.StringData, nil
}

// ensureVMReader returns the auth config with a query-only user, reusing an existing valid read token.
func ensureVMReader(authYAML string) (string, string, bool, error) {
	invalid := errors.New("spoke-vmauth auth.yml is not a valid vmauth user list")
	var cfg map[string]any
	if yaml.Unmarshal([]byte(authYAML), &cfg) != nil {
		return "", "", false, invalid
	}
	users, ok := cfg["users"].([]any)
	if !ok || len(users) == 0 {
		return "", "", false, invalid
	}
	var writeToken, readToken string
	readers := 0
	readerMap := []any{map[string]any{
		"src_paths":  []any{"/api/v1/query"},
		"url_prefix": "http://vmsingle-vm.monitoring.svc:8429/",
	}}
	for _, raw := range users {
		user, ok := raw.(map[string]any)
		if !ok {
			return "", "", false, invalid
		}
		token, _ := user["bearer_token"].(string)
		switch user["name"] {
		case vmWriterUser:
			writeToken = token
		case vmReaderUser:
			readers++
			if readers > 1 || len(user) != 3 || !reflect.DeepEqual(user["url_map"], readerMap) {
				return "", "", false, errors.New("hub-reader must allow only the instant query path to vmsingle")
			}
			readToken = token
		}
	}
	if !tokenPattern.MatchString(writeToken) {
		return "", "", false, errors.New("hub-metrics writer token is missing or invalid")
	}
	if readToken != "" {
		if !tokenPattern.MatchString(readToken) || readToken == writeToken {
			return "", "", false, errors.New("the hub-reader token must be a 64-hex value distinct from the writer token")
		}
		return authYAML, readToken, false, nil
	}
	readToken = randomHex()
	cfg["users"] = append(users, map[string]any{
		"name":         vmReaderUser,
		"bearer_token": readToken,
		"url_map": []any{map[string]any{
			"src_paths":  []any{"/api/v1/query"},
			"url_prefix": "http://vmsingle-vm.monitoring.svc:8429/",
		}},
	})
	out, err := yaml.Marshal(cfg)
	if err != nil {
		return "", "", false, invalid
	}
	return string(out), readToken, true, nil
}

func jwtExpiry(token string) string {
	parts := strings.Split(token, ".")
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err != nil || json.Unmarshal(raw, &claims) != nil || claims.Exp <= 0 {
		return ""
	}
	return time.Unix(claims.Exp, 0).UTC().Format(time.RFC3339)
}
