package operatorauth

import (
	"bytes"
	"strings"
	"testing"
)

// TestValidatePasswordBounds pins the length rule: 10 to 256 runes, spaces
// included, an all-blank value refused.
func TestValidatePasswordBounds(t *testing.T) {
	cases := []struct {
		name     string
		password string
		wantErr  bool
	}{
		{"exact minimum", "1234567890", false},
		{"exact maximum", strings.Repeat("a", 256), false},
		{"too short", "123456789", true},
		{"too long", strings.Repeat("a", 257), true},
		{"blank", strings.Repeat(" ", 20), true},
		{"empty", "", true},
		{"tabs only", strings.Repeat("\t", 12), true},
		{"spaces are kept", "  spaced  p", false},
		{"runes not bytes", strings.Repeat("口", 10), false},
		{"runes, too short", strings.Repeat("口", 9), true},
	}
	for _, tc := range cases {
		err := ValidatePassword(tc.password)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err = %v, wantErr = %v", tc.name, err, tc.wantErr)
		}
	}
}

// TestHashIsSaltedSlowAndVerifiable: a fresh salt each time, the stored hash
// is not the password, and verification accepts only the exact password.
func TestHashIsSaltedSlowAndVerifiable(t *testing.T) {
	const password = "correct horse battery"
	saltA, hashA, err := Hash(password, 1000)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	saltB, hashB, err := Hash(password, 1000)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if len(saltA) != SaltBytes || len(hashA) != HashBytes {
		t.Fatalf("salt/hash sizes = %d/%d, want %d/%d", len(saltA), len(hashA), SaltBytes, HashBytes)
	}
	if bytes.Equal(saltA, saltB) {
		t.Error("two derivations share a salt")
	}
	if bytes.Equal(hashA, hashB) {
		t.Error("two derivations of one password share a hash")
	}
	if bytes.Contains(hashA, []byte(password)) {
		t.Error("the stored hash contains the password")
	}

	if !Verify(password, 1000, saltA, hashA) {
		t.Error("the correct password did not verify")
	}
	if Verify("correct horse batterY", 1000, saltA, hashA) {
		t.Error("a different password verified")
	}
	if Verify(password, 999, saltA, hashA) {
		t.Error("a wrong iteration count verified")
	}
	if Verify(password, 0, nil, nil) {
		t.Error("a malformed record verified")
	}
	if Verify(password, 1000, saltA, hashA[:31]) {
		t.Error("a truncated hash verified")
	}
}

// TestDefaultCostsAndRejectsWeakParameters pins the parameters the table CHECK
// also enforces: the production default is 600 000, and below the floor is
// refused rather than silently accepted.
func TestDefaultCostsAndRejectsWeakParameters(t *testing.T) {
	if DefaultIterations != 600_000 {
		t.Errorf("DefaultIterations = %d, want 600000", DefaultIterations)
	}
	if _, _, err := Hash("long enough password", MinIterations-1); err == nil {
		t.Error("Hash accepted fewer iterations than the floor")
	}
	// A negative iteration count means "use the production default", which is
	// far too slow for a unit test, so only the error paths are exercised here.
	if Verify("long enough password", MinIterations-1, make([]byte, SaltBytes), make([]byte, HashBytes)) {
		t.Error("Verify accepted fewer iterations than the floor")
	}
}
