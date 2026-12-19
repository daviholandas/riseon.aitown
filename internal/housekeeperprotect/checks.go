package housekeeperprotect

import (
	"context"
	"fmt"
	"net/http"
	"path"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Required status checks.
//
// A required check that never reports blocks every pull request forever, so the default set is derived from the
// workflows the default branch actually runs, keeping only jobs whose context name is stable:
//
//   - the workflow runs on `pull_request` with no `paths`/`paths-ignore` filter (a path-filtered workflow such as
//     `hub-images.yml` or `e2e.yml` does not run for every pull request, so a required check from it would deadlock
//     unrelated changes; the image build and scan jobs are therefore deliberately NOT required);
//   - the job has no `strategy` (matrix legs publish one context per leg, e.g. `factory-pytest (python 3.14)`; the
//     aggregate `factory-pytest` gate job is stable and is kept), no `uses:` (reusable workflow contexts are
//     prefixed by the caller job) and no `if:` other than `always()`/`!cancelled()` (a skipped job reports as passing
//     and silently weakens the gate);
//   - its name is not templated (`${{ ... }}`).
//
// The operator can always override the whole set with explicit check names, and checks already required by the
// existing protection are kept, so applying never drops a gate the operator added.

type workflowFile struct {
	On   yaml.Node          `yaml:"on"`
	Jobs map[string]jobSpec `yaml:"jobs"`
}

type jobSpec struct {
	Name     string         `yaml:"name"`
	If       string         `yaml:"if"`
	Uses     string         `yaml:"uses"`
	Strategy map[string]any `yaml:"strategy"`
}

// stableChecksFromWorkflow returns the stable check contexts of one workflow file for pull requests into branch.
func stableChecksFromWorkflow(raw []byte, branch string) ([]string, error) {
	var wf workflowFile
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		return nil, err
	}
	if !runsOnEveryPullRequest(&wf.On, branch) {
		return nil, nil
	}
	var out []string
	for id, j := range wf.Jobs {
		if j.Strategy != nil || j.Uses != "" || !unconditional(j.If) {
			continue
		}
		name := id
		if strings.TrimSpace(j.Name) != "" {
			name = strings.TrimSpace(j.Name)
		}
		if strings.Contains(name, "${{") {
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

func unconditional(cond string) bool {
	c := strings.TrimSpace(cond)
	c = strings.TrimSuffix(strings.TrimPrefix(c, "${{"), "}}")
	c = strings.TrimSpace(c)
	return c == "" || c == "always()" || c == "!cancelled()"
}

// runsOnEveryPullRequest reports whether the workflow's `on` triggers on every pull request targeting branch.
func runsOnEveryPullRequest(on *yaml.Node, branch string) bool {
	switch on.Kind {
	case yaml.ScalarNode:
		return on.Value == "pull_request"
	case yaml.SequenceNode:
		for _, n := range on.Content {
			if n.Kind == yaml.ScalarNode && n.Value == "pull_request" {
				return true
			}
		}
		return false
	case yaml.MappingNode:
		for i := 0; i+1 < len(on.Content); i += 2 {
			if on.Content[i].Value != "pull_request" {
				continue
			}
			cfg := on.Content[i+1]
			if cfg.Kind != yaml.MappingNode {
				return true
			}
			for j := 0; j+1 < len(cfg.Content); j += 2 {
				switch cfg.Content[j].Value {
				case "paths", "paths-ignore", "branches-ignore":
					return false
				case "branches":
					if !listMatches(cfg.Content[j+1], branch) {
						return false
					}
				}
			}
			return true
		}
	}
	return false
}

func listMatches(n *yaml.Node, branch string) bool {
	var pats []string
	switch n.Kind {
	case yaml.ScalarNode:
		pats = []string{n.Value}
	case yaml.SequenceNode:
		for _, c := range n.Content {
			pats = append(pats, c.Value)
		}
	}
	for _, p := range pats {
		if p == "**" || p == branch {
			return true
		}
		if ok, _ := path.Match(p, branch); ok {
			return true
		}
	}
	return false
}

// discoverStableChecks lists the default branch's workflow files and returns the union of their stable contexts.
func (r *run) discoverStableChecks(ctx context.Context) ([]string, error) {
	var entries []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	res, err := r.c.getJSON(ctx, r.admin, r.repo.path("/contents/.github/workflows?ref="+branchPath(r.branch)), &entries)
	if err != nil {
		return nil, err
	}
	if res.Status == http.StatusNotFound {
		return nil, nil
	}
	if !res.ok() {
		return nil, res.errorf("list .github/workflows")
	}
	set := map[string]bool{}
	for _, e := range entries {
		if e.Type != "file" || !(strings.HasSuffix(e.Name, ".yml") || strings.HasSuffix(e.Name, ".yaml")) {
			continue
		}
		raw, err := r.c.do(ctx, r.admin, http.MethodGet,
			r.repo.path("/contents/.github/workflows/"+refPath(e.Name)+"?ref="+branchPath(r.branch)), nil, "application/vnd.github.raw+json")
		if err != nil {
			return nil, err
		}
		if !raw.ok() {
			return nil, raw.errorf("read workflow " + e.Name)
		}
		names, err := stableChecksFromWorkflow(raw.Body, r.branch)
		if err != nil {
			return nil, fmt.Errorf("parse workflow %s: %w", e.Name, err)
		}
		for _, n := range names {
			set[n] = true
		}
	}
	return sortedKeys(set), nil
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
