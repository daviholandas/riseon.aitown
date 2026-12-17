//go:build !windows

package githubintegration

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// ReadPrivateKeyFile reads a GitHub App private key from a local file. The file must be a regular file (never a
// symlink or special file) owned by the current user, unreadable by group and others, and at most 64 KiB. The
// returned error never contains file content.
func ReadPrivateKeyFile(path string) ([]byte, error) {
	if path == "" {
		return nil, errors.New("private key file path is empty")
	}
	if info, err := os.Lstat(path); err != nil {
		return nil, fmt.Errorf("cannot access the private key file: %w", unwrapPathError(err))
	} else if info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("private key file must not be a symbolic link; pass the real file or use --private-key-stdin")
	}
	// O_NOFOLLOW closes the Lstat/Open race; O_NONBLOCK stops a swapped-in FIFO from hanging the open.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("cannot open the private key file: %w", unwrapPathError(err))
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, errors.New("cannot inspect the private key file")
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("private key file must be a regular file")
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() {
		return nil, errors.New("private key file must be owned by the current user")
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("private key file permissions are too open: run chmod 600 on it (no group or other access)")
	}
	if info.Size() > MaxPrivateKeyBytes {
		return nil, errors.New("private key file is larger than 64 KiB")
	}
	return ReadBounded(f)
}

func unwrapPathError(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}
