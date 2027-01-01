package secrets

import (
	"fmt"
	"strings"
)

// ValidateKeys checks that every name in keys is a legal secret name. It returns
// an error listing all invalid names, or nil if all are valid.
func ValidateKeys(keys []string) error {
	var invalid []string
	for _, k := range keys {
		if ValidateName(k) != nil {
			invalid = append(invalid, k)
		}
	}
	if len(invalid) > 0 {
		return fmt.Errorf("invalid secret key name(s): %s", strings.Join(invalid, ", "))
	}
	return nil
}
