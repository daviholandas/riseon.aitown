package agenthost

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const maxFiles = 128
const maxFileBytes = 16 << 20

func makeFiles(dir string, files map[string][]byte) error {
	if len(files) > maxFiles {
		return errors.New("too many files")
	}
	total := 0
	for name, data := range files {
		total += len(data)
		if total > maxFileBytes {
			return errors.New("files too large")
		}
		if name == "" || filepath.IsAbs(name) || strings.Contains(name, "\\") || filepath.Clean(name) != name {
			return errors.New("invalid path")
		}
		for _, part := range strings.Split(name, "/") {
			if part == ".." || part == "." || part == "" {
				return errors.New("invalid path")
			}
		}
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, err = f.Write(data)
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}
