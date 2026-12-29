// Command deployer is a PROTOTYPE alternative to doco-cd + socket proxy + rollback guard: one run (systemd timer)
// deploys every changed <environment>/<app> directory of the deploy repository, after a policy check.
package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Config lives on the node, never in the deploy repository: it is what a repository writer cannot change.
type Config struct {
	Repo, Branch, TokenFile, AgeKeyFile, StateDir, MetricsFile, StackPrefix string
	Environments                                                            []string
	WaitSeconds                                                             int
	ThirdParty                                                              []string // allowed image repository prefixes, pinned by digest only
	Signed                                                                  []Signed // own images: cosign must accept them
	Apps                                                                    map[string]App
}

type Signed struct {
	Prefix     string
	VerifyArgs []string // passed to `cosign verify`, e.g. the workflow identity and OIDC issuer
}

// App holds what one "<environment>/<app>" may do beyond the defaults.
type App struct {
	Ports []int               // loopback ports it may publish
	Allow map[string][]string // service -> "root", "cap:NAME"
}

type State struct {
	Applied, Deploying, Status, Cause, Seen string
	Release                                 string // directory of the applied release
	Rejected                                []string
	Time                                    time.Time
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
			err = os.WriteFile(p, data, 0o644)
		}
		if err != nil {
			return err
		}
	}
}

func (c Config) compose(stack, dir string, args ...string) ([]byte, error) {
	base := []string{"compose", "-p", stack, "--project-directory", dir}
	return run(dir, nil, nil, "docker", append(base, args...)...)
}

func (c Config) up(stack, dir string) error {
	_, err := c.compose(stack, dir, "--env-file", "/dev/null", "-f", filepath.Join(dir, "compose.json"),
		"up", "-d", "--remove-orphans", "--wait", "--wait-timeout", strconv.Itoa(c.WaitSeconds))
	return err
}

// prepare builds the checked, rendered release in dir. A refusal is final for this content; other errors are retried.
func (c Config) prepare(key, stack, tree, dir string) error {
	if err := c.extract(tree, dir); err != nil {
		return err
	}
	source, err := os.ReadFile(filepath.Join(dir, "compose.yaml"))
	if err != nil {
		return refusal("compose.yaml is missing")
	}
	if err := checkSource(dir, source); err != nil {
		return err
	}
	if env, err := os.ReadFile(filepath.Join(dir, ".env")); err == nil && bytes.Contains(env, []byte("sops_")) {
		if _, err := run(dir, nil, []string{"SOPS_AGE_KEY_FILE=" + c.AgeKeyFile}, "sops", "decrypt", "-i",
			"--input-type", "dotenv", "--output-type", "dotenv", ".env"); err != nil {
			return err
		}
	}
	if err := checkEnvFile(filepath.Join(dir, ".env")); err != nil {
		return err
	}
	out, err := c.compose(stack, dir, "-f", filepath.Join(dir, "compose.yaml"), "config", "--format", "json")
	if err != nil {
		return err
	}
	images, err := c.checkRendered(key, dir, out)
	if err != nil {
		return err
	}
	for _, image := range images {
		for _, s := range c.Signed {
			if strings.HasPrefix(image, s.Prefix) {
				if _, err := run("", nil, nil, "cosign", append(append([]string{"verify"}, s.VerifyArgs...), image)...); err != nil {
					return fmt.Errorf("signature of %s not verified: %w", image, err)
				}
			}
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.json"), out, 0o600); err != nil {
		return err
	}
	_, err = c.compose(stack, dir, "--env-file", "/dev/null", "-f", filepath.Join(dir, "compose.json"), "pull", "-q", "--policy", "missing")
	return err
}

func (c Config) deploy(key string) error {
	stack := c.StackPrefix + strings.ReplaceAll(key, "/", "-")
	home := filepath.Join(c.StateDir, "apps", stack)
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	var st State
	if raw, err := os.ReadFile(filepath.Join(home, "state.json")); err == nil {
		if err := json.Unmarshal(raw, &st); err != nil {
			return err
		}
	}
	save := func(status, cause string) error {
		if st.Status != status || st.Cause != cause {
			st.Status, st.Cause, st.Time = status, cause, time.Now().UTC()
		}
		raw, _ := json.MarshalIndent(st, "", "  ")
		tmp := filepath.Join(home, "state.tmp")
		if err := os.WriteFile(tmp, raw, 0o600); err != nil {
			return err
		}
		return os.Rename(tmp, filepath.Join(home, "state.json"))
	}
	// The tree hash of the app directory: commits that do not touch it change nothing.
	out, err := c.git("rev-parse", "deploy:"+key)
	if err != nil {
		return err
	}
	tree := strings.TrimSpace(string(out))
	st.Seen = tree
	if st.Applied == tree && st.Deploying == "" {
		return save("ok", "")
	}
	// A rejection holds for this content under this host policy; changing the policy re-evaluates it.
	policy, _ := json.Marshal([]any{c.ThirdParty, c.Signed, c.Apps[key]})
	rejection := fmt.Sprintf("%s+%x", tree, sha256.Sum256(policy))
	if slices.Contains(st.Rejected, rejection) {
		return save(st.Status, st.Cause)
	}
	// Every attempt gets its own directory: a container may still be bind-mounted to an earlier one, and recreating
	// that path would leave it looking at a deleted directory.
	dir := filepath.Join(home, fmt.Sprintf("%.12s-%d", tree, time.Now().UnixNano()))
	if err := c.prepare(key, stack, tree, dir); err != nil {
		_ = os.RemoveAll(dir)
		var no refusal
		if errors.As(err, &no) {
			st.Rejected = append(st.Rejected, rejection)
			return save("refused", err.Error())
		}
		return errors.Join(err, save("error", err.Error()))
	}
	st.Deploying = tree
	if err := save("deploying", ""); err != nil {
		return err
	}
	if err := c.up(stack, dir); err != nil {
		st.Rejected, st.Deploying = append(st.Rejected, rejection), ""
		cause := err.Error()
		if st.Applied == "" {
			_, downErr := c.compose(stack, dir, "--env-file", "/dev/null", "-f", filepath.Join(dir, "compose.json"), "down")
			return errors.Join(downErr, save("failed", cause))
		}
		if back := c.up(stack, filepath.Join(home, st.Release)); back != nil {
			return errors.Join(back, save("broken", cause+"; rollback failed: "+back.Error()))
		}
		_ = os.RemoveAll(dir)
		return save("rolled_back", cause)
	}
	st.Applied, st.Release, st.Deploying = tree, filepath.Base(dir), ""
	entries, _ := os.ReadDir(home)
	for _, e := range entries {
		if e.IsDir() && e.Name() != st.Release {
			_ = os.RemoveAll(filepath.Join(home, e.Name()))
		}
	}
	return save("ok", "")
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
	// A failed fetch changes nothing: what runs stays running.
	fetchErr := c.fetch()
	var errs []error
	var metrics strings.Builder
	fmt.Fprintf(&metrics, "aitown_deployer_fetch_success %d\naitown_deployer_last_run_timestamp_seconds %d\n",
		map[bool]int{true: 1}[fetchErr == nil], time.Now().Unix())
	for _, env := range c.Environments {
		if fetchErr != nil {
			break
		}
		// An environment that does not exist in the repository is just empty.
		out, err := c.git("ls-tree", "-d", "--name-only", "deploy", env+"/")
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, path := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			app := strings.TrimPrefix(path, env+"/")
			if app == "" {
				continue
			}
			if !name.MatchString(app) {
				errs = append(errs, fmt.Errorf("invalid app directory name %q", app))
				continue
			}
			errs = append(errs, c.deploy(env+"/"+app))
		}
	}
	states, _ := filepath.Glob(filepath.Join(c.StateDir, "apps", "*", "state.json"))
	for _, p := range states {
		var st State
		raw, err := os.ReadFile(p)
		if err == nil && json.Unmarshal(raw, &st) == nil {
			fmt.Fprintf(&metrics, "aitown_deploy_ok{stack=%q,status=%q} %d\n", filepath.Base(filepath.Dir(p)), st.Status,
				map[bool]int{true: 1}[st.Status == "ok"])
		}
	}
	if c.MetricsFile != "" {
		errs = append(errs, os.WriteFile(c.MetricsFile, []byte(metrics.String()), 0o644))
	}
	return errors.Join(append(errs, fetchErr)...)
}

func main() {
	path := "/etc/aitown-products/deployer.json"
	if len(os.Args) > 1 {
		path = os.Args[1]
	}
	raw, err := os.ReadFile(path)
	c := Config{Branch: "main", WaitSeconds: 180}
	if err == nil {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		err = d.Decode(&c)
	}
	if err == nil {
		err = c.Run()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "deployer:", err)
		os.Exit(1)
	}
}
