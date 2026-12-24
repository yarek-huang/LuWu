package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"
)

// Querier is the statement subset shared by *sql.DB and *sql.Tx, so repository
// helpers can run either inside the serialized writer or on the read pool.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

var _ Querier = (*sql.DB)(nil)
var _ Querier = (*sql.Tx)(nil)

// TxFunc is the body of one write transaction. It must only touch the local
// database: no network, no SSH, no Git, no terminal IO (§3.4).
type TxFunc func(ctx context.Context, tx *sql.Tx) error

// WriteTx runs fn inside a serialized IMMEDIATE transaction.
//
// Ordering rules implemented here:
//   - only one writer runs at a time inside the process;
//   - a BUSY/LOCKED failure rolls the transaction back and is retried with
//     jitter, at most WriteAttempts times inside one WriteBudget;
//   - an exhausted budget surfaces ErrStoreBusy, never a partial write;
//   - a storage fault latches the store into read-only mode for writers;
//   - a COMMIT whose outcome is unknown surfaces ErrCommitOutcomeUnknown so the
//     caller looks up the idempotency record instead of repeating the work.
func (s *Store) WriteTx(ctx context.Context, fn TxFunc) error {
	if err := s.Fault(); err != nil {
		return err
	}
	select {
	case s.writeSem <- struct{}{}:
		defer func() { <-s.writeSem }()
	case <-ctx.Done():
		return ctx.Err()
	}

	deadline := time.Now().Add(s.cfg.WriteBudget)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}

	var last error
	for attempt := 1; attempt <= s.cfg.WriteAttempts; attempt++ {
		err := s.runTx(ctx, fn, deadline)
		if err == nil {
			return nil
		}
		last = err
		switch {
		case errors.Is(err, ErrStorageFault):
			s.latchFault(err)
			return err
		case errors.Is(err, ErrCommitOutcomeUnknown):
			return err
		case errors.Is(err, ErrStoreBusy):
			// retryable
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
			return err
		default:
			// A business rejection or a constraint violation is final.
			return err
		}
		if attempt == s.cfg.WriteAttempts || !time.Now().Before(deadline) {
			break
		}
		backoff := time.Duration(5+rand.IntN(25)) * time.Millisecond
		if remaining := time.Until(deadline); backoff > remaining {
			backoff = remaining / 2
		}
		if backoff <= 0 {
			break
		}
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return fmt.Errorf("%w: %v", ErrStoreBusy, last)
}

func (s *Store) runTx(ctx context.Context, fn TxFunc, deadline time.Time) error {
	tctx := ctx
	if dl, ok := ctx.Deadline(); !ok || deadline.Before(dl) {
		var cancel context.CancelFunc
		tctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}

	tx, err := s.write.BeginTx(tctx, nil)
	if err != nil {
		return retryableOrFault(err)
	}

	if err := fn(tctx, tx); err != nil {
		_ = tx.Rollback()
		if k := Classify(err); k == KindBusy || k == KindStorageFault {
			return retryableOrFault(err)
		}
		return err
	}

	if err := tx.Commit(); err != nil {
		rbErr := tx.Rollback()
		switch Classify(err) {
		case KindBusy:
			return fmt.Errorf("%w: %v", ErrStoreBusy, err)
		case KindStorageFault:
			return fmt.Errorf("%w: %v", ErrStorageFault, err)
		}
		// A COMMIT that fails for another reason may or may not have landed.
		// Never claim it rolled back; tell the caller the outcome is unknown.
		if rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			return fmt.Errorf("%w: commit=%v rollback=%v", ErrCommitOutcomeUnknown, err, rbErr)
		}
		return fmt.Errorf("%w: %v", ErrCommitOutcomeUnknown, err)
	}
	return nil
}

func retryableOrFault(err error) error {
	if err == nil {
		return nil
	}
	switch Classify(err) {
	case KindBusy:
		return fmt.Errorf("%w: %v", ErrStoreBusy, err)
	case KindStorageFault:
		return fmt.Errorf("%w: %v", ErrStorageFault, err)
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	if isTimeout(err) {
		// Busy handler timeouts are reported as interrupt/timeouts on some
		// platforms; treat them as retryable contention.
		return fmt.Errorf("%w: %v", ErrStoreBusy, err)
	}
	return err
}

func isTimeout(err error) bool {
	type timeout interface{ Timeout() bool }
	var t timeout
	if errors.As(err, &t) && t.Timeout() {
		return true
	}
	return false
}

// latchFault records a storage fault and pauses new writes.
func (s *Store) latchFault(err error) {
	if err == nil {
		return
	}
	s.faultMu.Lock()
	defer s.faultMu.Unlock()
	if s.fault == nil {
		s.fault = fmt.Errorf("%w: %v", ErrStorageFault, err)
	}
}

// Fault reports the latched storage fault, or nil when writes are usable.
func (s *Store) Fault() error {
	s.faultMu.Lock()
	defer s.faultMu.Unlock()
	return s.fault
}

// ProbeWrite checks whether the storage accepts writes again and clears the
// latched fault when it does. Operators call it after fixing the underlying
// problem; existing rows and reservations were never dropped.
func (s *Store) ProbeWrite(ctx context.Context) error {
	if err := s.WriteRaw(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `SELECT 1`)
		return err
	}); err != nil && !errors.Is(err, ErrStoreBusy) {
		return err
	}
	// A real write attempt: create and drop a scratch table.
	err := s.WriteRaw(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS _luwu_probe (id INTEGER PRIMARY KEY) STRICT`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DROP TABLE _luwu_probe`)
		return err
	})
	if err != nil {
		return err
	}
	s.faultMu.Lock()
	s.fault = nil
	s.faultMu.Unlock()
	return nil
}

// WriteRaw is WriteTx without the latched-fault gate. It exists for fault
// probing and migration only; business code uses WriteTx.
func (s *Store) WriteRaw(ctx context.Context, fn TxFunc) error {
	select {
	case s.writeSem <- struct{}{}:
		defer func() { <-s.writeSem }()
	case <-ctx.Done():
		return ctx.Err()
	}
	return s.runTx(ctx, fn, time.Now().Add(s.cfg.WriteBudget))
}
