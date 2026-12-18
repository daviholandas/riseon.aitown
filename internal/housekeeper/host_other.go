//go:build !unix

package housekeeper

import "errors"

func freeDiskMB(string) (int64, error) {
	return 0, errors.New("disk headroom is only measurable on unix hosts")
}
