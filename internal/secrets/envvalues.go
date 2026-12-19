package secrets

import "errors"

// EnvValues returns the key/values of a decrypted Secret manifest (data is base64-decoded, stringData wins) after the
// same key and newline checks the Hub env files get. Plaintext that is not a Secret manifest yields an error.
func EnvValues(plaintext string) (map[string]string, error) {
	vals, err := hubEnvMap(plaintext)
	if err != nil {
		return nil, err
	}
	if vals == nil {
		return nil, errors.New("not a Secret manifest with data/stringData")
	}
	return vals, nil
}
