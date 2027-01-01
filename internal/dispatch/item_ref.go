package dispatch

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

// itemRef names a task in a button: callback data never carries a repository name.
func itemRef(repo string, number int) string {
	sum := sha256.Sum256([]byte(strings.ToLower(repo) + "#" + strconv.Itoa(number)))
	return hex.EncodeToString(sum[:])[:10]
}
