resource "hostinger_vps_post_install_script" "bootstrap" {
  name = "aitown-ubuntu-bootstrap-${substr(sha256(trimspace(var.ssh_public_key)), 0, 12)}"

  content = <<-EOT
    #!/bin/bash
    set -euo pipefail

    mkdir -p /var/lib/aitown
    rm -f /var/lib/aitown/postinstall-ready /var/lib/aitown/bright-bootstrap-ready /var/lib/aitown/handover-bootstrap-ready /var/lib/aitown/setup-ready

    export DEBIAN_FRONTEND=noninteractive
    apt-get update -y
    apt-get install -y git make curl ca-certificates nftables
    systemctl enable --now nftables || true

    install -d -m 0700 -o root -g root /root/.ssh
    cat > /root/.ssh/authorized_keys <<'KEYS'
${var.ssh_public_key}
KEYS
    chmod 0600 /root/.ssh/authorized_keys
    chown root:root /root/.ssh/authorized_keys

    ADMIN_USER="${var.admin_user}"
    ADMIN_UID="${var.admin_uid}"

    if ! getent group "$ADMIN_USER" >/dev/null 2>&1; then
      if ! getent group "$ADMIN_UID" >/dev/null 2>&1; then
        groupadd -g "$ADMIN_UID" "$ADMIN_USER"
      else
        groupadd "$ADMIN_USER"
      fi
    fi

    if ! id -u "$ADMIN_USER" >/dev/null 2>&1; then
      if ! getent passwd "$ADMIN_UID" >/dev/null 2>&1; then
        useradd -u "$ADMIN_UID" -g "$ADMIN_USER" -m -s /bin/bash "$ADMIN_USER"
      else
        useradd -g "$ADMIN_USER" -m -s /bin/bash "$ADMIN_USER"
      fi
    else
      usermod -s /bin/bash "$ADMIN_USER"
    fi

    if ! getent group sudo >/dev/null 2>&1; then
      groupadd sudo
    fi
    usermod -aG sudo "$ADMIN_USER"

    install -d -m 0750 -o root -g root /etc/sudoers.d
    SUDOERS_TMP="/etc/sudoers.d/$ADMIN_USER.tmp"
    echo "$ADMIN_USER ALL=(ALL) NOPASSWD:ALL" > "$SUDOERS_TMP"
    visudo -cf "$SUDOERS_TMP"
    chmod 0440 "$SUDOERS_TMP"
    chown root:root "$SUDOERS_TMP"
    mv "$SUDOERS_TMP" "/etc/sudoers.d/$ADMIN_USER"

    ADMIN_HOME="$(getent passwd "$ADMIN_USER" | cut -d: -f6)"
    if [ -z "$ADMIN_HOME" ]; then
      ADMIN_HOME="/home/$ADMIN_USER"
    fi
    install -d -m 0750 -o "$ADMIN_USER" -g "$ADMIN_USER" "$ADMIN_HOME"
    install -d -m 0700 -o "$ADMIN_USER" -g "$ADMIN_USER" "$ADMIN_HOME/.ssh"
    cat > "$ADMIN_HOME/.ssh/authorized_keys" <<'KEYS'
${var.ssh_public_key}
KEYS
    chmod 0600 "$ADMIN_HOME/.ssh/authorized_keys"
    chown "$ADMIN_USER:$ADMIN_USER" "$ADMIN_HOME/.ssh/authorized_keys"

    install -d -m 0755 -o root -g root /etc/ssh/sshd_config.d
    cat > /etc/ssh/sshd_config.d/01-aitown.conf <<'SSHD'
PasswordAuthentication no
KbdInteractiveAuthentication no
PubkeyAuthentication yes
PermitRootLogin prohibit-password
AllowUsers ${var.admin_user} root
LoginGraceTime 60
MaxAuthTries 6
X11Forwarding no
SSHD
    chmod 0644 /etc/ssh/sshd_config.d/01-aitown.conf
    sshd -t
    systemctl reload ssh || systemctl restart ssh || service ssh restart || true

    FP="$(ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub 2>/dev/null || echo 'unavailable')"
    echo "SSH ed25519 host key fingerprint: $FP" | tee /dev/console /var/log/aitown-bootstrap.log || true

    install -d -m 0755 -o root -g root /var/lib/aitown
    date -u +"%Y-%m-%dT%H:%M:%SZ" > /var/lib/aitown/postinstall-ready
    chmod 0644 /var/lib/aitown/postinstall-ready
    chown root:root /var/lib/aitown/postinstall-ready
  EOT
}

resource "hostinger_vps_ssh_key" "admin" {
  name = "aitown-admin-${substr(sha256(trimspace(var.ssh_public_key)), 0, 12)}"
  key  = var.ssh_public_key
}

resource "hostinger_vps" "nodes" {
  for_each = var.nodes

  plan                   = each.value.plan
  data_center_id         = each.value.data_center_id
  template_id            = each.value.template_id
  hostname               = each.value.hostname
  ssh_key_ids            = [hostinger_vps_ssh_key.admin.id]
  post_install_script_id = hostinger_vps_post_install_script.bootstrap.id

  lifecycle {
    prevent_destroy = true
    # The hostname is set when the server is created; renaming a role never touches a running one.
    ignore_changes = [hostname]
  }
}

moved {
  from = hostinger_vps.nodes["hub"]
  to   = hostinger_vps.nodes["bright"]
}

moved {
  from = hostinger_vps.nodes["spoke"]
  to   = hostinger_vps.nodes["handover"]
}
