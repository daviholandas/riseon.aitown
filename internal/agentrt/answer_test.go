package agentrt

import "testing"

func TestExtractObjectFromRealAnswers(t *testing.T) {
	for name, c := range map[string]struct{ text, want string }{
		"only the object":     {`{"a":1}`, `{"a":1}`},
		"stray quote before":  {"The screen has 5\" of space.\n\n{\"a\":1}", `{"a":1}`},
		"example, then final": {"Input was {\"x\":0}.\n```json\n{\"a\": {\"b\": \"}\"}}\n```\nDone.", `{"a": {"b": "}"}}`},
		"braces in the text":  {"Use {name} here.\n{\"a\":1}", `{"a":1}`},
		"cut object":          {`{"a":1`, ``},
		"no object":           {`done`, ``},
	} {
		if got := extractObject(c.text); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}
