package bright

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestComposeSecurityBoundaries(t *testing.T) {
	var compose struct {
		Networks map[string]struct {
			Internal bool
		}
		Services map[string]struct {
			Image       string
			Build       any
			Environment map[string]any
			Volumes     []string
			EnvFile     []struct{ Path string } `yaml:"env_file"`
			Networks    yaml.Node
			NetworkMode string `yaml:"network_mode"`
			Ports       []any
			Privileged  bool
			ReadOnly    bool     `yaml:"read_only"`
			CapDrop     []string `yaml:"cap_drop"`
		}
	}
	// Both phases must hold the same boundaries; unmarshalling the second file adds to the same maps.
	var raw []byte
	var err error
	for _, file := range []string{"compose.yaml", "compose.factory.yaml"} {
		if raw, err = os.ReadFile("../../nodes/bright/" + file); err != nil {
			t.Fatal(err)
		}
		if err := yaml.Unmarshal(raw, &compose); err != nil {
			t.Fatal(err)
		}
	}
	var lock struct {
		Images []struct{ Image, Digest string }
	}
	raw, err = os.ReadFile("../../security/images.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(raw, &lock); err != nil {
		t.Fatal(err)
	}
	locked := make(map[string]string, len(lock.Images))
	for _, entry := range lock.Images {
		locked[entry.Image] = entry.Digest
	}

	pins := regexp.MustCompile(`@(?:sha256:[a-f0-9]{64}|\$\{AITOWN_[A-Z_]+_DIGEST:\?[^}]+\})$`)
	for name, svc := range compose.Services {
		if !pins.MatchString(svc.Image) || svc.Build != nil {
			t.Errorf("%s must use a digest-pinned prebuilt image", name)
		}
		if image, digest, ok := strings.Cut(svc.Image, "@sha256:"); ok && locked[image] != "sha256:"+digest {
			t.Errorf("%s digest differs from security/images.lock.yaml", name)
		}
		if svc.Privileged {
			t.Errorf("%s must not use privileged mode", name)
		}
		for _, mount := range svc.Volumes {
			if strings.Contains(mount, "docker.sock") && name != "sandbox-broker" {
				t.Errorf("%s can reach the Docker socket", name)
			}
		}
	}

	hermes := compose.Services["hermes"]
	var networks []string
	if err := hermes.Networks.Decode(&networks); err != nil {
		t.Fatal(err)
	}
	if hermes.NetworkMode != "" || !slices.Contains(networks, "hermes-net") {
		t.Fatal("Hermes must connect to the gateway through hermes-net")
	}
	for _, name := range networks {
		if !compose.Networks[name].Internal {
			t.Errorf("Hermes network %s allows direct egress", name)
		}
	}
	for _, file := range hermes.EnvFile {
		if file.Path != "./hermes/.env" && file.Path != "./hermes/credential-gateway.env" {
			t.Errorf("unexpected Hermes env file %s", file.Path)
		}
	}
	for key := range hermes.Environment {
		if strings.HasSuffix(key, "_API_KEY") || strings.HasSuffix(key, "_TOKEN") {
			t.Errorf("credential %s in Hermes Compose environment", key)
		}
	}
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY"} {
		if hermes.Environment[key] != "http://aitown-hermes-egress-proxy:3128" {
			t.Errorf("%s must point to the allowlisted Hermes proxy", key)
		}
	}
	if !compose.Networks["sandbox-net"].Internal || compose.Services["sandbox-broker"].Environment["BROKER_RUNTIME"] != "runsc" {
		t.Fatal("workers must use the isolated runsc sandbox")
	}
	for _, name := range []string{"credential-gateway", "hermes-egress-proxy", "sandbox-egress-proxy"} {
		svc, exists := compose.Services[name]
		if !exists || len(svc.Ports) != 0 || !svc.ReadOnly || !slices.Contains(svc.CapDrop, "ALL") {
			t.Errorf("%s must have a read-only root and no published ports or capabilities", name)
		}
	}
}

// Phase 1 (the private network, metrics and backup) starts without any image of ours or any LLM or Telegram credential.
func TestPhaseOneNeedsNoFactoryVariable(t *testing.T) {
	raw, err := os.ReadFile("../../nodes/bright/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	allowed := []string{"BRIGHT_PUBLIC_IP", "BRIGHT_TAILNET_IP", "INTERNAL_DOMAIN", "CLOUDFLARE_DNS_API_TOKEN", "METRICS_INGEST_TOKEN"}
	for _, m := range regexp.MustCompile(`\$\{([A-Z_][A-Z0-9_]*)`).FindAllStringSubmatch(string(raw), -1) {
		if !slices.Contains(allowed, m[1]) {
			t.Errorf("phase 1 compose file requires ${%s}", m[1])
		}
	}
}
