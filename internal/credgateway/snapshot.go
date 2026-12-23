package credgateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// SnapshotPath is the snapshot-import endpoint of a migration route. It is answered by the gateway itself and
// never proxied: the caller (a factory agent) only names a GitHub repository and a branch, and the gateway
// captures the files of the resolved revision with its GitHub App token, creates a NEW Forgejo repository in the
// configured organization and pushes one parentless commit on `main`. No history, branch, tag, pull request or
// old ref of the source is imported, and nothing is ever deleted.
const SnapshotPath = "/api/v1/repos/snapshot"

// Fixed reason codes of a snapshot import.
const (
	// SnapshotDestinationExistsCode is the 409 of a destination that already exists: nothing was written and
	// nothing was deleted; the response carries the destination state.
	SnapshotDestinationExistsCode = "destination_exists"
	// SnapshotUnsupportedCode is the 422 of a revision holding Git LFS pointers, submodules or entries this
	// mode cannot represent faithfully. Nothing was created.
	SnapshotUnsupportedCode = "snapshot_unsupported"
	// SnapshotTooLargeCode is the 422 of a revision beyond the capture limits. Nothing was created.
	SnapshotTooLargeCode = "snapshot_too_large"
	// SnapshotRefNotFoundCode is the 404 of a branch that does not exist in the source repository.
	SnapshotRefNotFoundCode = "snapshot_ref_not_found"
	// SnapshotFailedCode is the 502 of a capture, create, push or verification failure. `destination_state`
	// tells whether a destination exists; it is never removed automatically.
	SnapshotFailedCode = "snapshot_failed"
)

const (
	// Bounds of one capture: the Hub is small, so an oversized revision is refused instead of buffered.
	snapshotMaxFiles      = 20000
	snapshotMaxBlobBytes  = 64 << 20
	snapshotMaxTotalBytes = 256 << 20
	snapshotMaxMetaBytes  = 1 << 20
	snapshotMaxTreeBytes  = 32 << 20
	snapshotMaxBlobResp   = 96 << 20 // base64 response bound of a maximum-size blob
	snapshotMaxPaths      = 10       // sanitized paths reported in a diagnostic

	snapshotBranch = "main"
	snapshotRef    = "refs/heads/" + snapshotBranch

	snapshotAuthorName  = "aitown snapshot import"
	snapshotAuthorEmail = "snapshot-import@aitown.invalid"

	forgejoRequestTimeout = 300 * time.Second
	forgejoMaxResponse    = 8 << 20
)

var (
	snapshotRefRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$`)
	snapshotSHA40RE = regexp.MustCompile(`^[0-9a-f]{40}$`)
	snapshotLoginRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,39}$`)
)

// snapshotError is a refusal with a fixed machine-readable code; `msg` never echoes a secret.
type snapshotError struct {
	status int
	code   string
	msg    string
	extra  map[string]any
}

func snapshotRefused(status int, code, msg string, extra map[string]any) *snapshotError {
	return &snapshotError{status: status, code: code, msg: msg, extra: extra}
}

func snapshotFailed(msg string) *snapshotError {
	return snapshotRefused(http.StatusBadGateway, SnapshotFailedCode, msg, map[string]any{"destination_state": "none"})
}

// snapshotFile is one captured file: its path, its Git mode and the sha of its blob object.
type snapshotFile struct {
	path string
	mode string
	sha  [20]byte
}

// snapshotCapture is a fully captured revision, ready to be written as one commit.
type snapshotCapture struct {
	sourceCommit string
	objects      []gitObject
	tree         [20]byte
	commit       [20]byte
	files        int
	bytes        int64
}

// GitHub responses used by the capture (only the fields the gateway relies on).
type (
	ghBranch struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	ghCommit struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	ghTreeEntry struct {
		Path string `json:"path"`
		Mode string `json:"mode"`
		Type string `json:"type"`
		SHA  string `json:"sha"`
	}
	ghTree struct {
		Tree      []ghTreeEntry `json:"tree"`
		Truncated bool          `json:"truncated"`
	}
	ghBlob struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
)

// validSnapshotRef accepts a plain branch name: no `refs/` prefix, no traversal, no Git-forbidden components.
func validSnapshotRef(ref string) bool {
	if !snapshotRefRE.MatchString(ref) || strings.HasPrefix(ref, "refs/") {
		return false
	}
	if strings.Contains(ref, "..") || strings.Contains(ref, "//") || strings.HasPrefix(ref, "/") || strings.HasSuffix(ref, "/") {
		return false
	}
	for _, part := range strings.Split(ref, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// validSnapshotPath accepts a repository-relative file path that Git can store.
func validSnapshotPath(p string) bool {
	if p == "" || len(p) > 4096 || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return false
	}
	if strings.ContainsAny(p, "\x00\n\r") {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." || part == ".git" {
			return false
		}
	}
	return true
}

// isLFSPointer reports whether a blob is a Git LFS pointer file instead of the file content.
func isLFSPointer(data []byte) bool {
	if len(data) > 1024 {
		return false
	}
	return bytes.HasPrefix(data, []byte("version https://git-lfs.github.com/spec/v1")) &&
		bytes.Contains(data, []byte("oid sha256:"))
}

// diagnosticPaths sanitizes and bounds the paths reported in a refusal.
func diagnosticPaths(paths []string) []string {
	sort.Strings(paths)
	out := make([]string, 0, snapshotMaxPaths)
	for _, p := range paths {
		if len(out) == snapshotMaxPaths {
			break
		}
		clean := make([]rune, 0, len(p))
		for _, r := range p {
			if r >= 0x20 && r < 0x7f {
				clean = append(clean, r)
			}
		}
		if len(clean) > 200 {
			clean = clean[:200]
		}
		out = append(out, string(clean))
	}
	return out
}

// escapePathSegments percent-escapes every segment of a validated path.
func escapePathSegments(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

// parseSnapshotRequest validates the caller's JSON and returns the source repository and branch. Error messages
// never echo caller-supplied values.
func (m *Migration) parseSnapshotRequest(body []byte) (owner, repo, ref string, merr *migrationError) {
	fields, err := parseTopLevel(body)
	if err != nil {
		return "", "", "", badMigration(err.Error())
	}
	owner, repo, merr = m.parseSourceFields(fields, "snapshot", []string{"clone_addr", "repo_name", "repo_owner", "private", "mirror", "ref"})
	if merr != nil {
		return "", "", "", merr
	}
	raw, ok := fields["ref"]
	if !ok {
		return "", "", "", badMigration("ref is required: name the branch to capture")
	}
	ref, ok = rawString(raw)
	if !ok || !validSnapshotRef(ref) {
		return "", "", "", badMigration("ref must be a plain branch name (no refs/ prefix, no traversal, no control characters)")
	}
	return owner, repo, ref, nil
}

// captureSnapshot reads every file of the revision `ref` currently points at, through the GitHub App token.
func (m *Migration) captureSnapshot(ctx context.Context, owner, repo, ref, token string) (*snapshotCapture, *snapshotError) {
	base := "/repos/" + owner + "/" + repo
	raw, err := m.app.call(ctx, http.MethodGet, base+"/branches/"+escapePathSegments(ref), token, nil, http.StatusOK, snapshotMaxMetaBytes)
	if err != nil {
		var he *githubHTTPError
		if errors.As(err, &he) && he.status == http.StatusNotFound {
			return nil, snapshotRefused(http.StatusNotFound, SnapshotRefNotFoundCode,
				"the source repository has no such branch", nil)
		}
		return nil, snapshotFailed("could not resolve the source branch: " + m.app.scrub(err.Error(), token))
	}
	var branch ghBranch
	if err := json.Unmarshal(raw, &branch); err != nil || !snapshotSHA40RE.MatchString(branch.Commit.SHA) {
		return nil, snapshotFailed("GitHub returned an unreadable branch revision")
	}
	sourceCommit := branch.Commit.SHA

	raw, err = m.app.call(ctx, http.MethodGet, base+"/git/commits/"+sourceCommit, token, nil, http.StatusOK, snapshotMaxMetaBytes)
	if err != nil {
		return nil, snapshotFailed("could not read the source commit: " + m.app.scrub(err.Error(), token))
	}
	var commit ghCommit
	if err := json.Unmarshal(raw, &commit); err != nil || !snapshotSHA40RE.MatchString(commit.Tree.SHA) {
		return nil, snapshotFailed("GitHub returned an unreadable source commit")
	}

	raw, err = m.app.call(ctx, http.MethodGet, base+"/git/trees/"+commit.Tree.SHA+"?recursive=1", token, nil, http.StatusOK, snapshotMaxTreeBytes)
	if err != nil {
		return nil, snapshotFailed("could not read the source tree: " + m.app.scrub(err.Error(), token))
	}
	var tree ghTree
	if err := json.Unmarshal(raw, &tree); err != nil {
		return nil, snapshotFailed("GitHub returned an unreadable source tree")
	}
	if tree.Truncated {
		return nil, snapshotRefused(http.StatusUnprocessableEntity, SnapshotTooLargeCode,
			"the source tree is too large to capture in one snapshot import", nil)
	}

	type entry struct{ path, mode, sha string }
	var blobs []entry
	var submodules, unsupported []string
	for _, e := range tree.Tree {
		switch {
		case e.Type == "commit" || e.Mode == "160000":
			submodules = append(submodules, e.Path)
		case e.Type == "tree":
			// directories are already expanded by the recursive listing
		case e.Type == "blob" && (e.Mode == "100644" || e.Mode == "100755" || e.Mode == "120000"):
			if !validSnapshotPath(e.Path) || !snapshotSHA40RE.MatchString(e.SHA) {
				unsupported = append(unsupported, e.Path)
				continue
			}
			blobs = append(blobs, entry{path: e.Path, mode: e.Mode, sha: e.SHA})
		default:
			unsupported = append(unsupported, e.Path)
		}
	}
	if len(blobs) > snapshotMaxFiles {
		return nil, snapshotRefused(http.StatusUnprocessableEntity, SnapshotTooLargeCode,
			"the source revision holds more files than a snapshot import accepts", nil)
	}

	sort.Slice(blobs, func(i, j int) bool { return blobs[i].path < blobs[j].path })
	root := newPathNode()
	objects := make([]gitObject, 0, len(blobs)+8)
	var lfs []string
	var total int64
	for _, e := range blobs {
		raw, err := m.app.call(ctx, http.MethodGet, base+"/git/blobs/"+e.sha, token, nil, http.StatusOK, snapshotMaxBlobResp)
		if err != nil {
			return nil, snapshotFailed("could not read a source file: " + m.app.scrub(err.Error(), token))
		}
		var blob ghBlob
		if err := json.Unmarshal(raw, &blob); err != nil || blob.Encoding != "base64" {
			return nil, snapshotRefused(http.StatusUnprocessableEntity, SnapshotUnsupportedCode,
				"a source file is too large to be read through the GitHub API", map[string]any{
					"lfs_files": 0, "submodules": 0, "paths": diagnosticPaths([]string{e.path}),
				})
		}
		data, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(blob.Content), ""))
		if err != nil {
			return nil, snapshotFailed("GitHub returned an unreadable source file")
		}
		if len(data) > snapshotMaxBlobBytes || total+int64(len(data)) > snapshotMaxTotalBytes {
			return nil, snapshotRefused(http.StatusUnprocessableEntity, SnapshotTooLargeCode,
				"the source revision is larger than a snapshot import accepts", nil)
		}
		total += int64(len(data))
		if isLFSPointer(data) {
			lfs = append(lfs, e.path)
		}
		obj := newGitObject(gitTypeBlob, data)
		objects = append(objects, obj)
		if !root.insert(e.path, snapshotFile{path: e.path, mode: e.mode, sha: obj.sha}) {
			unsupported = append(unsupported, e.path)
		}
	}

	if len(submodules) > 0 || len(lfs) > 0 || len(unsupported) > 0 {
		return nil, snapshotRefused(http.StatusUnprocessableEntity, SnapshotUnsupportedCode,
			"the source revision holds content this snapshot import cannot represent (Git LFS pointers, submodules or unsupported entries)",
			map[string]any{
				"lfs_files":  len(lfs),
				"submodules": len(submodules),
				"paths":      diagnosticPaths(append(append(append([]string{}, lfs...), submodules...), unsupported...)),
			})
	}

	treeSha := root.build(&objects)
	message := "Snapshot import of https://github.com/" + owner + "/" + repo + "\n\n" +
		"Source-Repository: https://github.com/" + owner + "/" + repo + "\n" +
		"Source-Ref: " + ref + "\n" +
		"Source-Commit: " + sourceCommit + "\n" +
		"Source-Mode: snapshot (no Git history, no branches, no tags)\n"
	commitObj := commitObject(treeSha, snapshotAuthorName, snapshotAuthorEmail, m.app.now().Unix(), message)
	objects = append(objects, commitObj)

	return &snapshotCapture{
		sourceCommit: sourceCommit,
		objects:      objects,
		tree:         treeSha,
		commit:       commitObj.sha,
		files:        len(blobs),
		bytes:        total,
	}, nil
}

// forgejoClient talks to the one Forgejo instance of the route with the importer credential. Nothing it returns
// ever contains the credential.
type forgejoClient struct {
	base  *url.URL
	token string
	http  *http.Client
}

func (m *Migration) attachForgejo(c *http.Client, base *url.URL, token string) {
	m.forgejo = &forgejoClient{base: base, token: token, http: c}
}

// api performs one Forgejo API call with the importer token.
func (f *forgejoClient) api(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		enc, err := json.Marshal(body)
		if err != nil {
			return 0, nil, errors.New("could not encode the Forgejo request")
		}
		rdr = bytes.NewReader(enc)
	}
	req, err := http.NewRequestWithContext(ctx, method, f.base.String()+path, rdr)
	if err != nil {
		return 0, nil, errors.New("could not build the Forgejo request")
	}
	req.Header.Set("Authorization", "token "+f.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "aitown-credential-gateway")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := f.http.Do(req)
	if err != nil {
		return 0, nil, errors.New("Forgejo request failed")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, forgejoMaxResponse))
	if err != nil {
		return resp.StatusCode, nil, errors.New("Forgejo response is unreadable")
	}
	return resp.StatusCode, raw, nil
}

// forgejoRepo is the fixed whitelist of destination metadata the gateway reports.
type forgejoRepo struct {
	Private       bool   `json:"private"`
	Mirror        bool   `json:"mirror"`
	Empty         bool   `json:"empty"`
	Archived      bool   `json:"archived"`
	DefaultBranch string `json:"default_branch"`
}

func (f *forgejoClient) repo(ctx context.Context, slug string) (int, forgejoRepo, error) {
	var meta forgejoRepo
	status, raw, err := f.api(ctx, http.MethodGet, "/api/v1/repos/"+slug, nil)
	if err != nil || status == http.StatusNotFound {
		return status, meta, err
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return status, meta, errors.New("Forgejo returned an unreadable repository")
	}
	return status, meta, nil
}

// importerLogin resolves the account of the importer credential: Git HTTP basic auth needs its user name.
func (f *forgejoClient) importerLogin(ctx context.Context) (string, error) {
	status, raw, err := f.api(ctx, http.MethodGet, "/api/v1/user", nil)
	if err != nil || status != http.StatusOK {
		return "", errors.New("the importer credential could not be resolved")
	}
	var who struct {
		Login string `json:"login"`
	}
	if err := json.Unmarshal(raw, &who); err != nil || !snapshotLoginRE.MatchString(who.Login) {
		return "", errors.New("the importer credential has no usable account")
	}
	return who.Login, nil
}

// push sends one packfile creating `ref` in an empty repository (Git smart HTTP receive-pack).
func (f *forgejoClient) push(ctx context.Context, slug, login string, commit [20]byte, pack []byte) error {
	body := receivePackBody(snapshotRef, commit, pack)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.base.String()+"/"+slug+".git/git-receive-pack", bytes.NewReader(body))
	if err != nil {
		return errors.New("could not build the push request")
	}
	req.SetBasicAuth(login, f.token)
	req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
	req.Header.Set("Accept", "application/x-git-receive-pack-result")
	req.Header.Set("User-Agent", "aitown-credential-gateway")
	req.ContentLength = int64(len(body))
	resp, err := f.http.Do(req)
	if err != nil {
		return errors.New("the push to Forgejo failed")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, forgejoMaxResponse))
	if err != nil {
		return errors.New("the push response is unreadable")
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Forgejo refused the push (HTTP %d)", resp.StatusCode)
	}
	st := parseReceiveStatus(raw)
	if !st.unpackOK || !st.refOK {
		return errors.New("Forgejo rejected the pushed objects: " + st.refError)
	}
	return nil
}

// verify reads the destination back: exactly one branch `main` at the pushed commit, no tags, and a single
// commit without parents.
func (f *forgejoClient) verify(ctx context.Context, slug string, commit [20]byte) error {
	status, raw, err := f.api(ctx, http.MethodGet, "/api/v1/repos/"+slug+"/branches", nil)
	if err != nil || status != http.StatusOK {
		return errors.New("the destination branches could not be read")
	}
	var branches []struct {
		Name   string `json:"name"`
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := json.Unmarshal(raw, &branches); err != nil {
		return errors.New("the destination branches could not be read")
	}
	if len(branches) != 1 || branches[0].Name != snapshotBranch || branches[0].Commit.ID != hexObject(commit) {
		return errors.New("the destination does not hold exactly one branch main at the imported commit")
	}
	if status, raw, err = f.api(ctx, http.MethodGet, "/api/v1/repos/"+slug+"/tags", nil); err != nil || status != http.StatusOK {
		return errors.New("the destination tags could not be read")
	}
	var tags []json.RawMessage
	if err := json.Unmarshal(raw, &tags); err != nil || len(tags) != 0 {
		return errors.New("the destination holds tags")
	}
	status, raw, err = f.api(ctx, http.MethodGet, "/api/v1/repos/"+slug+"/git/commits/"+hexObject(commit), nil)
	if err != nil || status != http.StatusOK {
		return errors.New("the imported commit could not be read")
	}
	var c struct {
		Parents []json.RawMessage `json:"parents"`
	}
	if err := json.Unmarshal(raw, &c); err != nil || len(c.Parents) != 0 {
		return errors.New("the imported commit has parents")
	}
	return nil
}

// serveSnapshot answers POST SnapshotPath. It writes the response itself and never proxies anything.
func (g *Gateway) serveSnapshot(w http.ResponseWriter, r *http.Request, start time.Time, route *Route, rest string) {
	name := route.Name
	body, ok := g.readMigrationBody(w, r, start, name)
	if !ok {
		return
	}
	m := route.Migration
	owner, repo, ref, merr := m.parseSnapshotRequest(body)
	if merr != nil {
		g.reject(w, r, start, name, merr.status, "aitown credential gateway: "+merr.msg)
		return
	}
	slug := owner + "/" + repo
	ctx := r.Context()

	// Live authorization first: the repository must currently belong to the one configured installation.
	token, minted, err := m.app.token(ctx, owner, repo)
	var denied *authzError
	if errors.As(err, &denied) {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"code":  MigrationSourceDeniedCode,
			"error": "aitown credential gateway: repository " + slug + " is not authorised for import: " + denied.reason,
		})
		g.audit(name, r.Method, route.logPath(rest), http.StatusForbidden, start, "snapshot github app authorization for "+slug+": "+denied.reason)
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"code":  MigrationSourceAuthCode,
			"error": "aitown credential gateway: could not obtain a repository-scoped GitHub installation token for " + slug,
		})
		g.audit(name, r.Method, route.logPath(rest), http.StatusBadGateway, start, "snapshot github app token for "+slug+": "+m.app.scrub(err.Error()))
		return
	}

	capture, serr := m.captureSnapshot(ctx, owner, repo, ref, token)
	if serr != nil {
		g.snapshotRefuse(w, r, start, route, rest, serr)
		return
	}

	fj := m.forgejo
	dest := m.org + "/" + repo
	// The destination is inspected before anything is written: an existing repository is never replaced.
	status, meta, ferr := fj.repo(ctx, dest)
	if ferr != nil {
		g.snapshotRefuse(w, r, start, route, rest, snapshotFailed("the Forgejo destination could not be inspected"))
		return
	}
	if status == http.StatusOK {
		g.snapshotRefuse(w, r, start, route, rest, snapshotRefused(http.StatusConflict, SnapshotDestinationExistsCode,
			"the Forgejo destination "+dest+" already exists; nothing was written and nothing was deleted, and replacing it requires a separate explicit authorization",
			map[string]any{"destination": destinationState(meta, fj.base, dest)}))
		return
	}
	if status != http.StatusNotFound {
		g.snapshotRefuse(w, r, start, route, rest, snapshotFailed("the Forgejo destination could not be inspected"))
		return
	}

	login, lerr := fj.importerLogin(ctx)
	if lerr != nil {
		g.snapshotRefuse(w, r, start, route, rest, snapshotFailed("the importer credential could not be resolved"))
		return
	}

	description := "Snapshot of https://github.com/" + owner + "/" + repo + " at " + capture.sourceCommit + " (no Git history)"
	status, _, _ = fj.api(ctx, http.MethodPost, "/api/v1/orgs/"+m.org+"/repos", map[string]any{
		"name": repo, "private": true, "auto_init": false, "default_branch": snapshotBranch, "description": description,
	})
	switch {
	case status == http.StatusCreated:
	case status == http.StatusConflict:
		// Another writer created it between the inspection and the create: read the real state back, write nothing.
		_, current, _ := fj.repo(ctx, dest)
		g.snapshotRefuse(w, r, start, route, rest, snapshotRefused(http.StatusConflict, SnapshotDestinationExistsCode,
			"the Forgejo destination "+dest+" already exists; nothing was written and nothing was deleted, and replacing it requires a separate explicit authorization",
			map[string]any{"destination": destinationState(current, fj.base, dest)}))
		return
	default:
		g.snapshotRefuse(w, r, start, route, rest, snapshotRefused(http.StatusBadGateway, SnapshotFailedCode,
			"the Forgejo destination could not be created",
			map[string]any{"destination_state": destinationStateAfter(ctx, fj, dest)}))
		return
	}

	pack, perr := buildPack(capture.objects)
	if perr != nil {
		g.snapshotRefuse(w, r, start, route, rest, snapshotRefused(http.StatusBadGateway, SnapshotFailedCode,
			"the snapshot could not be packed", map[string]any{"destination_state": destinationStateAfter(ctx, fj, dest)}))
		return
	}
	if err := fj.push(ctx, dest, login, capture.commit, pack); err != nil {
		g.snapshotRefuse(w, r, start, route, rest, snapshotRefused(http.StatusBadGateway, SnapshotFailedCode,
			"the snapshot could not be pushed; the destination was left untouched and is never deleted automatically",
			map[string]any{"destination_state": destinationStateAfter(ctx, fj, dest)}))
		return
	}
	if err := fj.verify(ctx, dest, capture.commit); err != nil {
		g.snapshotRefuse(w, r, start, route, rest, snapshotRefused(http.StatusBadGateway, SnapshotFailedCode,
			"the destination does not match the snapshot: "+err.Error(),
			map[string]any{"destination_state": destinationStateAfter(ctx, fj, dest)}))
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"mode":          "snapshot",
		"repo":          dest,
		"url":           fj.base.String() + "/" + dest,
		"branch":        snapshotBranch,
		"commit":        hexObject(capture.commit),
		"source":        "https://github.com/" + owner + "/" + repo,
		"source_ref":    ref,
		"source_commit": capture.sourceCommit,
		"files":         capture.files,
		"bytes":         capture.bytes,
		"private":       true,
		"mirror":        false,
	})
	g.audit(name, r.Method, route.logPath(rest), http.StatusCreated, start,
		"snapshot "+slug+"@"+ref+" ("+capture.sourceCommit+") to "+dest+"; github app token "+
			map[bool]string{true: "minted", false: "cached"}[minted]+"; files "+fmt.Sprint(capture.files))
}

// destinationState is the fixed, sanitized state reported for an existing destination.
func destinationState(meta forgejoRepo, base *url.URL, slug string) map[string]any {
	return map[string]any{
		"private":        meta.Private,
		"mirror":         meta.Mirror,
		"empty":          meta.Empty,
		"archived":       meta.Archived,
		"default_branch": meta.DefaultBranch,
		"url":            base.String() + "/" + slug,
	}
}

// destinationStateAfter reads the destination read-only to report whether it exists and is still empty. It never
// deletes anything.
func destinationStateAfter(ctx context.Context, fj *forgejoClient, slug string) string {
	status, meta, err := fj.repo(ctx, slug)
	switch {
	case err != nil:
		return "unknown"
	case status == http.StatusNotFound:
		return "none"
	case status != http.StatusOK:
		return "unknown"
	}
	if meta.Empty {
		return "created_empty"
	}
	return "created_populated"
}

// snapshotRefuse writes a refusal and audits it.
func (g *Gateway) snapshotRefuse(w http.ResponseWriter, r *http.Request, start time.Time, route *Route, rest string, e *snapshotError) {
	body := map[string]any{"code": e.code, "error": "aitown credential gateway: " + e.msg}
	for k, v := range e.extra {
		body[k] = v
	}
	writeJSON(w, e.status, body)
	g.audit(route.Name, r.Method, route.logPath(rest), e.status, start, "snapshot refused ("+e.code+"): "+e.msg)
}

// readMigrationBody enforces the request hygiene shared by the migration and snapshot endpoints.
func (g *Gateway) readMigrationBody(w http.ResponseWriter, r *http.Request, start time.Time, name string) ([]byte, bool) {
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		g.reject(w, r, start, name, http.StatusBadRequest, "query parameters are not allowed on this route")
		return nil, false
	}
	if ce := r.Header.Get("Content-Encoding"); ce != "" && !strings.EqualFold(ce, "identity") {
		g.reject(w, r, start, name, http.StatusBadRequest, "encoded request bodies are not allowed on this route")
		return nil, false
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		g.reject(w, r, start, name, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return nil, false
	}
	if r.ContentLength > migrationMaxBody {
		g.reject(w, r, start, name, http.StatusRequestEntityTooLarge, "request body too large")
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, migrationMaxBody))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			g.reject(w, r, start, name, http.StatusRequestEntityTooLarge, "request body too large")
		} else {
			g.reject(w, r, start, name, http.StatusBadRequest, "unreadable request body")
		}
		return nil, false
	}
	return body, true
}
