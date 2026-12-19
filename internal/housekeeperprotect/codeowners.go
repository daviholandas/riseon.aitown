package housekeeperprotect

import (
	"regexp"
	"strings"
)

// ProtectedPaths are concrete representative files under every path ADR-0013 section 1 reserves for operator review
// (the rules of .github/CODEOWNERS): the housekeeper itself, the sandbox broker, the credential gateway and egress
// policy, the Hub stack and image supply chain, CI and CODEOWNERS itself, and the Spoke policy paths. Verification
// requires each of them to be covered by a CODEOWNERS rule whose owner resolves.
var ProtectedPaths = []string{
	"factory/housekeeper/api/server.py",
	"factory/plugin/housekeeper_client.py",
	"hub/images/housekeeper/Dockerfile",
	"hub/images/housekeeper-hub/Dockerfile",
	"hub/housekeeper/egress-allowlist.yaml",
	"cmd/housekeeper-scheduler/main.go",
	"internal/housekeeper/scheduler.go",
	"cmd/sandbox-broker/main.go",
	"hub/images/sandbox-broker/Dockerfile",
	"internal/sandboxbroker/policy.go",
	"hub/credential-gateway/routes.yaml",
	"internal/credgateway/gateway.go",
	"hub/sandbox/egress-allowlist.yaml",
	"hub/hermes/egress-allowlist.yaml",
	"internal/egressproxy/policy.go",
	"hub/compose.yaml",
	"ansible/site.yml",
	"security/images.lock.yaml",
	"secrets/examples/hub-core.example.yaml",
	"Makefile",
	".github/workflows/cli.yml",
	".github/CODEOWNERS",
	"spoke/policies/network/default-deny.yaml",
	"spoke/admission/policy.yaml",
	"spoke/clusters/main/root-application.yaml",
}

// codeownersLocations are the places GitHub looks for the file, in order.
var codeownersLocations = []string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}

type codeownersRule struct {
	Line    int
	Pattern string
	Owners  []string
	re      *regexp.Regexp
}

// parseCodeowners parses GitHub CODEOWNERS syntax: `pattern owner...`, `#` comments, blank lines ignored. A rule with
// no owner is kept (it un-owns the paths, which GitHub treats as "no code owner" for them).
func parseCodeowners(text string) []codeownersRule {
	var rules []codeownersRule
	for i, line := range strings.Split(text, "\n") {
		if j := indexComment(line); j >= 0 {
			line = line[:j]
		}
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		rules = append(rules, codeownersRule{Line: i + 1, Pattern: f[0], Owners: f[1:], re: patternRegexp(f[0])})
	}
	return rules
}

func indexComment(line string) int {
	for i := range len(line) {
		if line[i] == '#' && (i == 0 || line[i-1] != '\\') {
			return i
		}
	}
	return -1
}

// ownersOf returns the rule that owns path: the last matching rule wins.
func ownersOf(rules []codeownersRule, path string) (codeownersRule, bool) {
	for i := len(rules) - 1; i >= 0; i-- {
		if rules[i].re != nil && rules[i].re.MatchString(path) {
			return rules[i], true
		}
	}
	return codeownersRule{}, false
}

// patternRegexp translates a CODEOWNERS pattern (gitignore-like) into an anchored regexp over slash-separated paths.
// `*` stays within a segment, `**` crosses segments, a leading or inner slash anchors the pattern to the root, and a
// trailing slash (or a name without glob characters) also owns everything below that directory.
func patternRegexp(p string) *regexp.Regexp {
	anchored := strings.HasPrefix(p, "/") || strings.Contains(strings.TrimSuffix(p, "/"), "/")
	p = strings.TrimPrefix(p, "/")
	dir := strings.HasSuffix(p, "/")
	p = strings.TrimSuffix(p, "/")
	last := p
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		last = p[i+1:]
	}
	subtree := dir || !strings.ContainsAny(last, "*?")

	var b strings.Builder
	b.WriteString("^")
	if !anchored {
		b.WriteString("(?:.*/)?")
	}
	for i := 0; i < len(p); i++ {
		switch c := p[i]; {
		case c == '*' && i+1 < len(p) && p[i+1] == '*':
			switch {
			case i+2 < len(p) && p[i+2] == '/':
				b.WriteString("(?:.*/)?")
				i += 2
			default:
				b.WriteString(".*")
				i++
			}
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	if subtree {
		b.WriteString("(?:/.*)?")
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil
	}
	return re
}

// ownerKind classifies a CODEOWNERS owner token.
type ownerKind int

const (
	ownerInvalid ownerKind = iota
	ownerUser
	ownerTeam
	ownerEmail
)

var (
	userOwnerRE = regexp.MustCompile(`^@[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
	teamOwnerRE = regexp.MustCompile(`^@([A-Za-z0-9](?:[A-Za-z0-9-]{0,38}))/([A-Za-z0-9._-]+)$`)
	emailRE     = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
)

func classifyOwner(o string) ownerKind {
	switch {
	case userOwnerRE.MatchString(o):
		return ownerUser
	case teamOwnerRE.MatchString(o):
		return ownerTeam
	case emailRE.MatchString(o):
		return ownerEmail
	}
	return ownerInvalid
}

// isPlaceholderOwner flags the template placeholder and anything that is obviously not a real account.
func isPlaceholderOwner(o string) bool {
	l := strings.ToLower(o)
	return strings.Contains(l, "example") || strings.Contains(l, "replace-") || strings.Contains(l, "changeme")
}
