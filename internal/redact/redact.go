// Package redact removes credentials from text that is stored or shown. The patterns mirror
// nodes/bright/images/hermes/run_trace.py using RE2.
package redact

import (
	"regexp"
	"slices"
	"strings"
)

// Marker replaces what was removed.
const Marker = "[REDACTED]"

var (
	pemRE        = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*(?:PRIVATE KEY|CERTIFICATE|RSA|EC|OPENSSH)-----[\s\S]*?(?:-----END [A-Z0-9 ]*(?:PRIVATE KEY|CERTIFICATE|RSA|EC|OPENSSH)-----|$)`)
	urlCredsRE   = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+:)[^@\s/]+(@)`)
	jsonKVRE     = regexp.MustCompile(`(?i)("(?:[A-Za-z0-9_-]*(?:api_?key|auth_?token|access_?token|refresh_?token|client_?secret|private_?key|secret|password|passwd|token|x-api-key|x-auth-token))"\s*:\s*)"(?:\\.|[^"\\])*"`)
	authHeaderRE = regexp.MustCompile(`(?i)((?:proxy-)?authorization["']?\s*[:=]\s*["']?(?:bearer|basic|token|digest)\s+)[^\s"',;}\]]+`)
	headerKeyRE  = regexp.MustCompile(`(?i)(x-(?:api-key|auth-token|access-token|anthropic-api-key)\s*[:=]\s*["']?)[^\s"',;}\]()]+`)
	bearerRE     = regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{16,}`)
	envKVRE      = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9])([A-Za-z0-9_-]*(?:_|-|\b)(?:key|token|secret|password|passwd)["']?\s*[:=]\s*)(?:"[^"\n]*"|'[^'\n]*'|[^\s"',;}\]()]+)`)
	jwtRE        = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`)
	knownTokenRE = regexp.MustCompile(`\b(?:sk-ant-[A-Za-z0-9_-]{12,}|sk-(?:proj-|svcacct-|admin-)?[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|AKIA[0-9A-Z]{16}|xox[baprs]-[A-Za-z0-9-]{10,}|ya29\.[A-Za-z0-9_.-]{20,}|1//0[A-Za-z0-9_-]{30,}|AIza[0-9A-Za-z_-]{30,}|hf_[A-Za-z0-9]{20,}|glpat-[A-Za-z0-9_-]{20,}|npm_[A-Za-z0-9]{20,}|\d{8,12}:AA[A-Za-z0-9_-]{25,})|bot\d{8,12}:AA[A-Za-z0-9_-]{25,}`)
)

// Credential reports text that has the shape of a credential itself. Secrets also removes what only has the name of
// one, which in source code is most often a variable.
func Credential(text string) bool {
	return slices.ContainsFunc([]*regexp.Regexp{pemRE, urlCredsRE, bearerRE, jwtRE, knownTokenRE},
		func(re *regexp.Regexp) bool { return re.MatchString(text) })
}

// Secrets returns text with every recognized credential replaced by Marker.
func Secrets(text string) string {
	if text == "" {
		return ""
	}
	out := pemRE.ReplaceAllString(text, Marker)
	out = urlCredsRE.ReplaceAllString(out, "${1}"+Marker+"${2}")
	out = jsonKVRE.ReplaceAllString(out, `${1}"`+Marker+`"`)
	out = authHeaderRE.ReplaceAllString(out, "${1}"+Marker)
	out = headerKeyRE.ReplaceAllString(out, "${1}"+Marker)
	out = bearerRE.ReplaceAllString(out, "${1}"+Marker)
	out = envKVRE.ReplaceAllStringFunc(out, func(m string) string {
		sub := envKVRE.FindStringSubmatch(m)
		if len(sub) < 3 {
			return m
		}
		val := strings.Trim(m[len(sub[1])+len(sub[2]):], `"'`)
		// The value matcher stops before the closing bracket; leave an
		// already-redacted marker intact on repeated sanitization.
		if val == Marker || val == strings.TrimSuffix(Marker, "]") {
			return m
		}
		return sub[1] + sub[2] + Marker
	})
	out = jwtRE.ReplaceAllString(out, Marker)
	out = knownTokenRE.ReplaceAllString(out, Marker)
	return out
}
