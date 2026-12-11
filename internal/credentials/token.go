package credentials

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// FileName is the workstation credentials file, next to config.yaml.
const FileName = "credentials.env"

// FilePath returns the credentials file that belongs to the config file at configPath.
func FilePath(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), FileName)
}

// ValidateToken rejects values that would corrupt the dotenv file (a newline starts a new entry, quotes are
// stripped when the file is read) or that are almost certainly a paste error (spaces inside).
func ValidateToken(token string) error {
	if token == "" {
		return errors.New("the token is empty")
	}
	if len(token) > 4096 {
		return errors.New("the token is longer than 4096 bytes")
	}
	for _, r := range token {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '"' || r == '\'' {
			return errors.New("the token contains whitespace, a control character or a quote: paste only the token")
		}
	}
	return nil
}

// Lookup returns the token called envName: the process environment wins, then the credentials file. source is
// "env", "file" or empty when the token is not set anywhere. The token itself is never logged by this package.
func Lookup(envName, file string) (token, source string) {
	envName = strings.TrimSpace(envName)
	if envName == "" {
		return "", ""
	}
	if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
		return v, "env"
	}
	if values, err := LoadEnvFile(file); err == nil {
		if v := strings.TrimSpace(values[envName]); v != "" {
			return v, "file"
		}
	}
	return "", ""
}

// Store writes token under key in the credentials file, keeping every other entry. The file is created 0600 in a
// 0700 directory and replaced atomically.
func Store(file, key, token string) error {
	key = strings.TrimSpace(key)
	if key == "" || strings.ContainsAny(key, "= \t\r\n") {
		return fmt.Errorf("invalid credential name %q", key)
	}
	if err := ValidateToken(token); err != nil {
		return err
	}
	values, err := LoadEnvFile(file)
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		values = map[string]string{}
	}
	values[key] = token
	return WriteEnvFile(file, values)
}
