package agentrt

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/daviholandas/riseon.aitown/factory/schemas"
)

func instructions(root string, role Role) (string, error) {
	profile := map[Role]string{Lead: "architect-lead", Engineer: "engineer", Reviewer: "reviewer", Housekeeper: "housekeeper"}[role]
	if profile == "" {
		return "", fmt.Errorf("role profile unavailable: %s", role)
	}
	soul, err := os.ReadFile(filepath.Join(root, profile, "SOUL.md"))
	if err != nil {
		return "", err
	}
	if len(soul) > 128<<10 {
		return "", fmt.Errorf("role instructions too large")
	}
	schema, err := schemas.FS.ReadFile(profile + ".schema.json")
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, profile, "skills")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.Write(soul)
	b.WriteString("\n\nSkills available with read_skill:\n")
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		content, e := os.ReadFile(filepath.Join(dir, entry.Name(), "SKILL.md"))
		if e != nil || len(content) > 128<<10 {
			return "", fmt.Errorf("invalid skill %s", entry.Name())
		}
		desc := ""
		for _, line := range strings.Split(string(content), "\n") {
			if strings.HasPrefix(line, "description:") {
				desc = strings.TrimSpace(strings.TrimPrefix(line, "description:"))
				break
			}
		}
		if desc == "" {
			return "", fmt.Errorf("missing description for skill %s", entry.Name())
		}
		fmt.Fprintf(&b, "- %s: %s\n", entry.Name(), desc)
	}
	b.WriteString("\nReturn a JSON object matching this schema:\n")
	b.Write(schema)
	return b.String(), nil
}
