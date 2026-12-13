// Package artifact describes canonical relative file keys and content digests.
package artifact

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strings"
)

type Inventory map[string]string

// CheckContentPath protects publication inputs only. Existing destination
// keys must remain observable for inventory and recovery.
func CheckContentPath(key string) error {
	for _, part := range strings.Split(key, "/") {
		if strings.EqualFold(part, ".jaws") {
			return fmt.Errorf("cannot publish reserved .jaws content at %q", key)
		}
	}
	return nil
}

func ValidateKey(key string) error {
	if !fs.ValidPath(key) || key == "." || strings.ContainsRune(key, '\\') || strings.ContainsFunc(key, func(r rune) bool { return r < 32 || r == 127 }) {
		return fmt.Errorf("expected a canonical relative file key, got %q", key)
	}
	return nil
}

func (i Inventory) Validate() error {
	if i == nil {
		return fmt.Errorf("expected an inventory of file digests")
	}
	for key, sum := range i {
		if err := ValidateKey(key); err != nil {
			return err
		}
		if _, err := hex.DecodeString(sum); err != nil || len(sum) != 64 || strings.ToLower(sum) != sum {
			return fmt.Errorf("invalid SHA-256 digest at %q", key)
		}
	}
	return nil
}

func Hash(reader io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, reader); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func Keys(a, b Inventory) []string {
	all := maps.Clone(a)
	maps.Copy(all, b)
	return slices.Sorted(maps.Keys(all))
}
