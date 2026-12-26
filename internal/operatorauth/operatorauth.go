// Package operatorauth derives and verifies the optional administrator
// password of the control service.
//
// The password is never stored: what a row holds is a random salt and a
// PBKDF2-HMAC-SHA256 derivation of the password under that salt. Verification
// is a constant time comparison, so a wrong password takes as long as a right
// one and nothing about the stored hash leaks through timing.
//
// The package is shared by the HTTP entry (which sets and checks the password)
// and by the offline CLI path (which writes it while no service is running), so
// both sides always use the same parameters and the same validation rules.
package operatorauth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Parameters of the stored hash. They mirror the CHECK constraints of the
// operator_passwords table: a record that violates them cannot be inserted.
const (
	// Algorithm is the only accepted derivation, recorded per row so a future
	// change can be told apart from the records written before it.
	Algorithm = "pbkdf2-sha256"
	// DefaultIterations is the cost of a fresh derivation. It follows the
	// OWASP recommendation for PBKDF2-HMAC-SHA256.
	DefaultIterations = 600_000
	// MinIterations is the floor a stored row must keep (the table CHECK).
	MinIterations = 1000
	// SaltBytes is the entropy of the random salt.
	SaltBytes = 16
	// HashBytes is the length of the derived hash.
	HashBytes = 32
	// MinPasswordRunes and MaxPasswordRunes bound the accepted password length.
	MinPasswordRunes = 10
	MaxPasswordRunes = 256
)

// Password validation errors. They never carry the password itself.
var (
	ErrPasswordTooShort = errors.New("operatorauth: password is shorter than 10 characters")
	ErrPasswordTooLong  = errors.New("operatorauth: password is longer than 256 characters")
	ErrPasswordBlank    = errors.New("operatorauth: password is blank")
	ErrBadIterations    = errors.New("operatorauth: iteration count is out of range")
)

// ValidatePassword checks the length rules of a new password. The value is
// never trimmed for storage: leading and trailing spaces are part of it. Only
// a password that is nothing but whitespace is refused, because a blank field
// is almost certainly a typo rather than a choice.
func ValidatePassword(password string) error {
	if strings.TrimSpace(password) == "" {
		return ErrPasswordBlank
	}
	n := utf8.RuneCountInString(password)
	if n < MinPasswordRunes {
		return ErrPasswordTooShort
	}
	if n > MaxPasswordRunes {
		return ErrPasswordTooLong
	}
	return nil
}

// Hash derives the stored form of a password: a fresh random salt and the
// PBKDF2-HMAC-SHA256 output under it. iterations <= 0 selects
// DefaultIterations.
func Hash(password string, iterations int) (salt, hash []byte, err error) {
	if iterations <= 0 {
		iterations = DefaultIterations
	}
	if iterations < MinIterations {
		return nil, nil, ErrBadIterations
	}
	salt = make([]byte, SaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return nil, nil, fmt.Errorf("operatorauth: generate salt: %w", err)
	}
	derived, err := pbkdf2.Key(sha256.New, password, salt, iterations, HashBytes)
	if err != nil {
		return nil, nil, fmt.Errorf("operatorauth: derive password hash: %w", err)
	}
	return salt, derived, nil
}

// Verify reports whether password matches the stored salt and hash. The
// comparison is constant time, and a malformed record (wrong salt or hash
// length, too few iterations) never verifies.
func Verify(password string, iterations int, salt, hash []byte) bool {
	if iterations < MinIterations || len(salt) < SaltBytes || len(hash) != HashBytes {
		return false
	}
	derived, err := pbkdf2.Key(sha256.New, password, salt, iterations, HashBytes)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(derived, hash) == 1
}
