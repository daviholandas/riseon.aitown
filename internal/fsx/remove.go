// Package fsx holds small, symlink-safe filesystem helpers shared by the dispatcher and sandbox broker.
package fsx

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// RemoveTree removes root and everything under it, including read-only (0555)
// and mode-0000 directories owned by the current user. It walks with lstat
// semantics, never follows or chmods through a symlink, and never leaves root.
// A missing root is treated as already removed.
func RemoveTree(root string) error {
	clean := filepath.Clean(root)
	if clean == "" || clean == "." || clean == string(filepath.Separator) {
		return fmt.Errorf("refusing to remove unsafe path %q", root)
	}
	info, err := os.Lstat(clean)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !info.IsDir() {
		if err := os.Remove(clean); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	walkErr := makeOwnerWritable(clean, clean)
	removeErr := os.RemoveAll(clean)
	return errors.Join(walkErr, removeErr)
}

func makeOwnerWritable(root, dir string) error {
	clean := filepath.Clean(dir)
	if clean != root && !strings.HasPrefix(clean, root+string(filepath.Separator)) {
		return fmt.Errorf("refusing to leave root %q at %q", root, clean)
	}
	info, err := os.Lstat(clean)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return nil
	}
	var errs []error
	if perm := info.Mode().Perm(); perm&0o700 != 0o700 {
		if err := os.Chmod(clean, perm|0o700); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	entries, err := os.ReadDir(clean)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if entry.Type()&fs.ModeSymlink != 0 || !entry.IsDir() {
			continue
		}
		if err := makeOwnerWritable(root, filepath.Join(clean, entry.Name())); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
