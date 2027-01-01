package dispatch

import (
	"sync"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

const testPassphrase = "test dashboard passphrase"

var testHashes sync.Map

// testHash gives the bcrypt hash of a password at the lowest cost the dashboard accepts.
// Each password is hashed once for the whole package: under the race detector one hash takes
// about a second, and nearly every test needs one.
func testHash(t *testing.T, password string) string {
	t.Helper()
	once, _ := testHashes.LoadOrStore(password, sync.OnceValues(func() ([]byte, error) {
		return bcrypt.GenerateFromPassword([]byte(password), 10)
	}))
	hash, err := once.(func() ([]byte, error))()
	if err != nil {
		t.Fatal(err)
	}
	return string(hash)
}
