package dispatch

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

// itemRef names a task in the data of a button, which never carries a repository name: the first ten hexadecimal
// digits of SHA-256 of "<repo in lower case>#<number>" (docs/v2/telegram-ui.md).
func itemRef(repo string, number int) string {
	sum := sha256.Sum256([]byte(strings.ToLower(repo) + "#" + strconv.Itoa(number)))
	return hex.EncodeToString(sum[:5])
}
