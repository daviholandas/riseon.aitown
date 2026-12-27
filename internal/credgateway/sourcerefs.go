package credgateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
)

// SourceRefsPath is the read-only source-evidence endpoint of a migration route. It is answered by the gateway
// itself and never proxied: the caller (a factory agent) only names a GitHub repository, and the gateway reads
// the refs of that repository with a repository-scoped GitHub App installation token (contents:read), authorised
// live against the one configured installation. It writes nothing anywhere, deletes nothing, contacts no Forgejo
// and never returns a token, a key or a raw GitHub body: the response is a fixed whitelist of validated ref names
// and commit SHAs, which is what proves that an imported destination holds the same refs as its private source.
const SourceRefsPath = "/source-refs"

// SourceRefsFailedCode is the `code` of the 502 JSON body returned when the source refs could not be read (the
// repository itself was authorised, so this is an outage, never a denial).
const SourceRefsFailedCode = "source_refs_failed"

const (
	sourceRefsPageSize = 100
	// sourceRefsMaxPages bounds one listing: 1000 branches and 1000 tags. A larger source is reported with
	// `truncated: true` instead of being cut silently.
	sourceRefsMaxPages = 10
	sourceRefsMaxResp  = 4 << 20
)

// sourceRefNameRE accepts the characters of a ref name the gateway is willing to report; anything else fails
// the whole listing closed instead of being echoed back to the caller.
var sourceRefNameRE = regexp.MustCompile(`^[A-Za-z0-9._/@+-]{1,255}$`)

// validSourceRefName accepts a plain ref name: no traversal, no empty component, no leading or trailing slash.
func validSourceRefName(name string) bool {
	if !sourceRefNameRE.MatchString(name) || strings.Contains(name, "..") {
		return false
	}
	if strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.Contains(name, "//") {
		return false
	}
	return true
}

// SourceRef is one validated ref of the source repository.
type SourceRef struct {
	Name string `json:"name"`
	SHA  string `json:"sha"`
}

// SourceBranch is one validated branch of the source repository, with the protection flag GitHub reports for
// it (readable with contents:read; branch protection rules themselves are never read).
type SourceBranch struct {
	SourceRef
	Protected bool `json:"protected"`
}

// SourceRefs is the body of a successful POST /source-refs: the sanitised refs of the source repository.
type SourceRefs struct {
	Repository    string         `json:"repository"`
	Private       bool           `json:"private"`
	DefaultBranch string         `json:"default_branch"`
	Branches      []SourceBranch `json:"branches"`
	Tags          []SourceRef    `json:"tags"`
	Truncated     bool           `json:"truncated"`
}

// parseSourceRefsRequest validates the caller's JSON and returns the source repository. It accepts exactly the
// source fields of an import, so the same repository validation (including the mandatory deny list) applies.
func (m *Migration) parseSourceRefsRequest(body []byte) (owner, repo string, merr *migrationError) {
	fields, err := parseTopLevel(body)
	if err != nil {
		return "", "", badMigration(err.Error())
	}
	return m.parseSourceFields(fields, "source-refs", []string{"clone_addr", "repo_name"})
}

// readSourceRefs reads the repository description, branches and tags of owner/repo with an installation token
// scoped to exactly that repository. Every name and SHA is validated; an unusable entry fails the whole read.
func (m *Migration) readSourceRefs(ctx context.Context, owner, repo, token string) (*SourceRefs, error) {
	base := "/repos/" + owner + "/" + repo
	raw, err := m.app.call(ctx, http.MethodGet, base, token, nil, http.StatusOK, snapshotMaxMetaBytes)
	if err != nil {
		return nil, err
	}
	var meta struct {
		Private       bool   `json:"private"`
		DefaultBranch string `json:"default_branch"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil || !validSourceRefName(meta.DefaultBranch) {
		return nil, errors.New("GitHub returned an unreadable repository description")
	}
	branches, branchesTruncated, err := m.listSourceBranches(ctx, base+"/branches", token)
	if err != nil {
		return nil, err
	}
	tags, tagsTruncated, err := m.listSourceTags(ctx, base+"/tags", token)
	if err != nil {
		return nil, err
	}
	sort.Slice(branches, func(i, j int) bool { return branches[i].Name < branches[j].Name })
	sort.Slice(tags, func(i, j int) bool { return tags[i].Name < tags[j].Name })
	return &SourceRefs{
		Repository:    owner + "/" + repo,
		Private:       meta.Private,
		DefaultBranch: meta.DefaultBranch,
		Branches:      branches,
		Tags:          tags,
		Truncated:     branchesTruncated || tagsTruncated,
	}, nil
}

func (m *Migration) listSourceBranches(ctx context.Context, path, token string) ([]SourceBranch, bool, error) {
	out := make([]SourceBranch, 0, sourceRefsPageSize)
	for page := 1; page <= sourceRefsMaxPages; page++ {
		raw, err := m.app.call(ctx, http.MethodGet, fmt.Sprintf("%s?per_page=%d&page=%d", path, sourceRefsPageSize, page),
			token, nil, http.StatusOK, sourceRefsMaxResp)
		if err != nil {
			return nil, false, err
		}
		var batch []struct {
			Name      string `json:"name"`
			Protected bool   `json:"protected"`
			Commit    struct {
				SHA string `json:"sha"`
			} `json:"commit"`
		}
		if err := json.Unmarshal(raw, &batch); err != nil {
			return nil, false, errors.New("GitHub returned an unreadable branch listing")
		}
		for _, b := range batch {
			if !validSourceRefName(b.Name) || !snapshotSHA40RE.MatchString(b.Commit.SHA) {
				return nil, false, errors.New("GitHub returned an unusable branch entry")
			}
			out = append(out, SourceBranch{SourceRef: SourceRef{Name: b.Name, SHA: b.Commit.SHA}, Protected: b.Protected})
		}
		if len(batch) < sourceRefsPageSize {
			return out, false, nil
		}
		if page == sourceRefsMaxPages {
			return out, true, nil
		}
	}
	return out, true, nil
}

func (m *Migration) listSourceTags(ctx context.Context, path, token string) ([]SourceRef, bool, error) {
	out := make([]SourceRef, 0, sourceRefsPageSize)
	for page := 1; page <= sourceRefsMaxPages; page++ {
		raw, err := m.app.call(ctx, http.MethodGet, fmt.Sprintf("%s?per_page=%d&page=%d", path, sourceRefsPageSize, page),
			token, nil, http.StatusOK, sourceRefsMaxResp)
		if err != nil {
			return nil, false, err
		}
		var batch []struct {
			Name   string `json:"name"`
			Commit struct {
				SHA string `json:"sha"`
			} `json:"commit"`
		}
		if err := json.Unmarshal(raw, &batch); err != nil {
			return nil, false, errors.New("GitHub returned an unreadable tag listing")
		}
		for _, t := range batch {
			if !validSourceRefName(t.Name) || !snapshotSHA40RE.MatchString(t.Commit.SHA) {
				return nil, false, errors.New("GitHub returned an unusable tag entry")
			}
			out = append(out, SourceRef{Name: t.Name, SHA: t.Commit.SHA})
		}
		if len(batch) < sourceRefsPageSize {
			return out, false, nil
		}
		if page == sourceRefsMaxPages {
			return out, true, nil
		}
	}
	return out, true, nil
}

// serveSourceRefs answers POST SourceRefsPath. It writes the response itself, never proxies anything and never
// mutates anything: it is the read-only evidence a caller needs to compare an imported destination with its
// private GitHub source.
func (g *Gateway) serveSourceRefs(w http.ResponseWriter, r *http.Request, start time.Time, route *Route, rest string) {
	name := route.Name
	body, ok := g.readMigrationBody(w, r, start, name)
	if !ok {
		return
	}
	m := route.Migration
	owner, repo, merr := m.parseSourceRefsRequest(body)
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
		g.audit(name, r.Method, route.logPath(rest), http.StatusForbidden, start, "source refs github app authorization for "+slug+": "+denied.reason)
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"code":  MigrationSourceAuthCode,
			"error": "aitown credential gateway: could not obtain a repository-scoped GitHub installation token for " + slug,
		})
		g.audit(name, r.Method, route.logPath(rest), http.StatusBadGateway, start, "source refs github app token for "+slug+": "+m.app.scrub(err.Error()))
		return
	}

	refs, rerr := m.readSourceRefs(ctx, owner, repo, token)
	if rerr != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"code":  SourceRefsFailedCode,
			"error": "aitown credential gateway: could not read the refs of " + slug,
		})
		g.audit(name, r.Method, route.logPath(rest), http.StatusBadGateway, start, "source refs for "+slug+": "+m.app.scrub(rerr.Error(), token))
		return
	}

	writeJSON(w, http.StatusOK, refs)
	g.audit(name, r.Method, route.logPath(rest), http.StatusOK, start,
		fmt.Sprintf("source refs %s: branches %d, tags %d, truncated %t; github app token %s",
			slug, len(refs.Branches), len(refs.Tags), refs.Truncated, map[bool]string{true: "minted", false: "cached"}[minted]))
}
