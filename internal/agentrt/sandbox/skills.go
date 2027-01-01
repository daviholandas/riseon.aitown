package sandbox

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

// roleProfileDir is the profile directory of each role in factory/profiles. The housekeeper has no profile yet,
// so it has no skills.
var roleProfileDir = map[agentrt.Role]string{
	agentrt.Lead:     "architect-lead",
	agentrt.Engineer: "engineer",
	agentrt.Reviewer: "reviewer",
}

var skillNameRegexp = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// skillSet is the read_skill tool of one role: the skills under the profile of the role, and nothing else.
type skillSet struct {
	fsys  fs.FS
	dir   string
	names []string
}

func newSkillSet(fsys fs.FS, role agentrt.Role) *skillSet {
	s := &skillSet{fsys: fsys}
	if fsys == nil {
		return s
	}
	dir, ok := roleProfileDir[role]
	if !ok {
		return s
	}
	entries, err := fs.ReadDir(fsys, dir+"/skills")
	if err != nil {
		return s
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || !skillNameRegexp.MatchString(name) {
			continue
		}
		if _, err := fs.Stat(fsys, dir+"/skills/"+name+"/SKILL.md"); err != nil {
			continue
		}
		s.names = append(s.names, name)
	}
	sort.Strings(s.names)
	s.dir = dir
	return s
}

func (s *skillSet) description() string {
	if len(s.names) == 0 {
		return "Read the document of one skill of this role. This role has no skills."
	}
	return "Read the document of one skill of this role. Skills: " + strings.Join(s.names, ", ") + "."
}

func (s *skillSet) has(name string) bool {
	for _, candidate := range s.names {
		if candidate == name {
			return true
		}
	}
	return false
}

func (s *skillSet) listNote() string {
	if len(s.names) == 0 {
		return " (this role has no skills)"
	}
	return " (this role's skills: " + strings.Join(s.names, ", ") + ")"
}

func (t *toolset) skillTool() agentrt.Tool {
	return agentrt.Tool{
		Name:        "read_skill",
		Description: t.skills.description(),
		InputSchema: toolSchema(map[string]any{
			"name": stringProp("name of one skill of this role"),
		}, "name"),
	}
}

func (t *toolset) readSkill(raw json.RawMessage) agentrt.ToolResult {
	var args struct {
		Name string `json:"name"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return errResult(err.Error())
	}
	if !skillNameRegexp.MatchString(args.Name) || !t.skills.has(args.Name) {
		return errResult(fmt.Sprintf("unknown skill %q%s", args.Name, t.skills.listNote()))
	}
	data, err := fs.ReadFile(t.skills.fsys, t.skills.dir+"/skills/"+args.Name+"/SKILL.md")
	if err != nil {
		return errResult(fmt.Sprintf("cannot read skill %q: %v", args.Name, err))
	}
	return okResult(string(data))
}
