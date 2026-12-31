// The policy is an allowlist: anything not named here is refused, including compose features that appear later.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/daviholandas/riseon.aitown/nodes/handover/release"
	"gopkg.in/yaml.v3"
)

type refusal string

func (r refusal) Error() string { return "refused by policy: " + string(r) }

var (
	name   = release.Name
	digest = regexp.MustCompile(`@sha256:[a-f0-9]{64}$`)

	topKeys     = []string{"services", "networks", "volumes"}
	serviceKeys = []string{"image", "restart", "user", "command", "entrypoint", "environment", "env_file", "volumes",
		"ports", "healthcheck", "depends_on", "read_only", "tmpfs", "cap_drop", "cap_add", "security_opt", "mem_limit",
		"cpus", "pids_limit", "networks", "labels", "working_dir", "stop_grace_period", "stop_signal", "init",
		"expose", "shm_size"}
	networkKeys = []string{"internal"} // no name, external, driver or driver_opts: networks stay private to the stack
	volumeKeys  = []string{"labels"}   // same for volumes
)

func onlyKeys(what string, m map[string]any, allowed []string) error {
	for k := range m {
		if !slices.Contains(allowed, k) && !strings.HasPrefix(k, "x-") {
			return refusal(what + ": " + k + " is not allowed")
		}
	}
	return nil
}

// checkSource runs BEFORE docker compose reads the file, so that include, extends, env_file and friends can never
// make compose (running as root) read something outside the app directory.
func checkSource(dir string, source []byte) error {
	var doc map[string]any
	d := yaml.NewDecoder(bytes.NewReader(source))
	if err := d.Decode(&doc); err != nil {
		return refusal("invalid YAML: " + err.Error())
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return refusal("more than one YAML document")
	}
	if err := onlyKeys("top level", doc, topKeys); err != nil {
		return err
	}
	for section, allowed := range map[string][]string{"services": serviceKeys, "networks": networkKeys, "volumes": volumeKeys} {
		entries, ok := doc[section].(map[string]any)
		if doc[section] != nil && !ok {
			return refusal(section + " must be a mapping")
		}
		for n, raw := range entries {
			m, ok := raw.(map[string]any)
			if raw != nil && !ok {
				return refusal(section + "." + n + " must be a mapping")
			}
			if err := onlyKeys(section+"."+n, m, allowed); err != nil {
				return err
			}
			if v := m["env_file"]; v != nil {
				list, ok := v.([]any)
				if !ok {
					list = []any{v}
				}
				for _, f := range list {
					p, ok := f.(string)
					if !ok || strings.Contains(p, "$") || !filepath.IsLocal(p) {
						return refusal(fmt.Sprintf("%s: env_file must be a plain relative path, got %v", n, f))
					}
				}
			}
		}
	}
	return nil
}

// checkEnvFile stops a .env from steering the docker client or compose itself.
func checkEnvFile(path string) error {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		k := strings.TrimPrefix(strings.TrimSpace(line), "export ")
		if strings.HasPrefix(k, "DOCKER_") || strings.HasPrefix(k, "COMPOSE_") {
			return refusal(".env may not set DOCKER_* or COMPOSE_* variables")
		}
	}
	return nil
}

type service struct {
	Image, User string
	CapAdd      []string `json:"cap_add"`
	CapDrop     []string `json:"cap_drop"`
	SecurityOpt []string `json:"security_opt"`
	MemLimit    any      `json:"mem_limit"`
	CPUs        any      `json:"cpus"`
	Pids        any      `json:"pids_limit"`
	Labels      map[string]string
	Ports       []struct {
		HostIP    string `json:"host_ip"`
		Published string
	}
	Volumes []struct {
		Type, Source string
		ReadOnly     bool `json:"read_only"`
	}
	Healthcheck *struct {
		Test    []string
		Disable bool
	}
}

func positive(v any) bool {
	n, err := strconv.ParseFloat(fmt.Sprint(v), 64)
	return err == nil && n > 0
}

func (c Config) repository(image string) bool {
	for _, p := range c.ThirdParty {
		if strings.HasPrefix(image, p) {
			return true
		}
	}
	for _, s := range c.Signed {
		if strings.HasPrefix(image, s.Prefix) {
			return true
		}
	}
	return false
}

// checkRendered checks the fully interpolated project, the exact document that will be applied.
func (c Config) checkRendered(key, dir string, rendered []byte) (images []string, err error) {
	var project struct{ Services map[string]service }
	if err := json.Unmarshal(rendered, &project); err != nil {
		return nil, err
	}
	app := c.Apps[key]
	for n, s := range project.Services {
		no := func(format string, a ...any) error { return refusal(n + ": " + fmt.Sprintf(format, a...)) }
		allowed := func(x string) bool { return slices.Contains(app.Allow[n], x) }
		uid, _, _ := strings.Cut(s.User, ":")
		switch {
		case !digest.MatchString(s.Image):
			return nil, no("image must be pinned by digest")
		case !c.repository(s.Image):
			return nil, no("image repository %s is not allowed on this node", s.Image)
		case (uid == "" || uid == "root" || strings.Trim(uid, "0") == "") && !allowed("root"):
			return nil, no("must set a non-root user")
		case !slices.Contains(s.CapDrop, "ALL"):
			return nil, no("cap_drop: [ALL] is required")
		case !positive(s.MemLimit) || !positive(s.CPUs) || !positive(s.Pids):
			return nil, no("mem_limit, cpus and pids_limit are required")
		case s.Healthcheck == nil || s.Healthcheck.Disable || len(s.Healthcheck.Test) == 0 || s.Healthcheck.Test[0] == "NONE":
			return nil, no("a healthcheck is required")
		}
		for _, capability := range s.CapAdd {
			if capability != "NET_BIND_SERVICE" && !allowed("cap:"+capability) {
				return nil, no("capability %s is not allowed", capability)
			}
		}
		for _, o := range s.SecurityOpt {
			if o != "no-new-privileges:true" {
				return nil, no("security_opt %s is not allowed", o)
			}
		}
		for l := range s.Labels {
			if strings.HasPrefix(l, "com.docker.") {
				return nil, no("label %s is reserved", l)
			}
		}
		for _, p := range s.Ports {
			port, _ := strconv.Atoi(p.Published)
			if p.HostIP != "127.0.0.1" || !slices.Contains(app.Ports, port) {
				return nil, no("port %s:%s: publish on 127.0.0.1, on a port this node assigns to %s", p.HostIP, p.Published, key)
			}
		}
		for _, v := range s.Volumes {
			switch v.Type {
			case "volume", "tmpfs":
			case "bind":
				if rel, err := filepath.Rel(dir, v.Source); err != nil || !filepath.IsLocal(rel) {
					return nil, no("bind mount %s is outside the app directory", v.Source)
				}
				// A writable one lets the service swap a subdirectory for a symlink pointing outside, which a later
				// restore of this release would then mount.
				if !v.ReadOnly {
					rel, _ := filepath.Rel(dir, v.Source)
					return nil, no("bind mount ./%s must set read_only: true (write to a named volume or tmpfs instead)", rel)
				}
			default:
				return nil, no("volume type %s is not allowed", v.Type)
			}
		}
		images = append(images, s.Image)
	}
	slices.Sort(images)
	return slices.Compact(images), nil
}
