package cloud

import (
	"encoding/hex"
	"errors"
	"strings"
)

// NormalizeSHA1 accepts an absent hash, but rejects malformed identities.
func NormalizeSHA1(value string) (string, error) {
	value = strings.ToUpper(strings.TrimSpace(value))
	if value == "" {
		return "", nil
	}
	if len(value) != 40 {
		return "", errors.New("SHA-1 must contain 40 hexadecimal characters")
	}
	if _, err := hex.DecodeString(value); err != nil {
		return "", errors.New("SHA-1 contains non-hexadecimal characters")
	}
	return value, nil
}
