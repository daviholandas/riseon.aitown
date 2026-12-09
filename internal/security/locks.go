package security

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	sha256HexRE     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	dockerFromRE    = regexp.MustCompile(`(?i)^\s*FROM\s+(?:--\S+\s+)*(\S+)(?:\s+AS\s+(\S+))?`)
	dockerArgRE     = regexp.MustCompile(`^\s*ARG\s+([A-Za-z0-9_]+)=(\S*)\s*$`)
	selfBuiltNameRE = regexp.MustCompile(`(^|/)aitown([-/]|$)`)
)

// lockEntry is one entry of security/images.lock.yaml.
type lockEntry struct {
	Ref      string // normalized name:tag
	Digest   string
	Indirect bool
}

type imagesLock struct {
	Entries []lockEntry
	Blocked []string
	Err     error
}

func loadImagesLock(r repo) imagesLock {
	doc, err := r.yamlDoc("security/images.lock.yaml")
	if err != nil {
		return imagesLock{Err: err}
	}
	var l imagesLock
	for _, it := range asList(doc["images"]) {
		mm := asMap(it)
		if mm == nil {
			continue
		}
		l.Entries = append(l.Entries, lockEntry{
			Ref:      normalizeImage(str(mm["image"])),
			Digest:   strings.TrimSpace(str(mm["digest"])),
			Indirect: mm["indirect"] == true,
		})
	}
	for _, b := range asList(doc["blocked"]) {
		l.Blocked = append(l.Blocked, str(b))
	}
	if _, ok := doc["blocked"]; !ok {
		l.Err = fmt.Errorf("missing `blocked` list")
	}
	return l
}

// splitImage splits "registry/name:tag@sha256:digest" into name, tag and digest. Registry ports
// (host:5000/name) are not mistaken for tags.
func splitImage(ref string) (name, tag, digest string) {
	ref = strings.TrimSpace(ref)
	if i := strings.Index(ref, "@"); i >= 0 {
		ref, digest = ref[:i], ref[i+1:]
	}
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref, tag = ref[:i], ref[i+1:]
	}
	return ref, tag, digest
}

// normalizeImage canonicalizes docker.io shorthand so equivalent references compare equal.
func normalizeImage(ref string) string {
	name, tag, _ := splitImage(ref)
	segs := strings.Split(name, "/")
	if len(segs) == 1 {
		name = "docker.io/library/" + name
	} else if !strings.ContainsAny(segs[0], ".:") && segs[0] != "localhost" {
		name = "docker.io/" + name
	}
	name = strings.TrimPrefix(name, "index.docker.io/")
	if tag != "" {
		return name + ":" + tag
	}
	return name
}

func isSelfBuiltName(ref string) bool {
	name, _, _ := splitImage(ref)
	return selfBuiltNameRE.MatchString(name)
}

// imageRef is a digest-pinned reference found in a repository file.
type imageRef struct {
	Source string
	Ref    string // as written
}

// collectImageRefs returns every third-party image reference found in Hub Compose, Hub
// Dockerfiles and Spoke manifests. Self-built Hub images (a `build:` section, or an `aitown`
// image name referenced by digest) are not third-party and are skipped; unpinned references are
// returned with an empty digest so callers can decide.
func collectImageRefs(r repo, compose m) (refs []imageRef) {
	for name, raw := range asMap(compose["services"]) {
		svc := asMap(raw)
		img := strings.TrimSpace(str(svc["image"]))
		if img == "" || svc["build"] != nil || isSelfBuiltName(img) {
			continue
		}
		refs = append(refs, imageRef{"hub/compose.yaml:" + name, img})
	}
	docs, _ := r.yamlTree("spoke")
	for _, d := range docs {
		walk(d.Doc, func(k string, v any) {
			if s, ok := v.(string); ok && k == "image" && strings.Contains(s, "@sha256:") {
				refs = append(refs, imageRef{d.File, s})
			}
		})
	}
	_ = filepath.WalkDir(filepath.Join(r.dir, "hub", "images"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasPrefix(d.Name(), "Dockerfile") {
			return nil
		}
		rel, _ := filepath.Rel(r.dir, p)
		raw, _ := os.ReadFile(p)
		stages := map[string]bool{}
		for _, line := range strings.Split(string(raw), "\n") {
			mt := dockerFromRE.FindStringSubmatch(line)
			if mt == nil {
				continue
			}
			if mt[2] != "" {
				stages[mt[2]] = true
			}
			if mt[1] == "scratch" || stages[mt[1]] {
				continue
			}
			// Every other FROM must be pinned by digest; unpinned ones are kept (with no digest) so
			// sec-images-lock-crossref can reject them. Self-built pinned bases are not third-party.
			if strings.Contains(mt[1], "@sha256:") && isSelfBuiltName(mt[1]) {
				continue
			}
			refs = append(refs, imageRef{filepath.ToSlash(rel), mt[1]})
		}
		return nil
	})
	return refs
}

// checkImagesCrossRef verifies that every digest-pinned third-party image used by Hub and
// Spoke files is in images.lock.yaml with the same digest. Lock entries with an invalid digest
// are reported by sec-images-lock and skipped here.
func checkImagesCrossRef(lock imagesLock, refs []imageRef) []string {
	if lock.Err != nil {
		return []string{"images lock unreadable: " + lock.Err.Error()}
	}
	byRef := map[string][]lockEntry{}
	for _, e := range lock.Entries {
		byRef[e.Ref] = append(byRef[e.Ref], e)
	}
	var problems []string
	for _, ref := range refs {
		_, tag, digest := splitImage(ref.Ref)
		if !sha256DigestRE.MatchString(digest) {
			if strings.HasPrefix(ref.Source, "hub/images/") {
				problems = append(problems, fmt.Sprintf("%s: FROM %s must be pinned by a sha256 digest", ref.Source, ref.Ref))
			}
			continue // other unpinned refs are reported by sec-hub-compose-digests
		}
		norm := normalizeImage(ref.Ref)
		var cands []lockEntry
		if tag != "" {
			cands = byRef[norm]
		} else {
			for _, e := range lock.Entries {
				if n, _, _ := splitImage(e.Ref); n == norm {
					cands = append(cands, e)
				}
			}
		}
		if len(cands) == 0 {
			problems = append(problems, fmt.Sprintf("%s: %s not in images.lock.yaml", ref.Source, norm))
			continue
		}
		matched, comparable := false, false
		for _, e := range cands {
			if !sha256DigestRE.MatchString(e.Digest) {
				continue
			}
			comparable = true
			if e.Digest == digest {
				matched = true
			}
		}
		if comparable && !matched {
			problems = append(problems, fmt.Sprintf("%s: digest of %s differs from images.lock.yaml", ref.Source, norm))
		}
	}
	return problems
}

// checkImagesLockUsed reports lock entries that no Hub/Spoke file references and that are not
// explicitly marked `indirect: true` (e.g. images pulled by a Helm chart).
func checkImagesLockUsed(lock imagesLock, refs []imageRef) []string {
	if lock.Err != nil {
		return []string{"images lock unreadable: " + lock.Err.Error()}
	}
	used := map[string]bool{}
	for _, ref := range refs {
		used[normalizeImage(ref.Ref)] = true
	}
	var problems []string
	for _, e := range lock.Entries {
		if e.Indirect || used[e.Ref] {
			continue
		}
		problems = append(problems, e.Ref+" is unused (reference it or mark `indirect: true`)")
	}
	sort.Strings(problems)
	return problems
}

// checkImagesLockUnblocked rejects floating tags, duplicate refs with different digests and a
// non-empty `blocked` list.
func checkImagesLockUnblocked(lock imagesLock) []string {
	if lock.Err != nil {
		return []string{"images lock unreadable: " + lock.Err.Error()}
	}
	var problems []string
	if len(lock.Blocked) > 0 {
		problems = append(problems, "blocked entries present: "+strings.Join(lock.Blocked, ", "))
	}
	seen := map[string]string{}
	for _, e := range lock.Entries {
		_, tag, _ := splitImage(e.Ref)
		if tag == "" || tag == "latest" {
			problems = append(problems, e.Ref+" uses a floating or missing tag")
		}
		if d, ok := seen[e.Ref]; ok && d != e.Digest {
			problems = append(problems, e.Ref+" listed twice with different digests")
		}
		seen[e.Ref] = e.Digest
	}
	return problems
}

// checkArtifactsCrossRef verifies Dockerfile `ARG <NAME>_VERSION` / `ARG <NAME>_SHA256` pairs
// against security/artifacts.lock.yaml. An artifact entry may carry `dockerfile_sha256` when the
// Dockerfile verifies a different release asset than the host installer (`sha256`).
func checkArtifactsCrossRef(r repo) []string {
	doc, err := r.yamlDoc("security/artifacts.lock.yaml")
	if err != nil {
		return []string{"artifacts lock unreadable: " + err.Error()}
	}
	type art struct{ version, sha, dockerSha string }
	lock := map[string]art{}
	for _, it := range asList(doc["artifacts"]) {
		mm := asMap(it)
		lock[str(mm["name"])] = art{str(mm["version"]), str(mm["sha256"]), str(mm["dockerfile_sha256"])}
	}
	var problems []string
	_ = filepath.WalkDir(filepath.Join(r.dir, "hub", "images"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasPrefix(d.Name(), "Dockerfile") {
			return nil
		}
		rel, _ := filepath.Rel(r.dir, p)
		raw, _ := os.ReadFile(p)
		args := map[string]string{}
		for _, line := range strings.Split(string(raw), "\n") {
			if mt := dockerArgRE.FindStringSubmatch(line); mt != nil {
				args[mt[1]] = mt[2]
			}
		}
		for name, val := range args {
			base, ok := strings.CutSuffix(name, "_SHA256")
			if !ok {
				continue
			}
			a, listed := lock[strings.ToLower(strings.ReplaceAll(base, "_", "-"))]
			if !listed {
				continue
			}
			want := a.sha
			if a.dockerSha != "" {
				want = a.dockerSha
			}
			if !sha256HexRE.MatchString(val) || val != want {
				problems = append(problems, fmt.Sprintf("%s: ARG %s does not match artifacts.lock.yaml", filepath.ToSlash(rel), name))
			}
			if v, ok := args[base+"_VERSION"]; ok && v != a.version {
				problems = append(problems, fmt.Sprintf("%s: ARG %s_VERSION=%s differs from artifacts.lock.yaml (%s)", filepath.ToSlash(rel), base, v, a.version))
			}
		}
		return nil
	})
	sort.Strings(problems)
	return problems
}
