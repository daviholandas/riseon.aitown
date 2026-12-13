package setup

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

func ageRecipient(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open age key file: %w", err)
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := s.Text()
		if strings.HasPrefix(line, "# public key:") {
			r := strings.TrimSpace(strings.TrimPrefix(line, "# public key:"))
			if strings.HasPrefix(r, "age1") && len(r) > 10 {
				return r, nil
			}
			return "", fmt.Errorf("age public key comment is invalid")
		}
	}
	if err := s.Err(); err != nil {
		return "", fmt.Errorf("read age public key comment: %w", err)
	}
	return "", fmt.Errorf("age public key comment not found")
}
