package sshx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"regexp"
	"strings"

	"golang.org/x/crypto/ssh"
)

// PinnedSession retains only the exact, out-of-band verified host key for one
// endpoint. Dial its Tailnet address directly even when the original name was
// public. A new process and transport are required on either side of a firewall change.
type PinnedSession struct {
	endpoint Endpoint
	ip       netip.Addr
	key      ssh.PublicKey
	client   Client
}

var safeSSHUser = regexp.MustCompile(`^[a-z_][a-z0-9_-]*$`)

func (c *Client) PinTailnet(target Target, ip netip.Addr) (*PinnedSession, error) {
	ep, err := c.EndpointFor(target)
	if err != nil {
		return nil, err
	}
	if !netip.MustParsePrefix("100.64.0.0/10").Contains(ip) || ep.Port != 22 || ep.User == "root" || !safeSSHUser.MatchString(ep.User) {
		return nil, fmt.Errorf("%s requires a non-root admin, port 22 and a valid Tailnet IPv4 address", target)
	}
	b, err := os.ReadFile(c.KnownHostsPath)
	if err != nil {
		return nil, fmt.Errorf("read pinned SSH host keys: %w", err)
	}
	var pinned ssh.PublicKey
	for _, line := range strings.Split(string(b), "\n") {
		marker, hosts, key, _, _, err := ssh.ParseKnownHosts([]byte(line))
		if err != nil || len(hosts) != 1 || hosts[0] != ep.Host {
			continue
		}
		if marker != "" || (pinned != nil && ssh.FingerprintSHA256(pinned) != ssh.FingerprintSHA256(key)) {
			return nil, fmt.Errorf("ambiguous SSH host key for %s", target)
		}
		pinned = key
	}
	if pinned == nil {
		return nil, fmt.Errorf("verify the SSH host fingerprint for %s before locking down SSH", target)
	}
	return &PinnedSession{ep, ip, pinned, *c}, nil
}

func (s *PinnedSession) Fingerprint() string { return ssh.FingerprintSHA256(s.key) }

// Run uses an isolated copy of the approved public key. Wildcard entries,
// changed files, system host keys or connection multiplexing cannot substitute
// another identity or an existing connection.
func (s *PinnedSession) Run(ctx context.Context, stdin io.Reader, command string) (string, error) {
	f, err := os.CreateTemp("", "aitown-verified-host-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	_, err = fmt.Fprintf(f, "%s %s", s.ip, ssh.MarshalAuthorizedKey(s.key))
	if err = errors.Join(err, f.Close()); err != nil {
		return "", err
	}
	c := s.client
	c.KnownHostsPath = f.Name()
	args := append(c.BaseArgs(s.endpoint), "-F", "none", "-o", "ControlMaster=no", "-o", "ControlPath=none",
		"-o", "GlobalKnownHostsFile=none", "-o", "UpdateHostKeys=no", "--", s.endpoint.User+"@"+s.ip.String(), command)
	run := c.RunCmd
	if run == nil {
		run = defaultRunner
	}
	out, _, err := run(ctx, "ssh", args, stdin)
	if err != nil {
		return "", fmt.Errorf("fresh %s Tailnet SSH session failed: %w", s.endpoint.Target, err)
	}
	return out, nil
}

// SaveTailnetPin binds the already verified key to its private address before a
// firewall change. Refuse conflicting identities instead of silently rotating.
func (s *PinnedSession) SaveTailnetPin() error {
	file := s.client.KnownHostsPath
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	found := false
	for _, line := range strings.Split(string(data), "\n") {
		marker, hosts, key, _, _, err := ssh.ParseKnownHosts([]byte(line))
		if err != nil {
			continue
		}
		for _, host := range hosts {
			if host != s.ip.String() {
				continue
			}
			if marker != "" || ssh.FingerprintSHA256(key) != s.Fingerprint() {
				return errors.New("a different SSH identity is already pinned to this Tailnet address")
			}
			found = true
		}
	}
	if found {
		return nil
	}
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("known_hosts destination is missing or unsafe")
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "\n%s %s", s.ip, ssh.MarshalAuthorizedKey(s.key))
	return errors.Join(err, f.Sync(), f.Close())
}
