//go:build !windows

package setup

import (
	"errors"
	"os"
	"syscall"
)

func deploymentLock(path string) (func(), error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, errors.New("another deployment owns the workstation lock")
	}
	return func() { file.Close() }, nil
}
