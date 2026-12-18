//go:build unix

package housekeeper

import "syscall"

func freeDiskMB(path string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize) / (1024 * 1024), nil
}
