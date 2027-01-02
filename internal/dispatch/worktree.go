package dispatch

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"
)

const (
	maxTreeBytes = 128 << 20
	maxFileBytes = 16 << 20
	maxFiles     = 20000
)

var (
	errUnsafeTree    = errors.New("unsafe agent worktree")
	errSecretChange  = errors.New("potential credential in agent worktree")
	errEmptyChange   = errors.New("agent returned no changes")
	errBranchChanged = errors.New("factory branch changed outside dispatcher")
	errCheckoutLost  = errors.New("kept engineer checkout cannot be verified")
	sensitivePath    = regexp.MustCompile(`^[a-zA-Z0-9_.-]+(?:/[a-zA-Z0-9_.-]+)*$`)
)

type secretChangeError struct {
	path string
}

func (e secretChangeError) Error() string { return errSecretChange.Error() }
func (e secretChangeError) Unwrap() error { return errSecretChange }

// Narrow delivery credential patterns: PEM private keys (not public certs/keys)
// and tokens with an unambiguous vendor prefix and length.
var (
	deliveryPEMKeyRE = regexp.MustCompile(`-----BEGIN (?:[A-Z0-9 ]+ )?PRIVATE KEY(?: BLOCK)?-----[\s\S]*?(?:-----END (?:[A-Z0-9 ]+ )?PRIVATE KEY(?: BLOCK)?-----|$)`)
	deliveryTokenRE  = regexp.MustCompile(`(?:sk-ant-[A-Za-z0-9_-]{20,}|sk-(?:proj|svcacct|admin)-[A-Za-z0-9_-]{20,}|sk-[A-Za-z0-9]{20}T3BlbkFJ[A-Za-z0-9]{20}|gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{22,}|(?:AKIA|ASIA)[0-9A-Z]{16}|xox[baprs]-[A-Za-z0-9-]{20,}|ya29\.[A-Za-z0-9_.-]{20,}|1//0[A-Za-z0-9_-]{30,}|AIza[0-9A-Za-z_-]{35}|hf_[A-Za-z0-9]{30,}|glpat-[A-Za-z0-9_-]{20,}|npm_[A-Za-z0-9]{30,}|[0-9]{8,12}:AA[A-Za-z0-9_-]{30,})`)
)

func isTokenEdge(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func hasUpperOrDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if (s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= '0' && s[i] <= '9') {
			return true
		}
	}
	return false
}

func hasDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			return true
		}
	}
	return false
}

func findDeliverySecrets(b []byte) map[string]struct{} {
	var found map[string]struct{}
	add := func(s string) {
		if found == nil {
			found = make(map[string]struct{})
		}
		found[s] = struct{}{}
	}
	for _, m := range deliveryPEMKeyRE.FindAll(b, -1) {
		add(string(m))
	}
	for _, idx := range deliveryTokenRE.FindAllIndex(b, -1) {
		if idx[0] > 0 && isTokenEdge(b[idx[0]-1]) {
			continue
		}
		if idx[1] < len(b) && isTokenEdge(b[idx[1]]) {
			continue
		}
		tok := string(b[idx[0]:idx[1]])
		// Avoid matching purely lowercase CSS class names or slugs with sk-/xox-.
		if strings.HasPrefix(tok, "sk-") && !hasUpperOrDigit(tok) {
			continue
		}
		if strings.HasPrefix(tok, "xox") && !hasDigit(tok) {
			continue
		}
		add(tok)
	}
	return found
}

func hasAddedSecret(ctx context.Context, privateDir, oldSHA string, newBytes []byte) (bool, error) {
	newMatches := findDeliverySecrets(newBytes)
	if len(newMatches) == 0 {
		return false, nil
	}
	if oldSHA == "" {
		return true, nil
	}
	oldBytes, err := git(ctx, privateDir, "", nil, "cat-file", "blob", oldSHA)
	if err != nil {
		return false, err
	}
	oldMatches := findDeliverySecrets(oldBytes)
	for m := range newMatches {
		if _, existed := oldMatches[m]; !existed {
			return true, nil
		}
	}
	return false, nil
}

type limitedOutput struct {
	data bytes.Buffer
	left int
}

func (b *limitedOutput) Write(p []byte) (int, error) {
	if len(p) > b.left {
		return 0, errors.New("git output limit")
	}
	b.left -= len(p)
	return b.data.Write(p)
}

func git(ctx context.Context, dir, token string, input io.Reader, args ...string) ([]byte, error) {
	out, code, err := gitExit(ctx, dir, token, input, args...)
	if err != nil || code != 0 {
		return nil, fmt.Errorf("git %s failed", args[0])
	}
	return out, nil
}

// gitExit is git for the commands whose exit code 1 is an answer and not a failure.
func gitExit(ctx context.Context, dir, token string, input io.Reader, args ...string) ([]byte, int, error) {
	flags := []string{"-c", "core.hooksPath=/dev/null", "-c", "core.attributesFile=/dev/null", "-c", "init.templateDir=",
		"-c", "core.fsmonitor=false", "-c", "protocol.ext.allow=never", "-c", "http.followRedirects=false",
		"-c", "credential.helper=", "-c", "fetch.fsckObjects=true", "-c", "submodule.recurse=false"}
	cmd := exec.CommandContext(ctx, "git", append(flags, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/nonexistent", "XDG_CONFIG_HOME=/nonexistent",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_ATTR_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=AI Town Factory", "GIT_AUTHOR_EMAIL=factory@users.noreply.github.com",
		"GIT_COMMITTER_NAME=AI Town Factory", "GIT_COMMITTER_EMAIL=factory@users.noreply.github.com"}
	if token != "" {
		// Only network commands running in the private repository get this header.
		value := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
		cmd.Env = append(cmd.Env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic "+value)
		for _, proxy := range []string{"HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy"} {
			if value, ok := os.LookupEnv(proxy); ok {
				cmd.Env = append(cmd.Env, proxy+"="+value)
			}
		}
	}
	var out = limitedOutput{left: maxTreeBytes}
	cmd.Stdin = input
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return out.data.Bytes(), 1, nil
		}
		return nil, -1, fmt.Errorf("git %s failed", args[0])
	}
	return out.data.Bytes(), 0, nil
}

type checkout struct {
	id      string
	root    string
	private string
	shared  string
	url     string
}

// openChecked opens one directory below parent. The name must not be a
// symbolic link, and the root that is returned must be the very directory that
// was checked, so a swap between the check and the open cannot go unnoticed.
func openChecked(parent *os.Root, name string) (*os.Root, error) {
	f, err := parent.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, errUnsafeTree
	}
	want, err := f.Stat()
	_ = f.Close()
	if err != nil || !want.IsDir() {
		return nil, errUnsafeTree
	}
	root, err := parent.OpenRoot(name)
	if err != nil {
		return nil, errUnsafeTree
	}
	got, err := root.Stat(".")
	if err != nil {
		root.Close()
		return nil, errUnsafeTree
	}
	checked, okChecked := want.Sys().(*syscall.Stat_t)
	opened, okOpened := got.Sys().(*syscall.Stat_t)
	if !okChecked || !okOpened || checked.Ino != opened.Ino || checked.Dev != opened.Dev {
		root.Close()
		return nil, errUnsafeTree
	}
	return root, nil
}

// sharedRoot opens the agent's checkout from the dispatcher's workspaces
// directory, one checked component at a time. A process that can write
// /workspaces cannot make the import read another task's tree.
func (c checkout) sharedRoot() (*os.Root, error) {
	base, err := os.OpenRoot(c.root)
	if err != nil {
		return nil, errUnsafeTree
	}
	defer base.Close()
	task, err := openChecked(base, c.id)
	if err != nil {
		return nil, errUnsafeTree
	}
	defer task.Close()
	return openChecked(task, "repo")
}

func (c checkout) remote(ctx context.Context, token, branch string) (string, error) {
	b, err := git(ctx, c.private, token, nil, "ls-remote", "--refs", c.url, "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	if len(b) == 0 {
		return "", nil
	}
	sha, ref, ok := strings.Cut(strings.TrimSpace(string(b)), "\t")
	if !ok || ref != "refs/heads/"+branch || !shaPattern.MatchString(sha) {
		return "", errBranchChanged
	}
	return sha, nil
}

func (c checkout) prepare(ctx context.Context, token, base, branch, expected, unpublished string) (string, error) {
	if err := os.Mkdir(c.private, 0700); err != nil {
		return "", err
	}
	if _, err := git(ctx, c.private, "", nil, "init", "--bare"); err != nil {
		return "", err
	}
	if _, err := git(ctx, c.private, "", nil, "check-ref-format", "refs/heads/"+base); err != nil {
		return "", err
	}
	remote, err := c.remote(ctx, token, branch)
	if err != nil {
		return "", err
	}
	lease := expected
	if unpublished != "" {
		lease = unpublished
	}
	if remote != lease {
		return "", errBranchChanged
	}
	ref := "refs/heads/" + base
	if remote != "" {
		ref = "refs/heads/" + branch
	}
	return c.fetchAndClone(ctx, token, ref, branch, remote)
}

// moveCheckoutDir moves oldDir to newDir idempotently across crashes.
// Neither path may be a symlink. If both exist or neither exists, the tree
// cannot be proven unambiguous and errCheckoutLost is returned.
func moveCheckoutDir(oldDir, newDir string) error {
	oldInfo, oldErr := os.Lstat(oldDir)
	oldExists := oldErr == nil
	if oldErr != nil && !errors.Is(oldErr, os.ErrNotExist) {
		return oldErr
	}
	newInfo, newErr := os.Lstat(newDir)
	newExists := newErr == nil
	if newErr != nil && !errors.Is(newErr, os.ErrNotExist) {
		return newErr
	}
	if oldExists && oldInfo.Mode()&os.ModeSymlink != 0 || newExists && newInfo.Mode()&os.ModeSymlink != 0 {
		return errUnsafeTree
	}
	if oldExists && !oldInfo.IsDir() || newExists && !newInfo.IsDir() {
		return errUnsafeTree
	}
	switch {
	case oldExists && !newExists:
		return os.Rename(oldDir, newDir)
	case !oldExists && newExists:
		return nil
	default:
		return errCheckoutLost
	}
}

// adoptCheckout hands a kept Engineer checkout (private bare repo and shared
// workspace directory) from src to dst without fetching or cloning again, and
// verifies that dst belongs to parent and is not symlink-swapped.
func adoptCheckout(ctx context.Context, src, dst checkout, parent string) error {
	if !shaPattern.MatchString(parent) {
		return errCheckoutLost
	}
	if err := moveCheckoutDir(src.private, dst.private); err != nil {
		return err
	}
	if err := moveCheckoutDir(filepath.Dir(src.shared), filepath.Dir(dst.shared)); err != nil {
		return err
	}
	if _, err := dst.tree(ctx, parent); err != nil {
		if errors.Is(err, errUnsafeTree) {
			return err
		}
		return errCheckoutLost
	}
	if info, err := os.Lstat(dst.shared); errors.Is(err, os.ErrNotExist) {
		return errCheckoutLost
	} else if err != nil {
		return err
	} else if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errUnsafeTree
	}
	root, err := dst.sharedRoot()
	if err != nil {
		return err
	}
	_ = root.Close()
	return nil
}

// prepareBase prepares a read-only checkout of the repository's default branch
// without inspecting or creating any factory issue branch.
func (c checkout) prepareBase(ctx context.Context, token, base string) (string, error) {
	if err := os.Mkdir(c.private, 0700); err != nil {
		return "", err
	}
	if _, err := git(ctx, c.private, "", nil, "init", "--bare"); err != nil {
		return "", err
	}
	if _, err := git(ctx, c.private, "", nil, "check-ref-format", "refs/heads/"+base); err != nil {
		return "", err
	}
	return c.fetchAndClone(ctx, token, "refs/heads/"+base, base, "")
}

func (c checkout) fetchAndClone(ctx context.Context, token, ref, localBranch, expected string) (string, error) {
	if _, err := git(ctx, c.private, token, nil, "fetch", "--no-tags", "--depth=64", c.url, ref); err != nil {
		return "", err
	}
	b, err := git(ctx, c.private, "", nil, "rev-parse", "FETCH_HEAD")
	if err != nil {
		return "", err
	}
	parent := strings.TrimSpace(string(b))
	if !shaPattern.MatchString(parent) || (expected != "" && parent != expected) {
		return "", errBranchChanged
	}
	if _, err := c.tree(ctx, parent); err != nil {
		return "", err
	}
	if _, err := git(ctx, c.private, "", nil, "update-ref", "refs/heads/"+localBranch, parent); err != nil {
		return "", err
	}
	if err := os.Mkdir(filepath.Dir(c.shared), 0700); err != nil {
		return "", err
	}
	if _, err := git(ctx, c.private, "", nil, "clone", "--no-local", "--no-tags", "--single-branch", "--branch", localBranch, c.private, c.shared); err != nil {
		return "", err
	}
	// The private source name is local only, but the worker needs no remote.
	if _, err := git(ctx, c.shared, "", nil, "remote", "remove", "origin"); err != nil {
		return "", err
	}
	return parent, nil
}

type treeEntry struct{ mode, sha string }

func (c checkout) tree(ctx context.Context, ref string) (map[string]treeEntry, error) {
	b, err := git(ctx, c.private, "", nil, "ls-tree", "-r", "-z", ref)
	if err != nil {
		return nil, err
	}
	entries := map[string]treeEntry{}
	for _, row := range bytes.Split(b, []byte{0}) {
		if len(row) == 0 {
			continue
		}
		meta, name, ok := strings.Cut(string(row), "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 || !safeTreePath(name) || (fields[0] != "100644" && fields[0] != "100755") || !shaPattern.MatchString(fields[2]) || len(entries) >= maxFiles {
			return nil, errUnsafeTree
		}
		entries[name] = treeEntry{fields[0], fields[2]}
	}
	return entries, nil
}

func safeTreePath(name string) bool {
	if name == "" || len(name) > 4096 || strings.ContainsAny(name, "\x00\r\n\t\\:") || path.Clean(name) != name || strings.HasPrefix(name, "/") {
		return false
	}
	for component := range strings.SplitSeq(name, "/") {
		lower := strings.ToLower(strings.TrimRight(component, ". "))
		if lower == "" || lower == ".git" || lower == ".gitmodules" || strings.Contains(lower, "~") {
			return false
		}
	}
	return true
}

func protected(name string) bool {
	for part := range strings.SplitSeq(name, "/") {
		switch strings.ToLower(strings.TrimRight(part, ". ")) {
		case ".github", "factory.yaml", "codeowners":
			return true
		}
	}
	return false
}

func (c checkout) importChange(ctx context.Context, parent string, number int) (string, error) {
	return c.importCommit(ctx, parent, "Factory work for issue #"+strconv.Itoa(number))
}

// importCommit makes a commit of what the agent left in its checkout.
func (c checkout) importCommit(ctx context.Context, parent, message string) (string, error) {
	old, err := c.tree(ctx, parent)
	if err != nil {
		return "", err
	}
	// The runner has removed the task's sandbox before publishing its receipt.
	root, err := c.sharedRoot()
	if err != nil {
		return "", errUnsafeTree
	}
	defer root.Close()
	var index bytes.Buffer
	seen := map[string]bool{}
	total, visited := 0, 0
	changed := false
	err = walkRoot(root, ".", func(name string, f *os.File, info os.FileInfo) error {
		visited++
		if visited > maxFiles || info.Size() > maxFileBytes {
			return errUnsafeTree
		}
		b, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
		total += len(b)
		if err != nil || len(b) > maxFileBytes || total > maxTreeBytes {
			return errUnsafeTree
		}
		mode := "100644"
		if info.Mode()&0100 != 0 {
			mode = "100755"
		}
		hash, err := git(ctx, c.private, "", bytes.NewReader(b), "hash-object", "-w", "--no-filters", "--stdin")
		if err != nil {
			return err
		}
		entry := treeEntry{mode, strings.TrimSpace(string(hash))}
		if entry != old[name] {
			if protected(name) {
				return errUnsafeTree
			}
			// Refuse newly added PEM private keys or unambiguous vendor tokens
			// before normal delivery or saved blocked work reaches the remote.
			hasSecret, err := hasAddedSecret(ctx, c.private, old[name].sha, b)
			if err != nil {
				return err
			}
			if hasSecret {
				return secretChangeError{path: name}
			}
			changed = true
		}
		seen[name] = true
		fmt.Fprintf(&index, "%s %s\t%s\x00", entry.mode, entry.sha, name)
		return nil
	})
	if err != nil {
		return "", err
	}
	for name := range old {
		if !seen[name] {
			if protected(name) {
				return "", errUnsafeTree
			}
			changed = true
		}
	}
	if !changed {
		return "", errEmptyChange
	}
	// No checkout, hooks, filters or path interpretation is involved in constructing the commit.
	if _, err := git(ctx, c.private, "", &index, "update-index", "-z", "--index-info"); err != nil {
		return "", err
	}
	tree, err := git(ctx, c.private, "", nil, "write-tree")
	if err != nil {
		return "", err
	}
	b, err := git(ctx, c.private, "", nil, "commit-tree", strings.TrimSpace(string(tree)), "-p", parent, "-m", message)
	return strings.TrimSpace(string(b)), err
}

func walkRoot(root *os.Root, dir string, visit func(string, *os.File, os.FileInfo) error) error {
	return walkLimited(root, dir, 0, new(int), visit)
}
func walkLimited(root *os.Root, dir string, depth int, count *int, visit func(string, *os.File, os.FileInfo) error) error {
	if depth > 40 || *count >= maxFiles {
		return errUnsafeTree
	}
	d, err := root.OpenFile(dir, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return errUnsafeTree
	}
	entries, err := d.ReadDir(maxFiles + 1)
	_ = d.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return errUnsafeTree
	}
	for _, entry := range entries {
		*count++
		if *count > maxFiles {
			return errUnsafeTree
		}
		if dir == "." && entry.Name() == ".git" {
			continue
		}
		name := path.Join(dir, entry.Name())
		if !safeTreePath(name) {
			return errUnsafeTree
		}
		if entry.IsDir() {
			if err := walkLimited(root, name, depth+1, count, visit); err != nil {
				return err
			}
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return errUnsafeTree
		}
		f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return errUnsafeTree
		}
		info, err = f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			f.Close()
			return errUnsafeTree
		}
		if st, ok := info.Sys().(*syscall.Stat_t); !ok || st.Nlink != 1 {
			f.Close()
			return errUnsafeTree
		}
		err = visit(name, f, info)
		_ = f.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func (c checkout) sensitive(ctx context.Context, token, base, head, parent string) (bool, error) {
	// Read policy from the current default branch and cover both the cumulative
	// difference and the paths changed by this particular iteration.
	if _, err := git(ctx, c.private, token, nil, "fetch", "--no-tags", "--depth=1", c.url, "refs/heads/"+base); err != nil {
		return false, err
	}
	policy, err := git(ctx, c.private, "", nil, "show", "FETCH_HEAD:factory.yaml")
	if err != nil || len(policy) > 1<<20 {
		return false, errors.New("default branch factory.yaml unavailable")
	}
	var cfg struct {
		Sensitive []string `yaml:"sensitive_paths"`
	}
	if yaml.Unmarshal(policy, &cfg) != nil {
		return false, errors.New("invalid default branch factory.yaml")
	}
	for _, p := range cfg.Sensitive {
		if !sensitivePath.MatchString(p) || !safeTreePath(p) {
			return false, errors.New("invalid sensitive path")
		}
	}
	for _, against := range []string{parent, "FETCH_HEAD"} {
		b, err := git(ctx, c.private, "", nil, "diff-tree", "--no-renames", "--name-only", "-r", "-z", head+"^{tree}", against+"^{tree}")
		if err != nil {
			return false, err
		}
		for _, p := range bytes.Split(b, []byte{0}) {
			for _, s := range cfg.Sensitive {
				if string(p) == s || strings.HasPrefix(string(p), s+"/") || strings.HasPrefix(s, string(p)+"/") {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

func (c checkout) push(ctx context.Context, token, branch, old, commit, unpublished string) error {
	if !shaPattern.MatchString(commit) {
		return errBranchChanged
	}
	remote, err := c.remote(ctx, token, branch)
	if err != nil {
		return err
	}
	if remote == commit {
		return nil
	}
	lease := old
	if unpublished != "" {
		lease = unpublished
	}
	if remote != lease {
		return errBranchChanged
	}
	ref := "refs/heads/" + branch
	_, err = git(ctx, c.private, token, nil, "push", "--porcelain", "--no-verify", "--force-with-lease="+ref+":"+remote, c.url, commit+":"+ref)
	return err
}

// joinDepth is the history a merge needs to find what a part and the task branch have in common.
const joinDepth = "--depth=256"

// fetchBranch brings a branch that must be at the expected head into the private repository.
func (c checkout) fetchBranch(ctx context.Context, token, name, expected, depth string) error {
	if _, err := git(ctx, c.private, token, nil, "fetch", "--no-tags", depth, c.url, "refs/heads/"+name); err != nil {
		return err
	}
	b, err := git(ctx, c.private, "", nil, "rev-parse", "FETCH_HEAD")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(b)) != expected {
		return errBranchChanged
	}
	_, err = git(ctx, c.private, "", nil, "update-ref", "refs/heads/"+name, expected)
	return err
}

// shareBranch clones one branch of the private repository into the workspace of the agent, and no remote.
func (c checkout) shareBranch(ctx context.Context, local string, single bool) error {
	if err := os.Mkdir(filepath.Dir(c.shared), 0700); err != nil {
		return err
	}
	args := []string{"clone", "--no-local", "--no-tags", "--branch", local}
	if single {
		args = append(args, "--single-branch")
	}
	_, err := git(ctx, c.private, "", nil, append(args, c.private, c.shared)...)
	return err
}

// prepareRead makes the checkout of a Lead turn: the task branch, with the branches of the parts beside it.
func (c checkout) prepareRead(ctx context.Context, token, local string, branches map[string]string) error {
	if err := os.Mkdir(c.private, 0700); err != nil {
		return err
	}
	if _, err := git(ctx, c.private, "", nil, "init", "--bare"); err != nil {
		return err
	}
	names := slices.Sorted(maps.Keys(branches))
	for _, name := range names {
		if err := c.fetchBranch(ctx, token, name, branches[name], "--depth=64"); err != nil {
			return err
		}
		if _, err := c.tree(ctx, branches[name]); err != nil {
			return err
		}
	}
	if err := c.shareBranch(ctx, local, false); err != nil {
		return err
	}
	for _, name := range names {
		if name == local {
			continue
		}
		if _, err := git(ctx, c.shared, "", nil, "branch", "--no-track", name, "origin/"+name); err != nil {
			return err
		}
	}
	_, err := git(ctx, c.shared, "", nil, "remote", "remove", "origin")
	return err
}

// mergeTree merges two commits without a worktree. The tree of a merge with conflicts holds the markers.
func (c checkout) mergeTree(ctx context.Context, ours, theirs string) (string, bool, error) {
	out, code, err := gitExit(ctx, c.private, "", nil, "merge-tree", "--write-tree", "--name-only", "--no-messages", "-z", ours, theirs)
	if err != nil {
		return "", false, err
	}
	tree, _, _ := strings.Cut(string(out), "\x00")
	if !shaPattern.MatchString(tree) {
		return "", false, errors.New("git merge-tree gave no tree")
	}
	return tree, code == 0, nil
}

func (c checkout) commitTree(ctx context.Context, tree, message string, parents ...string) (string, error) {
	args := []string{"commit-tree", tree, "-m", message}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	b, err := git(ctx, c.private, "", nil, args...)
	return strings.TrimSpace(string(b)), err
}

// prepareMerge brings both sides of a join into a new private repository.
func (c checkout) prepareMerge(ctx context.Context, token, task, part, ours, theirs string) error {
	if _, err := os.Lstat(c.private); errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(c.private, 0700); err != nil {
			return err
		}
	}
	if _, err := git(ctx, c.private, "", nil, "init", "--bare"); err != nil {
		return err
	}
	if err := c.fetchBranch(ctx, token, task, ours, joinDepth); err != nil {
		return err
	}
	return c.fetchBranch(ctx, token, part, theirs, joinDepth)
}

// prepareConflict makes the checkout of the run that resolves a join: the merge with its markers, committed on
// top of the task branch. It returns that commit.
func (c checkout) prepareConflict(ctx context.Context, token, task, part, ours, theirs string) (string, error) {
	if err := c.prepareMerge(ctx, token, task, part, ours, theirs); err != nil {
		return "", err
	}
	tree, _, err := c.mergeTree(ctx, ours, theirs)
	if err != nil {
		return "", err
	}
	if _, err := c.tree(ctx, tree); err != nil {
		return "", err
	}
	commit, err := c.commitTree(ctx, tree, "Factory merge with conflicts to resolve", ours)
	if err != nil {
		return "", err
	}
	if _, err := git(ctx, c.private, "", nil, "update-ref", "refs/heads/"+task, commit); err != nil {
		return "", err
	}
	if err := c.shareBranch(ctx, task, true); err != nil {
		return "", err
	}
	_, err = git(ctx, c.shared, "", nil, "remote", "remove", "origin")
	return commit, err
}

// hasMarkers reports conflict markers of the merge of two commits left in a tree.
func (c checkout) hasMarkers(ctx context.Context, commit, ours, theirs string) (bool, error) {
	_, code, err := gitExit(ctx, c.private, "", nil, "grep", "-q", "-I", "-E", "-e", "^<<<<<<< "+ours, "-e", "^>>>>>>> "+theirs, commit)
	if err != nil {
		return false, err
	}
	return code == 0, nil
}

// changes are the files and the patch between two commits.
func (c checkout) changes(ctx context.Context, from, to string) ([]string, string, error) {
	names, err := git(ctx, c.private, "", nil, "diff", "--no-renames", "--name-only", "-z", from, to)
	if err != nil {
		return nil, "", err
	}
	patch, err := git(ctx, c.private, "", nil, "diff", "--no-renames", "--no-ext-diff", "--no-textconv", from, to)
	if err != nil {
		return nil, "", err
	}
	var files []string
	for name := range strings.SplitSeq(string(names), "\x00") {
		if name != "" {
			files = append(files, name)
		}
	}
	return files, string(patch), nil
}

// deleteBranch removes a branch the factory made, while it is still where the factory left it.
func (c checkout) deleteBranch(ctx context.Context, token, name, head string) error {
	remote, err := c.remote(ctx, token, name)
	if err != nil || remote != head {
		return err
	}
	ref := "refs/heads/" + name
	_, err = git(ctx, c.private, token, nil, "push", "--porcelain", "--no-verify", "--force-with-lease="+ref+":"+head, c.url, ":"+ref)
	return err
}
