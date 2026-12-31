package fsx

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveTreeReadOnlyAndZeroModeDirs(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("must run as non-root to verify chmod semantics")
	}
	base := t.TempDir()
	tree := filepath.Join(base, "cache")
	roDir := filepath.Join(tree, "pkg", "mod")
	zeroDir := filepath.Join(tree, "hidden", "sub")
	outsideDir := filepath.Join(base, "outside")
	outsideFile := filepath.Join(outsideDir, "secret.txt")

	for _, d := range []string{roDir, zeroDir, outsideDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(roDir, "file.go"), []byte("package x\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(zeroDir, "blob"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outsideFile, []byte("keep me"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outsideDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(outsideDir, 0o755) })

	// Symlink pointing to a read-only directory outside the tree.
	if err := os.Symlink(outsideDir, filepath.Join(tree, "escape")); err != nil {
		t.Fatal(err)
	}
	// Make directories read-only / inaccessible (Go module cache uses 0555; sandbox can chmod 0000).
	if err := os.Chmod(roDir, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(roDir), 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(zeroDir, 0o000); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(zeroDir), 0o000); err != nil {
		t.Fatal(err)
	}

	if err := RemoveTree(tree); err != nil {
		t.Fatalf("RemoveTree failed: %v", err)
	}
	if _, err := os.Lstat(tree); !os.IsNotExist(err) {
		t.Fatalf("tree should be removed, got %v", err)
	}

	// Outside target must stay untouched in both content and mode.
	data, err := os.ReadFile(outsideFile)
	if err != nil || string(data) != "keep me" {
		t.Fatalf("outside file altered: %q (err=%v)", data, err)
	}
	if fi, err := os.Lstat(outsideDir); err != nil || fi.Mode().Perm() != 0o555 {
		t.Fatalf("outside dir mode altered: %v (err=%v)", fi, err)
	}
	if fi, err := os.Lstat(outsideFile); err != nil || fi.Mode().Perm() != 0o444 {
		t.Fatalf("outside file mode altered: %v (err=%v)", fi, err)
	}
}

func TestRemoveTreeSymlinkRootLeavesTargetUntouched(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(target, 0o755) })
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := RemoveTree(link); err != nil {
		t.Fatalf("RemoveTree(symlink): %v", err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("symlink should be removed: %v", err)
	}
	if fi, err := os.Lstat(target); err != nil || fi.Mode().Perm() != 0o555 {
		t.Fatalf("target dir altered: %v (err=%v)", fi, err)
	}
}

func TestRemoveTreeMissingAndUnsafePaths(t *testing.T) {
	if err := RemoveTree(filepath.Join(t.TempDir(), "does-not-exist")); err != nil {
		t.Fatalf("missing path should succeed: %v", err)
	}
	for _, bad := range []string{"", ".", "/"} {
		if err := RemoveTree(bad); err == nil {
			t.Fatalf("expected error for unsafe path %q", bad)
		}
	}
}
