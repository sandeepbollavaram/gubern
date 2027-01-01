package secrets

import (
	"strings"
	"testing"
)

func TestValidateKeys_AllValid(t *testing.T) {
	if err := ValidateKeys([]string{"DB_PASSWORD", "JWT_SECRET", "KEY123"}); err != nil {
		t.Errorf("expected valid, got %v", err)
	}
}

func TestValidateKeys_ListsInvalid(t *testing.T) {
	err := ValidateKeys([]string{"GOOD", "bad-key", "also bad", "OK_2"})
	if err == nil {
		t.Fatal("expected error for invalid names")
	}
	if !strings.Contains(err.Error(), "bad-key") || !strings.Contains(err.Error(), "also bad") {
		t.Errorf("error should list all invalid names: %v", err)
	}
}
