package preflight

import (
	"errors"
	"strings"
)

// Algorithms accepted for a commit object id (§3.3 "OID 同时保存算法与完整值").
const (
	AlgorithmSHA1   = "sha1"
	AlgorithmSHA256 = "sha256"
)

// ErrInvalidOID means the object id is not a complete hex id of its algorithm.
var ErrInvalidOID = errors.New("preflight: incomplete or malformed commit object id")

// OID is a commit object id together with its algorithm. A short id is never
// accepted: a fixed version means a complete id.
type OID struct {
	Algorithm string `json:"algorithm"`
	Value     string `json:"value"`
}

// ParseOID validates and normalizes an object id. The hex value is lowercased;
// the length must match the algorithm exactly (40 for SHA-1, 64 for SHA-256).
func ParseOID(algorithm, value string) (OID, error) {
	algo, ok := normalizeAlgorithm(algorithm)
	if !ok {
		return OID{}, ErrInvalidOID
	}
	v := strings.ToLower(strings.TrimSpace(value))
	want := 40
	if algo == AlgorithmSHA256 {
		want = 64
	}
	if len(v) != want || !isHex(v) {
		return OID{}, ErrInvalidOID
	}
	return OID{Algorithm: algo, Value: v}, nil
}

// Valid reports whether the object id is complete and well formed.
func (o OID) Valid() bool {
	_, err := ParseOID(o.Algorithm, o.Value)
	return err == nil
}

// String renders the id the way a person reads it.
func (o OID) String() string { return o.Algorithm + ":" + o.Value }

func normalizeAlgorithm(algorithm string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(algorithm)) {
	case "sha1", "sha-1":
		return AlgorithmSHA1, true
	case "sha256", "sha-256":
		return AlgorithmSHA256, true
	default:
		return "", false
	}
}

func isHex(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'a' && r <= 'f':
		default:
			return false
		}
	}
	return true
}
