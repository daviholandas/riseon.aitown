package provision

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
)

// defaultBrokerSocketGID is the dedicated group shared by sandbox-broker (socket owner) and Hermes
// (group_add). It must differ from the host docker GID so that Hermes never gains docker.sock access.
const defaultBrokerSocketGID = "10001"

var gidRE = regexp.MustCompile(`^[0-9]{1,10}$`)

// LookupDockerGID returns the numeric GID of the host `docker` group (the group that owns docker.sock).
func LookupDockerGID() (string, error) {
	g, err := user.LookupGroup("docker")
	if err != nil {
		return "", fmt.Errorf("discover docker group id: %w (is Docker installed? run the bright Ansible role first)", err)
	}
	if !gidRE.MatchString(g.Gid) {
		return "", fmt.Errorf("docker group has a non-numeric gid %q", g.Gid)
	}
	return g.Gid, nil
}

// EnsureBrightRuntimeEnv upserts the host-derived, non-secret runtime variables into nodes/bright/.env:
//
//   - DOCKER_GID is authoritative (always rewritten to the discovered value; it is host specific);
//   - BROKER_SOCKET_GID is only written when missing and must differ from DOCKER_GID.
//
// Every other line (secrets, comments, ordering) is preserved verbatim. The file is created with mode
// 0600 when absent and rewritten atomically otherwise. It reports whether the file changed.
func EnsureBrightRuntimeEnv(repoDir string, lookupDockerGID func() (string, error)) (bool, error) {
	if lookupDockerGID == nil {
		lookupDockerGID = LookupDockerGID
	}
	dockerGID, err := lookupDockerGID()
	if err != nil {
		return false, err
	}
	if !gidRE.MatchString(dockerGID) {
		return false, fmt.Errorf("invalid docker gid %q", dockerGID)
	}
	path := filepath.Join(repoDir, "nodes", "bright", ".env")
	raw, err := os.ReadFile(path)
	mode := os.FileMode(0o600)
	switch {
	case err == nil:
		if st, statErr := os.Stat(path); statErr == nil {
			mode = st.Mode().Perm()
		}
	case errors.Is(err, os.ErrNotExist):
		raw = nil
	default:
		return false, fmt.Errorf("read %s: %w", path, err)
	}
	vals, err := parseDotenvFile(path)
	if err != nil {
		return false, err
	}
	brokerGID := strings.TrimSpace(vals["BROKER_SOCKET_GID"])
	if brokerGID == "" {
		brokerGID = defaultBrokerSocketGID
	}
	if !gidRE.MatchString(brokerGID) {
		return false, fmt.Errorf("BROKER_SOCKET_GID %q is not numeric", brokerGID)
	}
	if brokerGID == dockerGID {
		return false, fmt.Errorf("BROKER_SOCKET_GID (%s) must differ from the docker group id: sharing it would give Hermes docker.sock access", brokerGID)
	}
	updated := upsertDotenv(string(raw), "DOCKER_GID", dockerGID)
	updated = upsertDotenv(updated, "BROKER_SOCKET_GID", brokerGID)
	if updated == string(raw) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return false, err
	}
	if err := atomicWriteFile(path, []byte(updated), mode); err != nil {
		return false, fmt.Errorf("write %s: %w", path, err)
	}
	return true, nil
}

// upsertDotenv replaces the last active `KEY=` assignment (keeping a single one) or appends it.
func upsertDotenv(content, key, value string) string {
	lines := strings.Split(content, "\n")
	last := -1
	for i, line := range lines {
		t := strings.TrimPrefix(strings.TrimSpace(line), "export ")
		if k, _, ok := strings.Cut(t, "="); ok && strings.TrimSpace(k) == key && !strings.HasPrefix(strings.TrimSpace(line), "#") {
			last = i
		}
	}
	assignment := key + "=" + value
	if last >= 0 {
		var out []string
		for i, line := range lines {
			t := strings.TrimPrefix(strings.TrimSpace(line), "export ")
			k, _, ok := strings.Cut(t, "=")
			if ok && strings.TrimSpace(k) == key && !strings.HasPrefix(strings.TrimSpace(line), "#") {
				if i != last {
					continue
				}
				out = append(out, assignment)
				continue
			}
			out = append(out, line)
		}
		return strings.Join(out, "\n")
	}
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return content + assignment + "\n"
}

// brightImagesRepository resolves the GitHub `<owner>/<repo>` that built the Bright images (cosign identity
// and SLSA attestation verification). nodes/bright/.env wins over the process environment.
func brightImagesRepository(repoDir string) (string, error) {
	vals, err := parseDotenvFile(filepath.Join(repoDir, "nodes", "bright", ".env"))
	if err != nil {
		return "", err
	}
	repo := strings.TrimSpace(vals["AITOWN_REPOSITORY"])
	if repo == "" {
		repo = strings.TrimSpace(os.Getenv("AITOWN_REPOSITORY"))
	}
	if repo == "" {
		return "", errors.New("AITOWN_REPOSITORY (<owner>/<repo> that built the Bright images) is required in nodes/bright/.env or the environment: the Bright never starts images whose signature was not verified")
	}
	if !regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`).MatchString(repo) {
		return "", fmt.Errorf("AITOWN_REPOSITORY %q must look like <owner>/<repo>", repo)
	}
	return repo, nil
}
