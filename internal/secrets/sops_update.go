package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// updateEncryptedStringData replaces the stringData map of an existing SOPS profile without writing plaintext to disk.
// The file is only swapped in when every field came back encrypted and nobody else changed it meanwhile.
func updateEncryptedStringData(ctx context.Context, run CommandRunner, path string, fields map[string]string, removeDataKeys ...string) error {
	name := filepath.Base(path)
	if run == nil {
		run = defaultRunner
	}
	ciphertext, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var original struct {
		Data map[string]string `yaml:"data"`
	}
	if yaml.Unmarshal(ciphertext, &original) != nil {
		return fmt.Errorf("cannot parse encrypted profile %s", name)
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".update-*.sops.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(ciphertext)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	_, _, err = run(ctx, "sops", []string{"set", "--value-stdin", file.Name(), `["stringData"]`}, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("could not update encrypted profile %s", name)
	}
	for _, key := range removeDataKeys {
		if _, present := original.Data[key]; !present {
			continue
		}
		quotedKey, _ := json.Marshal(key)
		selector := `["data"][` + string(quotedKey) + `]`
		if _, _, err := run(ctx, "sops", []string{"unset", file.Name(), selector}, nil); err != nil {
			return fmt.Errorf("could not remove obsolete data field from encrypted profile %s", name)
		}
	}
	encrypted, err := os.ReadFile(file.Name())
	if err != nil {
		return err
	}
	var verified struct {
		StringData map[string]string `yaml:"stringData"`
		Data       map[string]string `yaml:"data"`
	}
	if yaml.Unmarshal(encrypted, &verified) != nil || len(verified.StringData) != len(fields) {
		return fmt.Errorf("SOPS did not write the expected fields to %s", name)
	}
	for key := range fields {
		if !strings.HasPrefix(verified.StringData[key], "ENC[AES256_GCM,") {
			return fmt.Errorf("SOPS returned an unencrypted field for %s", name)
		}
	}
	for _, key := range removeDataKeys {
		if _, present := verified.Data[key]; present {
			return fmt.Errorf("obsolete data field remains in encrypted profile %s", name)
		}
	}
	onDisk, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(onDisk, ciphertext) {
		return fmt.Errorf("%s changed during the update; retry with the current profile", name)
	}
	return os.Rename(file.Name(), path)
}
