// Command deployer keeps the handover node on what the deploy repository says: one run (systemd timer) deploys every
// changed <environment>/<app> directory after a policy check, reverts what does not stay healthy, repairs drift and
// stops removed apps.
package main

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Config lives on the node, never in the deploy repository: it is what a repository writer cannot change.
type Config struct {
	Repo, Branch, TokenFile, AgeKeyFile, StateDir, MetricsFile, StackPrefix string
	Environments                                                            []string
	DockerConfig                                                            string   // directory with the registry login (config.json, 0600)
	WaitSeconds                                                             int      // up --wait timeout
	StabilitySeconds                                                        int      // healthy and not restarted this long, after --wait
	RetrySeconds, MaxAttempts                                               int      // server-side failures: doubling delay, then rejection
	MaxRemovals                                                             int      // apps of one environment that one run may stop
	MinFreeMB                                                               uint64   // below this, no failure is blamed on the app
	ReserveMB                                                               uint64   // kept for platform containers and OS (default 2048)
	NodeMemoryMB                                                            uint64   // total node memory in MiB; 0 reads /proc/meminfo
	ThirdParty                                                              []string // allowed image repository prefixes, pinned by digest only
	Signed                                                                  []Signed // own images: one of the keys must have signed them
	Apps                                                                    map[string]App
}

type Signed struct {
	Prefix string
	Keys   []string // cosign public key files; several allow rotation, none refuses every image under the prefix
}

// App holds what one "<environment>/<app>" may do beyond the defaults.
type App struct {
	Ports []int               // loopback ports it may publish
	Allow map[string][]string // service -> "root", "cap:NAME"
}

func run(dir string, stdin []byte, env []string, name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Stdin = dir, bytes.NewReader(stdin)
	// A minimal environment: nothing from the host can be interpolated into a repository's compose file.
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}, env...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errOut.String())
		return nil, fmt.Errorf("%s: %w: %s", name, err, msg[max(0, len(msg)-400):])
	}
	return out.Bytes(), nil
}

func (c Config) git(args ...string) ([]byte, error) {
	var env []string
	if c.TokenFile != "" {
		token, err := os.ReadFile(c.TokenFile)
		if err != nil {
			return nil, err
		}
		auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + strings.TrimSpace(string(token))))
		// Through the environment, so the token never appears in argv or in .git/config.
		env = []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic " + auth}
	}
	return run("", nil, env, "git", append([]string{"--git-dir=" + filepath.Join(c.StateDir, "repo.git")}, args...)...)
}

func (c Config) fetch() error {
	if _, err := os.Stat(filepath.Join(c.StateDir, "repo.git")); err != nil {
		if _, err := c.git("init", "-q", "--bare"); err != nil {
			return err
		}
	}
	_, err := c.git("fetch", "-q", "--no-tags", c.Repo, "+refs/heads/"+c.Branch+":refs/heads/deploy")
	return err
}

// extract writes the app tree to dir. Only regular files are accepted: no symlinks and no submodules.
func (c Config) extract(tree, dir string) error {
	list, err := c.git("ls-tree", "-r", tree)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(strings.TrimSpace(string(list)), "\n") {
		if !strings.HasPrefix(line, "100644 ") && !strings.HasPrefix(line, "100755 ") {
			return refusal("symlink or submodule in the app directory: " + line)
		}
	}
	raw, err := c.git("archive", "--format=tar", tree)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	for r := tar.NewReader(bytes.NewReader(raw)); ; {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if !filepath.IsLocal(h.Name) {
			return refusal("unsafe path " + h.Name)
		}
		p := filepath.Join(dir, h.Name)
		data, err := io.ReadAll(r)
		if err == nil {
			err = os.MkdirAll(filepath.Dir(p), 0o755) // readable by non-root containers through the bind mount only
		}
		if err == nil {
			err = os.WriteFile(p, data, os.FileMode(h.Mode)&0o755)
		}
		if err != nil {
			return err
		}
	}
}

// docker runs the docker CLI (and, through registryEnv, cosign) with the registry login: a file, never argv.
func (c Config) docker(dir string, args ...string) ([]byte, error) {
	return run(dir, nil, c.registryEnv(), "docker", args...)
}

func (c Config) registryEnv() []string {
	if c.DockerConfig == "" {
		return nil
	}
	return []string{"DOCKER_CONFIG=" + c.DockerConfig}
}

func (c Config) compose(stack, dir string, args ...string) ([]byte, error) {
	return c.docker(dir, append([]string{"compose", "-p", stack, "--project-directory", dir}, args...)...)
}

// release runs a compose command on the checked, rendered file of a release directory.
func (c Config) release(stack, dir string, args ...string) ([]byte, error) {
	return c.compose(stack, dir, append([]string{"--env-file", "/dev/null", "-f", filepath.Join(dir, "compose.json")}, args...)...)
}

// prepare builds the checked, rendered release in dir and returns its memory limit sum in MiB.
// A refusal is final for this content; overBudget and other errors are not.
func (c Config) prepare(key, stack, tree, dir string) (uint64, error) {
	if err := c.extract(tree, dir); err != nil {
		return 0, err
	}
	source, err := os.ReadFile(filepath.Join(dir, "compose.yaml"))
	if err != nil {
		return 0, refusal("compose.yaml is missing")
	}
	if err := checkSource(dir, source); err != nil {
		return 0, err
	}
	if env, err := os.ReadFile(filepath.Join(dir, ".env")); err == nil && bytes.Contains(env, []byte("sops_")) {
		if _, err := run(dir, nil, []string{"SOPS_AGE_KEY_FILE=" + c.AgeKeyFile}, "sops", "decrypt", "-i",
			"--input-type", "dotenv", "--output-type", "dotenv", ".env"); err != nil {
			return 0, err
		}
	}
	if err := os.Chmod(filepath.Join(dir, ".env"), 0o600); err != nil && !os.IsNotExist(err) {
		return 0, err
	}
	if err := checkEnvFile(filepath.Join(dir, ".env")); err != nil {
		return 0, err
	}
	out, err := c.compose(stack, dir, "-f", filepath.Join(dir, "compose.yaml"), "config", "--format", "json")
	if err != nil {
		return 0, err
	}
	images, err := c.checkRendered(key, dir, out)
	if err != nil {
		return 0, err
	}
	needMB, err := renderedMemoryMB(out)
	if err != nil {
		return 0, err
	}
	if err := c.checkBudget(key, stack, needMB); err != nil {
		return 0, err
	}
	for _, image := range images {
		if err := c.verify(image); err != nil {
			return 0, err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.json"), out, 0o600); err != nil {
		return 0, err
	}
	_, err = c.release(stack, dir, "pull", "-q", "--policy", "missing")
	return needMB, err
}

// apps lists the application directories of an environment in the fetched revision.
func (c Config) apps(env string) (apps []string, err error) {
	out, err := c.git("ls-tree", "-d", "--name-only", "deploy", env+"/")
	for _, path := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if app := strings.TrimPrefix(path, env+"/"); app != "" {
			apps = append(apps, app)
		}
	}
	return apps, err
}

func (c Config) Run() error {
	if err := os.MkdirAll(c.StateDir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(c.StateDir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil // another run is deploying
	}
	// A failed fetch changes nothing: the last fetched revision stays the desired one and nothing is removed.
	fetchErr := c.fetch()
	errs := []error{fetchErr}
	// Without a daemon no attempt is spent: nothing that could be tried would say anything about the content.
	_, dockerErr := c.docker("", "version", "--format", "{{.Server.Version}}")
	errs = append(errs, dockerErr)
	_, noRevision := c.git("rev-parse", "--verify", "-q", "deploy")
	for _, env := range c.Environments {
		if dockerErr != nil || noRevision != nil {
			break
		}
		apps, err := c.apps(env)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, app := range apps {
			if !name.MatchString(app) {
				errs = append(errs, fmt.Errorf("invalid app directory name %q", app))
				continue
			}
			errs = append(errs, c.deploy(env+"/"+app))
		}
		if fetchErr == nil {
			errs = append(errs, c.removeMissing(env, apps))
		}
	}
	if c.MetricsFile != "" {
		metrics := fmt.Sprintf("aitown_deployer_fetch_success %d\naitown_deployer_docker_success %d\n"+
			"aitown_deployer_last_run_timestamp_seconds %d\n", bit(fetchErr == nil), bit(dockerErr == nil), time.Now().Unix())
		for stack, st := range c.states() {
			if st.Status == removed {
				metrics += fmt.Sprintf("aitown_deploy_removed{stack=%q} 1\n", stack)
			} else {
				metrics += fmt.Sprintf("aitown_deploy_ok{stack=%q,status=%q} %d\n", stack, st.Status, bit(st.Status == "ok"))
			}
		}
		errs = append(errs, os.WriteFile(c.MetricsFile, []byte(metrics), 0o644))
	}
	return errors.Join(errs...)
}

func bit(b bool) int {
	if b {
		return 1
	}
	return 0
}

// load reads the node configuration over the defaults.
func load(path string) (Config, error) {
	c := Config{Branch: "main", WaitSeconds: 180, StabilitySeconds: 120, RetrySeconds: 60, MaxAttempts: 8,
		MaxRemovals: 2, MinFreeMB: 1024, ReserveMB: defaultReserveMB}
	raw, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return c, d.Decode(&c)
}

func main() {
	// Release files are read by non-root containers through bind mounts; the 0700 state directory keeps the host out.
	syscall.Umask(0o022)
	path := "/etc/aitown-handover/deployer.json"
	if len(os.Args) > 1 {
		path = os.Args[1]
	}
	c, err := load(path)
	if err == nil {
		err = c.Run()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "deployer:", err)
		os.Exit(1)
	}
}
