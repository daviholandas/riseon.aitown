package setup

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Check files for all build tags and platforms, including tests. ADR-0012
// permits exactly one CLI entry point into the terminal-only view.
func TestGuidedSetupImportBoundary(t *testing.T) {
	const tui = "internal/setup/tui"
	const view = "github.com/daviholandas/riseon.aitown/" + tui
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "vendor" || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			t.Errorf("%s is a symlink inside the Go source tree (ADR-0012)", path)
			return nil
		}
		if !d.Type().IsRegular() || filepath.Ext(path) != ".go" {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		for _, spec := range file.Imports {
			pkg, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			switch {
			case strings.HasPrefix(pkg, "github.com/charmbracelet/"), strings.HasPrefix(pkg, "charm.land/"):
				if filepath.ToSlash(filepath.Dir(rel)) != tui {
					t.Errorf("%s imports %s outside %s (ADR-0012)", rel, pkg, tui)
				}
			case pkg == view || strings.HasPrefix(pkg, view+"/"):
				if rel != "cmd/aitown/configure_tui.go" {
					t.Errorf("%s imports %s outside the guided setup entry point (ADR-0012)", rel, pkg)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
