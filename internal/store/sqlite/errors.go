// Package sqlite is the persistence layer of the personal LuWu control
// service: one SQLite file, WAL, one serialized writer and a bounded read pool.
package sqlite

import (
	"errors"
	"strings"
)

// Sentinel errors returned by the store. Callers map them to API error codes;
// the store itself never depends on HTTP.
var (
	// ErrNotFound means the requested row does not exist.
	ErrNotFound = errors.New("sqlite: not found")
	// ErrConflict means a uniqueness rule rejected the write.
	ErrConflict = errors.New("sqlite: conflict")
	// ErrStoreBusy means the write budget was exhausted while SQLite kept
	// returning BUSY/LOCKED. The caller may retry the same idempotency key.
	ErrStoreBusy = errors.New("sqlite: store busy")
	// ErrStorageFault means the storage is not usable for writes (disk full,
	// IO error, read-only file, corrupt file). New writes are paused until the
	// operator probes the store again.
	ErrStorageFault = errors.New("sqlite: storage fault")
	// ErrCommitOutcomeUnknown means COMMIT failed in a way that does not prove
	// whether the transaction landed. Callers must look up the idempotency
	// record before repeating any side effect.
	ErrCommitOutcomeUnknown = errors.New("sqlite: commit outcome unknown")
	// ErrDataDirLocked means another control instance owns the data directory.
	ErrDataDirLocked = errors.New("sqlite: data directory already locked")
	// ErrChecksumMismatch means an applied migration no longer matches the
	// SQL that was applied, or a backup snapshot no longer matches its manifest.
	ErrChecksumMismatch = errors.New("sqlite: checksum mismatch")
	// ErrStaleRevision means a conditional update found a different revision
	// than the caller expected, so the write was refused.
	ErrStaleRevision = errors.New("sqlite: stale revision")
	// ErrResourceBusy means the object is still occupied by something alive or
	// unfinished (an active run, a queued/running/unknown provision job, a live
	// binding, a downstream prerequisite) so the requested change is refused
	// until that occupation ends or is removed first.
	ErrResourceBusy = errors.New("sqlite: resource busy")
)

// ErrRevisionConflict is the lifecycle layer's name for an optimistic lock
// refusal: the caller presented a revision that no longer matches the row.
// It is the same sentinel as ErrStaleRevision so both errors.Is checks match
// the one value.
var ErrRevisionConflict = ErrStaleRevision

// Kind classifies a raw driver error into the failure families the control
// service acts on (§3.4 of the implementation plan).
type Kind int

const (
	// KindOther is an unclassified error.
	KindOther Kind = iota
	// KindBusy is SQLITE_BUSY / SQLITE_LOCKED.
	KindBusy
	// KindConstraint is SQLITE_CONSTRAINT (CHECK, UNIQUE, FOREIGN KEY).
	KindConstraint
	// KindStorageFault is SQLITE_FULL, SQLITE_IOERR, SQLITE_READONLY,
	// SQLITE_CORRUPT, SQLITE_NOTADB.
	KindStorageFault
)

// SQLite primary result codes (extended codes share the low byte).
const (
	codeBusy       = 5
	codeLocked     = 6
	codeReadOnly   = 8
	codeIOErr      = 10
	codeCorrupt    = 11
	codeFull       = 13
	codeCantOpen   = 14
	codeConstraint = 19
	codeNotADB     = 26
)

type coder interface{ Code() int }

// Classify inspects a driver error. It never distinguishes individual
// constraint kinds; callers decide how to explain a rejected write.
func Classify(err error) Kind {
	if err == nil {
		return KindOther
	}
	for _, sentinel := range []struct {
		err  error
		kind Kind
	}{
		{ErrStoreBusy, KindBusy},
		{ErrStorageFault, KindStorageFault},
		{ErrConflict, KindConstraint},
	} {
		if errors.Is(err, sentinel.err) {
			return sentinel.kind
		}
	}

	var c coder
	if errors.As(err, &c) {
		switch c.Code() & 0xff {
		case codeBusy, codeLocked:
			return KindBusy
		case codeConstraint:
			return KindConstraint
		case codeFull, codeIOErr, codeReadOnly, codeCorrupt, codeNotADB, codeCantOpen:
			return KindStorageFault
		}
	}

	// Fallback on the driver message for wrapped or converted errors.
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "database is locked"),
		strings.Contains(msg, "database table is locked"),
		strings.Contains(msg, "sqlite_busy"),
		strings.Contains(msg, "sqlite_locked"):
		return KindBusy
	case strings.Contains(msg, "constraint failed"),
		strings.Contains(msg, "sqlite_constraint"):
		return KindConstraint
	case strings.Contains(msg, "readonly database"),
		strings.Contains(msg, "disk is full"),
		strings.Contains(msg, "disk i/o error"),
		strings.Contains(msg, "file is not a database"),
		strings.Contains(msg, "database disk image is malformed"):
		return KindStorageFault
	}
	return KindOther
}

// isConstraintError reports whether err is a CHECK / UNIQUE / FOREIGN KEY
// rejection, optionally matching one of the given driver message fragments.
func isConstraintError(err error, fragments ...string) bool {
	if err == nil || Classify(err) != KindConstraint {
		return false
	}
	if len(fragments) == 0 {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, f := range fragments {
		if strings.Contains(msg, strings.ToLower(f)) {
			return true
		}
	}
	return false
}
