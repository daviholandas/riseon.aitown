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
// Commands are argv arrays, never shell fragments. An empty login means its status is unknown.
type Config struct {
	Program      string            `json:"program"`
	AllowEnv     []string          `json:"allow_env"`
	Env          map[string]string `json:"env"`
	Login        []string          `json:"login"`
	Version      []string          `json:"version"`
	MaxProcesses int               `json:"max_processes"`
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
