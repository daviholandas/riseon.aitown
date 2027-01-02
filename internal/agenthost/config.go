// Package agenthost runs a single image-selected CLI for each host connection.
package agenthost

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Config is the image's agent.json: {"program":"/absolute/path", "allow_env":["NAME"],
// "env":{"NAME":"value"}, "login":["/absolute/status-command","arg"],
// "version":["/absolute/version-command","arg"], "max_processes":64}.
// Commands are argv arrays, never shell fragments. "{{work_dir}}" in a value of env is the private directory of the
// run: a CLI without a login uses it as HOME, so that its runs share nothing. no_login is for that CLI: it always
// counts as signed in, and only its check says whether it works. Any other CLI needs a login command.
// reset has path patterns that are removed, and files has destinations copied from a source, both whenever no
// process runs: at start, before a process and after the last one. It is for a CLI that keeps the data of its
// runs, and reads its settings, beside its login.
type Config struct {
	Program      string            `json:"program"`
	AllowEnv     []string          `json:"allow_env"`
	Env          map[string]string `json:"env"`
	Login        []string          `json:"login"`
	NoLogin      bool              `json:"no_login"`
	Version      []string          `json:"version"`
	MaxProcesses int               `json:"max_processes"`
	Reset        []string          `json:"reset"`
	Files        map[string]string `json:"files"`
}

func LoadConfig(path string) (Config, error) {
	var c Config
	f, e := os.Open(path)
	if e != nil {
		return c, e
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if e = dec.Decode(&c); e != nil {
		return c, e
	}
	if !filepath.IsAbs(c.Program) || c.MaxProcesses < 1 {
		return c, errors.New("invalid program or process limit")
	}
	if c.NoLogin == (len(c.Login) > 0) {
		return c, errors.New("either a login command or no_login is required")
	}
	for _, v := range append(append([]string{}, c.Login...), c.Version...) {
		if strings.ContainsRune(v, 0) {
			return c, errors.New("invalid command")
		}
	}
	for _, cmd := range [][]string{c.Login, c.Version} {
		if len(cmd) > 0 && !filepath.IsAbs(cmd[0]) {
			return c, errors.New("command must be absolute")
		}
	}
	for _, pattern := range c.Reset {
		if _, err := filepath.Match(pattern, ""); err != nil || !filepath.IsAbs(pattern) || filepath.Clean(pattern) != pattern || pattern == "/" {
			return c, errors.New("invalid reset path")
		}
	}
	for dest, source := range c.Files {
		if !filepath.IsAbs(dest) || !filepath.IsAbs(source) {
			return c, errors.New("file paths must be absolute")
		}
	}
	for k, v := range c.Env {
		if !validEnv(k) || strings.ContainsRune(v, 0) {
			return c, errors.New("invalid fixed environment")
		}
	}
	for _, k := range c.AllowEnv {
		if !validEnv(k) {
			return c, errors.New("invalid allowed variable")
		}
		if _, ok := c.Env[k]; ok {
			return c, errors.New("fixed variable in allowlist")
		}
	}
	return c, nil
}
func validEnv(k string) bool { return k != "" && !strings.ContainsAny(k, "=\x00") }
