package credgateway

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const snapshotTestPath = "/forgejo-import" + SnapshotPath

// sourceFile is one file of the fake source revision.
type sourceFile struct {
	path    string
	mode    string
	content []byte
	typ     string // "blob" (default) or "commit" (submodule)
}

func gitBlobSHA(content []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(content))
	h.Write(content)
	return hex.EncodeToString(h.Sum(nil))
}

// newFakeSnapshot builds a fake revision whose blob shas are the real Git object ids.
func newFakeSnapshot(owner, repo, branch string, files []sourceFile) *fakeSnapshot {
	snap := &fakeSnapshot{
		Owner: owner, Repo: repo,
		Branches: map[string]string{branch: strings.Repeat("a", 40)},
		Trees:    map[string]string{strings.Repeat("a", 40): strings.Repeat("b", 40)},
		Blobs:    map[string][]byte{},
	}
	for _, f := range files {
		typ := f.typ
		if typ == "" {
			typ = "blob"
		}
		sha := gitBlobSHA(f.content)
		if typ == "commit" {
			sha = strings.Repeat("c", 40)
		} else {
			snap.Blobs[sha] = f.content
		}
		snap.Entries = append(snap.Entries, fakeTreeEntry{Path: f.path, Mode: f.mode, Type: typ, SHA: sha})
	}
	return snap
}

// snapshotRepo is one destination repository of the fake Forgejo.
type snapshotRepo struct {
	dir  string
	meta map[string]any
}

// snapshotForgejo is a Forgejo stand-in that really accepts the pushed pack with `git receive-pack`, so the
// destination state asserted by the tests is what Git itself stored.
type snapshotForgejo struct {
	t                *testing.T
	org              string
	token            string
	login            string
	base             string
	root             string
	mu               sync.Mutex
	repos            map[string]*snapshotRepo
	creates          []map[string]any
	errors           []string
	deletes          int
	pushes           int
	failPush         bool
	losePushResponse bool
	conflictOnCreate bool
	commitTreeAsSelf bool
	treeRequests     int
}

func newSnapshotForgejo(t *testing.T, org, token string) *snapshotForgejo {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is required to verify the pushed pack")
	}
	return &snapshotForgejo{
		t: t, org: org, token: token, login: "importer", base: "https://forgejo.example.com",
		root: t.TempDir(), repos: map[string]*snapshotRepo{},
	}
}

// add registers an already existing destination.
func (s *snapshotForgejo) add(slug string, meta map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.repos[slug] = &snapshotRepo{dir: s.initBare(), meta: meta}
}

// initBare creates a bare repository. It runs inside HTTP handlers, so it never touches *testing.T.
func (s *snapshotForgejo) initBare() string {
	dir, err := os.MkdirTemp(s.root, "repo-")
	if err != nil {
		s.errors = append(s.errors, "mkdir: "+err.Error())
		return s.root
	}
	// The destination default branch is fixed, never the machine's init.defaultBranch: HEAD must resolve to the
	// branch the import pushes, on every machine that runs these tests.
	if out, err := exec.Command("git", "init", "--bare", "--quiet", "--initial-branch=main", dir).CombinedOutput(); err != nil {
		s.errors = append(s.errors, "git init: "+err.Error()+" "+string(out))
	}
	return dir
}

func (s *snapshotForgejo) handler(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.Method == http.MethodDelete:
		s.deletes++
		w.WriteHeader(http.StatusNotFound)
	case r.URL.Path == "/api/v1/user":
		if r.Header.Get("Authorization") != "token "+s.token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"login": s.login})
	case strings.HasPrefix(r.URL.Path, "/api/v1/orgs/") && strings.HasSuffix(r.URL.Path, "/repos") && r.Method == http.MethodPost:
		if r.Header.Get("Authorization") != "token "+s.token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.creates = append(s.creates, body)
		name, _ := body["name"].(string)
		slug := s.org + "/" + name
		_, exists := s.repos[slug]
		if exists || s.conflictOnCreate {
			// A concurrent writer created it first: the repository now exists and must be reported, not replaced.
			if !exists {
				s.repos[slug] = &snapshotRepo{dir: s.initBare(), meta: map[string]any{
					"private": true, "mirror": false, "empty": true, "archived": false, "default_branch": "main",
				}}
			}
			w.WriteHeader(http.StatusConflict)
			return
		}
		s.repos[slug] = &snapshotRepo{dir: s.initBare(), meta: map[string]any{
			"private": true, "mirror": false, "empty": true, "archived": false, "default_branch": "main",
		}}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"full_name": slug})
	case strings.HasSuffix(r.URL.Path, ".git/git-receive-pack") && r.Method == http.MethodPost:
		s.push(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/v1/repos/"):
		s.read(w, r)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (s *snapshotForgejo) push(w http.ResponseWriter, r *http.Request) {
	slug := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), ".git/git-receive-pack")
	repo, ok := s.repos[slug]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	login, pass, ok := r.BasicAuth()
	if !ok || login != s.login || pass != s.token {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Header.Get("Content-Type") != "application/x-git-receive-pack-request" {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	s.pushes++
	if s.failPush {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	body, _ := io.ReadAll(r.Body)
	cmd := exec.Command("git", "receive-pack", "--stateless-rpc", repo.dir)
	cmd.Stdin = bytes.NewReader(body)
	out, err := cmd.Output()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	repo.meta["empty"] = false
	if s.losePushResponse {
		// The pack was accepted and the response was lost: the gateway must read the destination back.
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
	_, _ = w.Write(out)
}

func (s *snapshotForgejo) read(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "token "+s.token {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	seg := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/repos/"), "/")
	if len(seg) < 2 {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	repo, ok := s.repos[seg[0]+"/"+seg[1]]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case len(seg) == 2:
		_ = json.NewEncoder(w).Encode(repo.meta)
	case len(seg) == 3 && seg[2] == "branches":
		_ = json.NewEncoder(w).Encode(s.refs(repo.dir, "refs/heads"))
	case len(seg) == 3 && seg[2] == "tags":
		_ = json.NewEncoder(w).Encode(s.refs(repo.dir, "refs/tags"))
	case len(seg) == 5 && seg[2] == "git" && seg[3] == "commits":
		out, err := exec.Command("git", "--git-dir", repo.dir, "rev-list", "--parents", "-n", "1", seg[4]).Output()
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		tree, err := exec.Command("git", "--git-dir", repo.dir, "rev-parse", seg[4]+"^{tree}").Output()
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fields := strings.Fields(string(out))
		parents := make([]map[string]string, 0, len(fields)-1)
		for _, p := range fields[1:] {
			parents = append(parents, map[string]string{"sha": p})
		}
		if s.commitTreeAsSelf {
			// Match Forgejo's real /git/commits response: no top-level tree, commit.tree.sha set to the commit SHA.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sha": seg[4], "parents": parents,
				"commit": map[string]any{"tree": map[string]string{"sha": seg[4]}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sha": seg[4], "parents": parents, "tree": map[string]string{"sha": strings.TrimSpace(string(tree))},
		})
	case len(seg) == 5 && seg[2] == "git" && seg[3] == "trees":
		s.treeRequests++
		out, err := exec.Command("git", "--git-dir", repo.dir, "ls-tree", "-r", "-t", seg[4]).Output()
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var entries []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if line == "" {
				continue
			}
			tab := strings.IndexByte(line, '\t')
			if tab <= 0 {
				continue
			}
			meta := strings.Fields(line[:tab])
			if len(meta) != 3 {
				continue
			}
			entries = append(entries, map[string]any{
				"mode": meta[0], "type": meta[1], "sha": meta[2], "path": line[tab+1:],
			})
		}
		perPage := len(entries)
		if v, err := strconv.Atoi(r.URL.Query().Get("per_page")); err == nil && v > 0 {
			perPage = v
		}
		page := 1
		if v, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && v > 0 {
			page = v
		}
		start := (page - 1) * perPage
		var slice []map[string]any
		if start < len(entries) {
			end := start + perPage
			if end > len(entries) {
				end = len(entries)
			}
			slice = entries[start:end]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sha": seg[4], "tree": slice, "truncated": len(slice) < len(entries), "total_count": len(entries),
		})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (s *snapshotForgejo) refs(dir, prefix string) []map[string]any {
	out, err := exec.Command("git", "--git-dir", dir, "for-each-ref", "--format=%(refname:short) %(objectname)", prefix).Output()
	if err != nil {
		s.errors = append(s.errors, "for-each-ref: "+err.Error())
	}
	list := []map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		list = append(list, map[string]any{"name": fields[0], "commit": map[string]string{"id": fields[1]}})
	}
	return list
}

func (s *snapshotForgejo) git(dir string, args ...string) string {
	s.t.Helper()
	out, err := exec.Command("git", append([]string{"--git-dir", dir}, args...)...).CombinedOutput()
	if err != nil {
		s.t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// newSnapshotHarness wires the gateway, the fake GitHub revision and the fake Forgejo.
func newSnapshotHarness(t *testing.T, files []sourceFile) (*importHarness, *snapshotForgejo, *fakeSnapshot) {
	t.Helper()
	fj := newSnapshotForgejo(t, importOrg, importerToken)
	h := newImportHarness(t, fj.handler, migrationEnv(), "203.0.113.7", nil)
	snap := newFakeSnapshot("acme", "widget", "master", files)
	h.github.with(func(f *fakeGitHub) { f.snapshot = snap })
	return h, fj, snap
}

func postSnapshot(gw *Gateway, body string) *httptest.ResponseRecorder {
	return serve(gw, http.MethodPost, snapshotTestPath, strings.NewReader(body), jsonHdr)
}

func snapshotBody(ref string) string {
	return `{"clone_addr":"https://github.com/acme/widget.git","repo_name":"widget","ref":"` + ref + `","private":true,"mirror":false}`
}

func decodeSnapshot(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	return out
}

func defaultSourceFiles() []sourceFile {
	return []sourceFile{
		{path: "README.md", mode: "100644", content: []byte("# widget\n")},
		{path: "scripts/build.sh", mode: "100755", content: []byte("#!/bin/sh\necho build\n")},
		{path: "docs/link", mode: "120000", content: []byte("README.md")},
		{path: "src/main.go", mode: "100644", content: []byte("package main\n")},
	}
}

func TestSnapshotImportCreatesOneParentlessCommitOnMain(t *testing.T) {
	h, fj, _ := newSnapshotHarness(t, defaultSourceFiles())
	rec := postSnapshot(h.gw, snapshotBody("master"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	out := decodeSnapshot(t, rec)
	if out["mode"] != "snapshot" || out["repo"] != importOrg+"/widget" || out["branch"] != "main" ||
		out["source_ref"] != "master" || out["source_commit"] != strings.Repeat("a", 40) ||
		out["private"] != true || out["mirror"] != false || out["files"] != float64(4) {
		t.Fatalf("response %v", out)
	}
	commit, _ := out["commit"].(string)
	if len(commit) != 40 {
		t.Fatalf("commit %q", commit)
	}

	dir := fj.repos[importOrg+"/widget"].dir
	if got := fj.git(dir, "for-each-ref", "--format=%(refname)", "refs/heads"); got != "refs/heads/main" {
		t.Fatalf("branches %q", got)
	}
	if got := fj.git(dir, "for-each-ref", "--format=%(refname)", "refs/tags"); got != "" {
		t.Fatalf("tags %q", got)
	}
	if got := fj.git(dir, "for-each-ref", "--format=%(refname)", "refs/pull"); got != "" {
		t.Fatalf("pull refs %q", got)
	}
	if got := fj.git(dir, "rev-list", "--count", "main"); got != "1" {
		t.Fatalf("commit count %q", got)
	}
	if got := fj.git(dir, "rev-list", "--parents", "-n", "1", "main"); got != commit {
		t.Fatalf("commit has parents or differs: %q vs %q", got, commit)
	}
	// Content and modes match the captured snapshot.
	want := map[string]string{}
	for _, f := range defaultSourceFiles() {
		want[f.path] = f.mode + " blob"
	}
	got := map[string]string{}
	for _, line := range strings.Split(fj.git(dir, "ls-tree", "-r", "main"), "\n") {
		fields := strings.SplitN(line, "\t", 2)
		if len(fields) != 2 {
			t.Fatalf("tree line %q", line)
		}
		meta := strings.Fields(fields[0])
		if len(meta) != 3 {
			t.Fatalf("tree entry %q", line)
		}
		got[fields[1]] = meta[0] + " " + meta[1]
	}
	if len(got) != len(want) {
		t.Fatalf("tree %v", got)
	}
	for path, mode := range want {
		if got[path] != mode {
			t.Fatalf("%s: mode %q want %q", path, got[path], mode)
		}
	}
	for _, f := range defaultSourceFiles() {
		if content := fj.git(dir, "show", "main:"+f.path); content != strings.TrimRight(string(f.content), "\n") {
			t.Fatalf("content of %s: %q", f.path, content)
		}
	}
	if msg := fj.git(dir, "log", "-1", "--format=%B", "main"); !strings.Contains(msg, "Source-Commit: "+strings.Repeat("a", 40)) ||
		!strings.Contains(msg, "no Git history") {
		t.Fatalf("provenance missing: %q", msg)
	}
	// Nothing was deleted and no credential leaked.
	if fj.deletes != 0 {
		t.Fatalf("snapshot deleted something: %d DELETE requests", fj.deletes)
	}
	if len(fj.creates) != 1 || fj.creates[0]["private"] != true || fj.creates[0]["auto_init"] != false ||
		fj.creates[0]["default_branch"] != "main" {
		t.Fatalf("create body %v", fj.creates)
	}
	for _, secret := range []string{importerToken, testKeyB64()} {
		if strings.Contains(rec.Body.String(), secret) || strings.Contains(h.audit.String(), secret) {
			t.Fatalf("credential leaked: %s", secret)
		}
	}
	for _, tok := range h.github.issuedTokens() {
		if strings.Contains(rec.Body.String(), tok) || strings.Contains(h.audit.String(), tok) {
			t.Fatalf("installation token leaked")
		}
	}
}

func TestSnapshotImportRefusesAnExistingDestination(t *testing.T) {
	h, fj, _ := newSnapshotHarness(t, defaultSourceFiles())
	fj.add(importOrg+"/widget", map[string]any{
		"private": false, "mirror": true, "empty": false, "archived": false, "default_branch": "master",
	})
	rec := postSnapshot(h.gw, snapshotBody("master"))
	if rec.Code != http.StatusConflict {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	out := decodeSnapshot(t, rec)
	if out["code"] != SnapshotDestinationExistsCode {
		t.Fatalf("code %v", out["code"])
	}
	dest, _ := out["destination"].(map[string]any)
	if dest == nil || dest["mirror"] != true || dest["default_branch"] != "master" || dest["url"] != fj.base+"/"+importOrg+"/widget" {
		t.Fatalf("destination state %v", out["destination"])
	}
	if len(fj.creates) != 0 || fj.pushes != 0 || fj.deletes != 0 {
		t.Fatalf("nothing may be written or deleted: creates=%d pushes=%d deletes=%d", len(fj.creates), fj.pushes, fj.deletes)
	}
}

func TestSnapshotImportReportsADestinationCreatedConcurrently(t *testing.T) {
	h, fj, _ := newSnapshotHarness(t, defaultSourceFiles())
	fj.conflictOnCreate = true
	rec := postSnapshot(h.gw, snapshotBody("master"))
	if rec.Code != http.StatusConflict {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	out := decodeSnapshot(t, rec)
	dest, _ := out["destination"].(map[string]any)
	if out["code"] != SnapshotDestinationExistsCode || dest == nil || dest["private"] != true || dest["empty"] != true {
		t.Fatalf("body %v", out)
	}
	if fj.pushes != 0 || fj.deletes != 0 {
		t.Fatalf("nothing may be pushed or deleted: pushes=%d deletes=%d", fj.pushes, fj.deletes)
	}
}

func TestSnapshotImportRepeatResumesWithoutWritingOrDeleting(t *testing.T) {
	h, fj, _ := newSnapshotHarness(t, defaultSourceFiles())
	first := postSnapshot(h.gw, snapshotBody("master"))
	if first.Code != http.StatusCreated {
		t.Fatalf("first run: %d %s", first.Code, first.Body.String())
	}
	rec := postSnapshot(h.gw, snapshotBody("master"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("second run: %d %s", rec.Code, rec.Body.String())
	}
	out := decodeSnapshot(t, rec)
	if out["resumed"] != true || out["commit"] != decodeSnapshot(t, first)["commit"] {
		t.Fatalf("a destination that already holds the snapshot must be resumed as it is: %v", out)
	}
	if fj.deletes != 0 || len(fj.creates) != 1 || fj.pushes != 1 {
		t.Fatalf("resume must not write or delete: creates=%d pushes=%d deletes=%d", len(fj.creates), fj.pushes, fj.deletes)
	}
}

func TestSnapshotImportRefusesADestinationThatIsNotThisSnapshot(t *testing.T) {
	h, fj, _ := newSnapshotHarness(t, defaultSourceFiles())
	if rec := postSnapshot(h.gw, snapshotBody("master")); rec.Code != http.StatusCreated {
		t.Fatalf("first run: %d %s", rec.Code, rec.Body.String())
	}
	// One tag is enough: the destination no longer holds exactly this snapshot. The tag names the imported ref
	// explicitly so it never depends on which branch HEAD points at.
	fj.git(fj.repos[importOrg+"/widget"].dir, "tag", "v1", "refs/heads/main")
	rec := postSnapshot(h.gw, snapshotBody("master"))
	if rec.Code != http.StatusConflict || decodeSnapshot(t, rec)["code"] != SnapshotDestinationExistsCode {
		t.Fatalf("second run: %d %s", rec.Code, rec.Body.String())
	}
	if fj.deletes != 0 || len(fj.creates) != 1 || fj.pushes != 1 {
		t.Fatalf("an existing destination must never be written or deleted: creates=%d pushes=%d deletes=%d",
			len(fj.creates), fj.pushes, fj.deletes)
	}
}

func TestSnapshotImportReportsSuccessWhenThePushLandedAndTheResponseWasLost(t *testing.T) {
	h, fj, _ := newSnapshotHarness(t, defaultSourceFiles())
	fj.losePushResponse = true
	rec := postSnapshot(h.gw, snapshotBody("master"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	out := decodeSnapshot(t, rec)
	if out["resumed"] != false {
		t.Fatalf("body %v", out)
	}
	dir := fj.repos[importOrg+"/widget"].dir
	if got := fj.git(dir, "for-each-ref", "--format=%(refname)", "refs/heads"); got != "refs/heads/main" {
		t.Fatalf("branches %q", got)
	}
	if got := fj.git(dir, "rev-list", "--parents", "-n", "1", "main"); got != out["commit"] {
		t.Fatalf("main %q vs reported %v", got, out["commit"])
	}
	if fj.deletes != 0 || len(fj.creates) != 1 || fj.pushes != 1 {
		t.Fatalf("nothing may be retried or deleted: creates=%d pushes=%d deletes=%d", len(fj.creates), fj.pushes, fj.deletes)
	}
}

func TestDestinationStateAfterTrustsTheRefsAndNotTheEmptyFlag(t *testing.T) {
	for _, tc := range []struct {
		name     string
		branches int
		status   int
		want     string
	}{
		{"pushed but the empty flag is still stale", 1, http.StatusOK, destinationPopulated},
		{"no ref at all", 0, http.StatusOK, destinationEmpty},
		{"branches unreadable", 1, http.StatusInternalServerError, destinationUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/repos/org/widget":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"private": true, "mirror": false, "empty": true, "archived": false, "default_branch": "main",
					})
				case "/api/v1/repos/org/widget/branches":
					if tc.status != http.StatusOK {
						w.WriteHeader(tc.status)
						return
					}
					list := []map[string]any{}
					for i := 0; i < tc.branches; i++ {
						list = append(list, map[string]any{"name": "main", "commit": map[string]string{"id": strings.Repeat("a", 40)}})
					}
					_ = json.NewEncoder(w).Encode(list)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			base, err := url.Parse(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			fj := &forgejoClient{base: base, token: "importer", http: srv.Client()}
			if got := destinationStateAfter(context.Background(), fj, "org/widget"); got != tc.want {
				t.Fatalf("destination state = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSnapshotImportStopsOnLFSAndSubmodules(t *testing.T) {
	files := []sourceFile{
		{path: "README.md", mode: "100644", content: []byte("# widget\n")},
		{path: "assets/big.bin", mode: "100644", content: []byte("version https://git-lfs.github.com/spec/v1\noid sha256:" + strings.Repeat("0", 64) + "\nsize 12\n")},
		{path: "vendor/lib", mode: "160000", typ: "commit", content: nil},
	}
	h, fj, _ := newSnapshotHarness(t, files)
	rec := postSnapshot(h.gw, snapshotBody("master"))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	out := decodeSnapshot(t, rec)
	if out["code"] != SnapshotUnsupportedCode || out["lfs_files"] != float64(1) || out["submodules"] != float64(1) {
		t.Fatalf("diagnostic %v", out)
	}
	paths, _ := out["paths"].([]any)
	if len(paths) != 2 {
		t.Fatalf("paths %v", out["paths"])
	}
	if len(fj.creates) != 0 || fj.pushes != 0 || fj.deletes != 0 {
		t.Fatalf("nothing may be created: creates=%d pushes=%d deletes=%d", len(fj.creates), fj.pushes, fj.deletes)
	}
}

func TestSnapshotImportRefusesTruncatedTreeAndUnknownBranch(t *testing.T) {
	h, fj, snap := newSnapshotHarness(t, defaultSourceFiles())
	snap.Truncated = true
	rec := postSnapshot(h.gw, snapshotBody("master"))
	if rec.Code != http.StatusUnprocessableEntity || decodeSnapshot(t, rec)["code"] != SnapshotTooLargeCode {
		t.Fatalf("truncated tree: %d %s", rec.Code, rec.Body.String())
	}
	snap.Truncated = false
	rec = postSnapshot(h.gw, snapshotBody("nope"))
	if rec.Code != http.StatusNotFound || decodeSnapshot(t, rec)["code"] != SnapshotRefNotFoundCode {
		t.Fatalf("unknown branch: %d %s", rec.Code, rec.Body.String())
	}
	if len(fj.creates) != 0 || fj.deletes != 0 {
		t.Fatalf("nothing may be created or deleted")
	}
}

func TestSnapshotImportRefusesRepositoryOutsideTheInstallation(t *testing.T) {
	h, fj, _ := newSnapshotHarness(t, defaultSourceFiles())
	rec := postSnapshot(h.gw, `{"clone_addr":"https://github.com/acme/unknown.git","repo_name":"unknown","ref":"master"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	if decodeSnapshot(t, rec)["code"] != MigrationSourceDeniedCode {
		t.Fatalf("body %s", rec.Body.String())
	}
	if len(fj.creates) != 0 || fj.pushes != 0 {
		t.Fatalf("Forgejo must not be contacted")
	}
}

func TestSnapshotImportRejectsInvalidRequestsBeforeAnyWrite(t *testing.T) {
	h, fj, _ := newSnapshotHarness(t, defaultSourceFiles())
	cases := []struct {
		name, method, target, body, ctype string
		want                              int
	}{
		{"caller credential", http.MethodPost, snapshotTestPath,
			`{"clone_addr":"https://github.com/acme/widget.git","repo_name":"widget","ref":"master","auth_password":"x"}`,
			"application/json", http.StatusForbidden},
		{"unknown field", http.MethodPost, snapshotTestPath,
			`{"clone_addr":"https://github.com/acme/widget.git","repo_name":"widget","ref":"master","service":"git"}`,
			"application/json", http.StatusBadRequest},
		{"missing ref", http.MethodPost, snapshotTestPath,
			`{"clone_addr":"https://github.com/acme/widget.git","repo_name":"widget"}`, "application/json", http.StatusBadRequest},
		{"refs prefix", http.MethodPost, snapshotTestPath, snapshotBody("refs/heads/master"), "application/json", http.StatusBadRequest},
		{"traversal", http.MethodPost, snapshotTestPath, snapshotBody("feature/../../etc"), "application/json", http.StatusBadRequest},
		{"get", http.MethodGet, snapshotTestPath, "", "application/json", http.StatusMethodNotAllowed},
		{"query", http.MethodPost, snapshotTestPath + "?ref=master", snapshotBody("master"), "application/json", http.StatusBadRequest},
		{"content type", http.MethodPost, snapshotTestPath, snapshotBody("master"), "text/plain", http.StatusUnsupportedMediaType},
		{"denied repository", http.MethodPost, snapshotTestPath,
			`{"clone_addr":"https://github.com/acme/riseon.aitown.git","repo_name":"riseon.aitown","ref":"master"}`,
			"application/json", http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hdr := map[string]string{"Content-Type": tc.ctype}
			rec := serve(h.gw, tc.method, tc.target, strings.NewReader(tc.body), hdr)
			if rec.Code != tc.want {
				t.Fatalf("got %d %s", rec.Code, rec.Body.String())
			}
		})
	}
	if len(fj.creates) != 0 || fj.pushes != 0 || fj.deletes != 0 {
		t.Fatalf("invalid requests must never reach the destination")
	}
}

func TestSnapshotImportFailureLeavesTheDestinationAndNeverDeletes(t *testing.T) {
	h, fj, _ := newSnapshotHarness(t, defaultSourceFiles())
	fj.failPush = true
	rec := postSnapshot(h.gw, snapshotBody("master"))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	out := decodeSnapshot(t, rec)
	if out["code"] != SnapshotFailedCode || out["destination_state"] != "created_empty" || out["stage"] != SnapshotStagePush {
		t.Fatalf("body %v", out)
	}
	if fj.deletes != 0 || len(fj.creates) != 1 {
		t.Fatalf("the destination must be left in place: deletes=%d creates=%d", fj.deletes, len(fj.creates))
	}
}

func TestSnapshotPackIsAcceptedByGit(t *testing.T) {
	files := defaultSourceFiles()
	sort.Slice(files, func(i, j int) bool { return files[i].path < files[j].path })
	objects := make([]gitObject, 0, len(files)+4)
	root := newPathNode()
	for _, f := range files {
		obj := newGitObject(gitTypeBlob, f.content)
		objects = append(objects, obj)
		if !root.insert(f.path, snapshotFile{path: f.path, mode: f.mode, sha: obj.sha}) {
			t.Fatalf("insert %s", f.path)
		}
	}
	tree := root.build(&objects)
	commit := commitObject(tree, snapshotAuthorName, snapshotAuthorEmail, 1766000000, "snapshot\n")
	objects = append(objects, commit)
	pack, err := buildPack(objects)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is required")
	}
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "--bare", "--quiet", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	cmd := exec.Command("git", "--git-dir", dir, "index-pack", "--strict", "--stdin")
	cmd.Stdin = bytes.NewReader(pack)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git rejected the pack: %v %s", err, out)
	}
	if got := strings.TrimSpace(string(mustOut(t, dir, "cat-file", "-p", hexObject(commit.sha)))); !strings.HasPrefix(got, "tree ") ||
		strings.Contains(got, "parent ") {
		t.Fatalf("commit object %q", got)
	}
}

func mustOut(t *testing.T, dir string, args ...string) []byte {
	t.Helper()
	out, err := exec.Command("git", append([]string{"--git-dir", dir}, args...)...).Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return out
}

func TestSnapshotImportRepeatResumesUnderForgejoCommitSHAQuirk(t *testing.T) {
	h, fj, _ := newSnapshotHarness(t, defaultSourceFiles())
	fj.commitTreeAsSelf = true
	first := postSnapshot(h.gw, snapshotBody("master"))
	if first.Code != http.StatusCreated {
		t.Fatalf("first run: %d %s", first.Code, first.Body.String())
	}
	rec := postSnapshot(h.gw, snapshotBody("master"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("second run under Forgejo commit.tree.sha quirk: %d %s", rec.Code, rec.Body.String())
	}
	out := decodeSnapshot(t, rec)
	if out["resumed"] != true || out["commit"] != decodeSnapshot(t, first)["commit"] {
		t.Fatalf("expected resumed=true with same commit, got %v", out)
	}
	if fj.treeRequests != 1 || fj.deletes != 0 || len(fj.creates) != 1 || fj.pushes != 1 {
		t.Fatalf("unexpected calls: treeRequests=%d creates=%d pushes=%d deletes=%d",
			fj.treeRequests, len(fj.creates), fj.pushes, fj.deletes)
	}
}

func TestSnapshotImportRefusesDifferentTreeUnderForgejoQuirk(t *testing.T) {
	h, fj, src := newSnapshotHarness(t, defaultSourceFiles())
	fj.commitTreeAsSelf = true
	if rec := postSnapshot(h.gw, snapshotBody("master")); rec.Code != http.StatusCreated {
		t.Fatalf("first run: %d %s", rec.Code, rec.Body.String())
	}
	// Replace the source revision with a different file content: resume must refuse with 409.
	changed := defaultSourceFiles()
	changed[0].content = []byte("changed\n")
	*src = *newFakeSnapshot(src.Owner, src.Repo, "master", changed)
	rec := postSnapshot(h.gw, snapshotBody("master"))
	if rec.Code != http.StatusConflict || decodeSnapshot(t, rec)["code"] != SnapshotDestinationExistsCode {
		t.Fatalf("expected 409 destination_exists, got %d %s", rec.Code, rec.Body.String())
	}
	if fj.deletes != 0 || len(fj.creates) != 1 || fj.pushes != 1 {
		t.Fatalf("nothing may be written or deleted: creates=%d pushes=%d deletes=%d",
			len(fj.creates), fj.pushes, fj.deletes)
	}
}

func TestForgejoTreeSHAPaginationAndRefusals(t *testing.T) {
	blobA := newGitObject(gitTypeBlob, []byte("alpha\n"))
	blobB := newGitObject(gitTypeBlob, []byte("beta\n"))
	root := newPathNode()
	root.insert("a.txt", snapshotFile{path: "a.txt", mode: "100644", sha: blobA.sha})
	root.insert("dir/b.txt", snapshotFile{path: "dir/b.txt", mode: "100644", sha: blobB.sha})
	var objs []gitObject
	want := root.build(&objs)

	validPages := []map[string]any{
		{
			"truncated": true, "total_count": 3,
			"tree": []map[string]any{
				{"path": "a.txt", "mode": "100644", "type": "blob", "sha": hexObject(blobA.sha)},
				{"path": "dir", "mode": "040000", "type": "tree", "sha": strings.Repeat("d", 40)},
			},
		},
		{
			"truncated": true, "total_count": 3,
			"tree": []map[string]any{
				{"path": "dir/b.txt", "mode": "100644", "type": "blob", "sha": hexObject(blobB.sha)},
			},
		},
	}

	for _, tc := range []struct {
		name  string
		pages []map[string]any
		want  bool
	}{
		{"paginated valid tree", validPages, true},
		{"uncounted truncated tree refused", []map[string]any{{"truncated": true, "total_count": 0, "tree": []map[string]any{}}}, false},
		{"submodule refused", []map[string]any{{"truncated": false, "total_count": 1, "tree": []map[string]any{{"path": "sub", "mode": "160000", "type": "commit", "sha": strings.Repeat("c", 40)}}}}, false},
		{"short page count refused", []map[string]any{{"truncated": true, "total_count": 2, "tree": []map[string]any{{"path": "a.txt", "mode": "100644", "type": "blob", "sha": hexObject(blobA.sha)}}}, {"truncated": false, "total_count": 2, "tree": nil}}, false},
		{"duplicate path refused", []map[string]any{{"truncated": false, "total_count": 2, "tree": []map[string]any{{"path": "a.txt", "mode": "100644", "type": "blob", "sha": hexObject(blobA.sha)}, {"path": "a.txt", "mode": "100644", "type": "blob", "sha": hexObject(blobA.sha)}}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				page, _ := strconv.Atoi(r.URL.Query().Get("page"))
				if page < 1 || page > len(tc.pages) {
					_ = json.NewEncoder(w).Encode(map[string]any{"truncated": false, "total_count": 0, "tree": nil})
					return
				}
				_ = json.NewEncoder(w).Encode(tc.pages[page-1])
			}))
			defer srv.Close()
			base, _ := url.Parse(srv.URL)
			fj := &forgejoClient{base: base, token: "importer", http: srv.Client()}
			got, ok := fj.treeSHA(context.Background(), "org/widget", strings.Repeat("a", 40), 2)
			if ok != tc.want {
				t.Fatalf("ok=%v want=%v", ok, tc.want)
			}
			if tc.want && got != want {
				t.Fatalf("got %s want %s", hexObject(got), hexObject(want))
			}
		})
	}
}
