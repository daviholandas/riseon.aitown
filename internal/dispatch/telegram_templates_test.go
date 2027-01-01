package dispatch

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestTelegramTemplatesMatchGitHubForms(t *testing.T) {
	files := map[string]string{"funcionalidade": "feature", "erro": "bug", "melhoria": "improvement", "debito": "tech-debt", "seguranca": "security"}
	for key, name := range files {
		t.Run(key, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "ISSUE_TEMPLATE", name+".yml"))
			if err != nil {
				t.Fatal(err)
			}
			var form struct {
				Body []struct {
					ID          string `yaml:"id"`
					Validations struct {
						Required bool `yaml:"required"`
					} `yaml:"validations"`
				} `yaml:"body"`
			}
			if err := yaml.Unmarshal(raw, &form); err != nil {
				t.Fatal(err)
			}
			expected := map[string]bool{}
			for _, f := range form.Body {
				if f.ID != "sensitive" {
					expected[f.ID] = f.Validations.Required
				}
			}
			actual := map[string]bool{}
			for _, f := range telegramTemplates[key].fields {
				actual[f.id] = f.required
			}
			if len(expected) != len(actual) {
				t.Fatalf("GitHub fields %v, Telegram fields %v", expected, actual)
			}
			for id, required := range expected {
				if got, ok := actual[id]; !ok || got != required {
					t.Fatalf("field %s: GitHub required=%t, Telegram found=%t required=%t", id, required, ok, got)
				}
			}
		})
	}
}
