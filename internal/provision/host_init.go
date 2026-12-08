package provision

import (
	"context"
	"fmt"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// HostInitOptions configures first-boot non-root operator setup on a clean Ubuntu 24.04 VPS.
type HostInitOptions struct {
	Target  sshx.Target
	Admin   string
	PubKey  string
	DryRun  bool
	Runner  sshx.CommandRunner
	SSH     *sshx.Client
}

// HostInit installs the non-root admin user with passwordless sudo and hardened SSH authorized_keys.
func HostInit(ctx context.Context, opts HostInitOptions) (string, error) {
	admin := strings.TrimSpace(opts.Admin)
	if admin == "" {
		admin = "ops"
	}
	pub := strings.TrimSpace(opts.PubKey)
	if pub == "" {
		return "", fmt.Errorf("SSH public key is required")
	}
	script := fmt.Sprintf(`set -euo pipefail
id -u %[1]q >/dev/null 2>&1 || useradd -m -s /bin/bash -G sudo %[1]q
install -d -m 0700 -o %[1]q -g %[1]q /home/%[1]s/.ssh
printf '%%s\n' %[2]q > /home/%[1]s/.ssh/authorized_keys
chown %[1]q:%[1]q /home/%[1]s/.ssh/authorized_keys
chmod 0600 /home/%[1]s/.ssh/authorized_keys
echo '%[1]s ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/90-%[1]s
chmod 0440 /etc/sudoers.d/90-%[1]s
visudo -cf /etc/sudoers.d/90-%[1]s
install -d -m 0750 /opt/aitown /var/lib/aitown
`, admin, pub)

	if opts.DryRun {
		return script, nil
	}
	if opts.SSH == nil {
		return "", fmt.Errorf("ssh client is required")
	}
	return opts.SSH.RunWithInput(ctx, opts.Target, strings.NewReader(script), "sudo bash -s")
}
