package provision

import (
	"context"
	"fmt"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// HostInitOptions configures first-boot non-root operator setup on a clean Ubuntu 26.04 LTS VPS.
type HostInitOptions struct {
	Target sshx.Target
	Admin  string
	PubKey string
	DryRun bool
	Runner sshx.CommandRunner
	SSH    *sshx.Client
}

// HostInit installs the non-root admin user with passwordless sudo and hardened SSH authorized_keys.
func HostInit(ctx context.Context, opts HostInitOptions) (string, error) {
	admin := strings.TrimSpace(opts.Admin)
	if admin == "" {
		admin = "ops"
	}
	if err := ValidateAdminUser(admin); err != nil {
		return "", err
	}
	pub := strings.TrimSpace(opts.PubKey)
	if strings.ContainsAny(pub, "\n\r") || len(strings.Fields(pub)) < 2 {
		return "", fmt.Errorf("SSH public key is required")
	}
	// Drop the untrusted comment; only the type and base64 blob belong in the shell script.
	fields := strings.Fields(pub)
	pub = strings.Join(fields[:2], " ")
	if strings.Trim(pub, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+/-= .@_") != "" || !strings.HasPrefix(pub, "ssh-") && !strings.HasPrefix(pub, "ecdsa-") {
		return "", fmt.Errorf("invalid SSH key")
	}
	script := fmt.Sprintf(`set -euo pipefail
id -u %[1]q >/dev/null 2>&1 || useradd -m -s /bin/bash -G sudo %[1]q
install -d -m 0700 -o %[1]q -g %[1]q /home/%[1]s/.ssh
keys=/home/%[1]s/.ssh/authorized_keys
test ! -L "$keys"
touch "$keys"
grep -qxF -- %[2]q "$keys" || printf '%%s\n' %[2]q >> "$keys"
chown %[1]q:%[1]q /home/%[1]s/.ssh/authorized_keys
chmod 0600 /home/%[1]s/.ssh/authorized_keys
install -d -m 0750 -o root -g root /etc/sudoers.d
printf '%%s ALL=(ALL) NOPASSWD:ALL\n' %[1]q > /etc/sudoers.d/%[1]s.tmp
chmod 0440 /etc/sudoers.d/%[1]s.tmp
visudo -cf /etc/sudoers.d/%[1]s.tmp
mv /etc/sudoers.d/%[1]s.tmp /etc/sudoers.d/%[1]s
install -d -m 0750 /opt/aitown /var/lib/aitown
# The admin runs "cd /opt/aitown && sudo ..." over SSH: its primary group may traverse and read the repository root.
# /var/lib/aitown stays root-only.
chgrp "$(id -g %[1]q)" /opt/aitown
`, admin, pub)

	if opts.DryRun {
		return script, nil
	}
	if opts.SSH == nil {
		return "", fmt.Errorf("ssh client is required")
	}
	out, err := opts.SSH.RunWithInput(ctx, opts.Target, strings.NewReader(script), "sudo bash -s")
	if err != nil {
		return "", err
	}
	check := *opts.SSH
	ep := check.Endpoints[opts.Target]
	ep.User = admin
	check.Endpoints = map[sshx.Target]sshx.Endpoint{opts.Target: ep}
	if _, err := check.Run(ctx, opts.Target, "sudo -n true"); err != nil {
		return "", fmt.Errorf("verify new administrator before switching login: %w", err)
	}
	return out, nil
}
