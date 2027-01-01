package main

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestRootCommandTreeIsFlatAndDiscoverable(t *testing.T) {
	want := map[string]bool{"agent": true, "node": true, "provision": true, "secrets": true, "setup": true, "ssh": true, "status": true}
	seen := map[string]bool{}
	for _, c := range rootCmd.Commands() {
		if c.Name() == "help" || c.Name() == "completion" {
			continue
		}
		seen[c.Name()] = true
		if !want[c.Name()] {
			t.Errorf("unexpected top-level command %q: add it to the tree on purpose", c.Name())

		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("missing top-level command %q", name)
		}
	}
}

// A command nobody can find in --help is a hidden contract: Makefile, Ansible and agents would depend on it silently.
func TestNoCommandIsHiddenAndEveryCommandIsDescribed(t *testing.T) {
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, s := range c.Commands() {
			if s.Hidden {
				t.Errorf("%s is hidden: every command must be listed in --help", s.CommandPath())
			}
			if strings.TrimSpace(s.Short) == "" {
				t.Errorf("%s has no short description", s.CommandPath())
			}
			walk(s)
		}
	}
	walk(rootCmd)
}

// Commands that were merged away must stay gone, so there is one canonical path per task.
func TestRemovedCommandsStayRemoved(t *testing.T) {
	for _, path := range [][]string{{"configure"}, {"provision", "init"}, {"provision", "sync"}, {"provision", "preflight"}, {"provision", "tailnet", "join"}, {"security"}, {"kubeconfig"}, {"tunnel"}, {"factory"}, {"gitops"}, {"release"}} {
		if c, _, err := rootCmd.Find(path); err == nil && c != rootCmd && c.CommandPath() == "aitown "+strings.Join(path, " ") {
			t.Errorf("%s must not exist", strings.Join(path, " "))
		}
	}
	for _, path := range [][]string{{"agent", "login"}, {"agent", "status"}, {"agent", "logout"}, {"node", "install"}, {"node", "secrets"}, {"provision", "config", "set"}, {"provision", "host-key", "trust"}, {"provision", "tailnet", "switch"}, {"secrets", "import-file"}, {"setup", "bright-images-sync"}} {
		if c, _, err := rootCmd.Find(path); err != nil || c.CommandPath() != "aitown "+strings.Join(path, " ") {
			t.Errorf("%s is missing", strings.Join(path, " "))
		}
	}
}
