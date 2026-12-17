//go:build windows

package githubintegration

import "errors"

// ReadPrivateKeyFile fails closed on Windows: POSIX ownership and permission bits cannot be verified, so the key must
// be piped through --private-key-stdin instead.
func ReadPrivateKeyFile(string) ([]byte, error) {
	return nil, errors.New("private key files cannot be permission-checked on Windows; use --private-key-stdin")
}
