// Package githubintegration is the workstation-only GitHub App onboarding helper behind
// `aitown configure integrations github`. It reads and validates a GitHub App private key, signs a short-lived App
// JWT, and performs read-only metadata discovery (GET /app and GET /app/installations) against the fixed
// https://api.github.com endpoint. It never mints installation tokens, never calls a write endpoint, never reads
// repository content and never logs, prints or returns credential material in an error.
package githubintegration

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"
)

const (
	// MaxPrivateKeyBytes bounds every private key input (file or stdin).
	MaxPrivateKeyBytes = 64 << 10
	minKeyBits         = 2048
	maxKeyBits         = 16384
)

var numericIDRE = regexp.MustCompile(`^[1-9][0-9]{0,17}$`)

// ErrInvalidPrivateKey is the only error ParsePrivateKey returns: it never echoes input or parser detail.
var ErrInvalidPrivateKey = errors.New("invalid GitHub App private key: supply exactly one unencrypted RSA private key (PKCS#1 or PKCS#8, 2048 to 16384 bits) as PEM, at most 64 KiB")

// ValidNumericID reports whether s is a plausible numeric GitHub App or installation id.
func ValidNumericID(s string) bool { return numericIDRE.MatchString(s) }

// PrivateKey is a validated GitHub App RSA key. Its formatting verbs never reveal key material.
type PrivateKey struct {
	key       *rsa.PrivateKey
	canonical []byte
}

func (*PrivateKey) String() string   { return "[redacted GitHub App private key]" }
func (*PrivateKey) GoString() string { return "[redacted GitHub App private key]" }

// CanonicalPEM returns the key re-encoded as exactly one PEM block (no headers, no surrounding text).
func (k *PrivateKey) CanonicalPEM() []byte { return append([]byte(nil), k.canonical...) }

// ParsePrivateKey validates one unencrypted RSA private key (PKCS#1 or PKCS#8) in PEM form.
func ParsePrivateKey(raw []byte) (*PrivateKey, error) {
	if len(raw) == 0 || len(raw) > MaxPrivateKeyBytes {
		return nil, ErrInvalidPrivateKey
	}
	block, rest := pem.Decode(bytes.TrimSpace(raw))
	if block == nil || len(block.Headers) != 0 || strings.TrimSpace(string(rest)) != "" {
		return nil, ErrInvalidPrivateKey
	}
	var key *rsa.PrivateKey
	switch block.Type {
	case "RSA PRIVATE KEY":
		parsed, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, ErrInvalidPrivateKey
		}
		key = parsed
	case "PRIVATE KEY":
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, ErrInvalidPrivateKey
		}
		rsaKey, ok := parsed.(*rsa.PrivateKey)
		if !ok {
			return nil, ErrInvalidPrivateKey
		}
		key = rsaKey
	default:
		return nil, ErrInvalidPrivateKey
	}
	if bits := key.N.BitLen(); bits < minKeyBits || bits > maxKeyBits || key.Validate() != nil {
		return nil, ErrInvalidPrivateKey
	}
	return &PrivateKey{key: key, canonical: pem.EncodeToMemory(&pem.Block{Type: block.Type, Bytes: block.Bytes})}, nil
}

// ReadBounded reads at most MaxPrivateKeyBytes from r and fails (without echoing input) when the source is larger.
func ReadBounded(r io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, MaxPrivateKeyBytes+1))
	if err != nil || len(raw) > MaxPrivateKeyBytes {
		return nil, errors.New("invalid GitHub App private key input: read failed or larger than 64 KiB")
	}
	return raw, nil
}

func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// AppJWT signs the RS256 JWT GitHub requires for App-level calls: issued 60 s in the past (clock drift), valid for
// 9 minutes (GitHub caps it at 10).
func (k *PrivateKey) AppJWT(appID string, now time.Time) (string, error) {
	if !ValidNumericID(appID) {
		return "", errors.New("GitHub App id must be numeric")
	}
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{"iat": now.Add(-60 * time.Second).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": appID})
	signingInput := b64url(header) + "." + b64url(claims)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, k.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", errors.New("could not sign the GitHub App JWT")
	}
	return signingInput + "." + b64url(sig), nil
}
