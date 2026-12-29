// Own images are accepted only when signed with one of the keys this node holds. No transparency log or certificate
// authority is consulted.
package main

import (
	"fmt"
	"os"
	"strings"
)

// verify passes third-party images through. For an own image, a missing or wrong signature is a refusal; anything that
// may be the registry, the network or a key file of this node is an ordinary error, which is retried.
func (c Config) verify(image string) error {
	own, keys := false, []string{}
	for _, s := range c.Signed {
		if strings.HasPrefix(image, s.Prefix) {
			own, keys = true, append(keys, s.Keys...)
		}
	}
	if !own {
		return nil
	}
	if len(keys) == 0 {
		return refusal("no signing key is configured for " + image)
	}
	var failure error
	bad := 0
	for _, key := range keys {
		_, err := run("", nil, c.registryEnv(), "cosign", "verify", "--key", key, "--rekor-threshold=0", image)
		if err == nil {
			return nil
		}
		if badSignature(err) {
			bad++
		} else {
			failure = err
		}
	}
	if bad == len(keys) {
		return refusal("no configured key signed " + image)
	}
	return fmt.Errorf("signature of %s not verified: %w", image, failure)
}

// badSignature recognises what cosign 3 prints for an unsigned image and for a signature of another key.
func badSignature(err error) bool {
	return strings.Contains(err.Error(), "no signatures found") || strings.Contains(err.Error(), "failed to verify signature")
}

// keyMaterial is part of what a rejection holds for: replacing a key file re-evaluates refused content.
func (c Config) keyMaterial() (keys []string) {
	for _, s := range c.Signed {
		for _, path := range s.Keys {
			raw, _ := os.ReadFile(path)
			keys = append(keys, string(raw))
		}
	}
	return keys
}
