package provision

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path"
	"regexp"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/config"
	"github.com/daviholandas/riseon.aitown/internal/sshx"
)

// RevisionFile records, inside the remote repository, the commit `aitown provision sync` shipped.
const RevisionFile = ".aitown-revision"

var (
	commitRE    = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	remoteDirRE = regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`)
	gitRefRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/@^~-]{0,199}$`)
)

// GitArchiver produces a tar of the committed tree at ref and the commit it resolved to. Test seam.
type GitArchiver func(ctx context.Context, repoDir, ref string) (tarball []byte, commit string, err error)

// HostSyncOptions configures `aitown provision sync`.
type HostSyncOptions struct {
	Targets   []sshx.Target
	RepoDir   string // local repository
	Ref       string // default HEAD
	RemoteDir string // default config.RemoteRepoDir
	DryRun    bool
	SSH       *sshx.Client
	Archive   GitArchiver
}

// HostSyncResult reports what was shipped to one node.
type HostSyncResult struct {
	Target    string `json:"target"`
	Commit    string `json:"commit"`
	RemoteDir string `json:"remote_dir"`
	Bytes     int    `json:"bytes"`
	Status    string `json:"status"` // planned | synced
	Command   string `json:"command"`
}

// DefaultGitArchiver runs `git archive` on the committed tree only: untracked and gitignored files (nodes/bright/.env,
// terraform.tfvars, decrypted secrets) can never reach a VPS this way. tar.umask=0022 keeps files 0644/0755.
func DefaultGitArchiver(ctx context.Context, repoDir, ref string) ([]byte, string, error) {
	rev, err := exec.CommandContext(ctx, "git", "-C", repoDir, "rev-parse", "--verify", ref+"^{commit}").Output()
	if err != nil {
		return nil, "", fmt.Errorf("resolve %s: %w", ref, err)
	}
	commit := strings.TrimSpace(string(rev))
	var out, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", "-C", repoDir, "-c", "tar.umask=0022", "archive", "--format=tar", commit)
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, "", fmt.Errorf("git archive %s: %w (%s)", commit, err, strings.TrimSpace(stderr.String()))
	}
	return out.Bytes(), commit, nil
}

// hostSyncCommand extracts the tar from stdin over the remote repository and records the shipped commit. Files
// deleted upstream are not removed; generated files (.env, rendered Headscale config) are left untouched, and
// --no-overwrite-dir keeps the modes Ansible and `secrets apply` set on existing directories. The repository root gets
// the SSH user's primary group (the admin runs `cd` there before `sudo`); a root login keeps the existing group.
func hostSyncCommand(remoteDir, commit string) string {
	return fmt.Sprintf("sudo install -d -m 0750 %[1]s && { [ \"$(id -u)\" -eq 0 ] || sudo chgrp \"$(id -g)\" %[1]s; } && "+
		"sudo tar -x --no-same-owner --no-overwrite-dir -C %[1]s && "+
		"echo %[2]s | sudo tee %[1]s/%[3]s >/dev/null", remoteDir, commit, RevisionFile)
}

// HostSync ships the committed tree at Ref to RemoteDir on each target over hardened SSH (no TTY, so the tar
// stream stays intact), replacing a manual clone or copy on the VPS.
func HostSync(ctx context.Context, opts HostSyncOptions) ([]HostSyncResult, error) {
	ref := strings.TrimSpace(opts.Ref)
	if ref == "" {
		ref = "HEAD"
	}
	if !gitRefRE.MatchString(ref) || strings.Contains(ref, "..") {
		return nil, fmt.Errorf("invalid git ref %q", opts.Ref)
	}
	remoteDir := strings.TrimSpace(opts.RemoteDir)
	if remoteDir == "" {
		remoteDir = config.RemoteRepoDir
	}
	remoteDir = path.Clean(remoteDir)
	if !remoteDirRE.MatchString(remoteDir) || remoteDir == "/" {
		return nil, fmt.Errorf("remote-dir must be an absolute path other than /, got %q", opts.RemoteDir)
	}
	if len(opts.Targets) == 0 {
		return nil, fmt.Errorf("at least one target is required")
	}
	archive := opts.Archive
	if archive == nil {
		archive = DefaultGitArchiver
	}
	tarball, commit, err := archive(ctx, opts.RepoDir, ref)
	if err != nil {
		return nil, err
	}
	if !commitRE.MatchString(commit) {
		return nil, fmt.Errorf("git resolved %s to %q, not a commit id", ref, commit)
	}
	if len(tarball) == 0 {
		return nil, fmt.Errorf("empty archive for %s", commit)
	}
	cmd := hostSyncCommand(remoteDir, commit)
	var results []HostSyncResult
	for _, t := range opts.Targets {
		res := HostSyncResult{Target: string(t), Commit: commit, RemoteDir: remoteDir, Bytes: len(tarball), Command: cmd}
		if opts.DryRun {
			res.Status = "planned"
			results = append(results, res)
			continue
		}
		if opts.SSH == nil {
			return results, fmt.Errorf("ssh client is required")
		}
		if _, err := opts.SSH.RunWithInput(ctx, t, bytes.NewReader(tarball), cmd); err != nil {
			return results, fmt.Errorf("sync %s: %w", t, err)
		}
		res.Status = "synced"
		results = append(results, res)
	}
	return results, nil
}
