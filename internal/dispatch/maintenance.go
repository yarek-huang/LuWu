package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// 后台维护：首条指令就绪重试、控制服务重启后的自动核对。
//
// 这两件事都是“没有请求在等”的工作：派发请求返回时真实 CLI 往往还没报出
// idle，而重启后留在库里的活跃执行也没有人再点一次。它们都只复用已经存在的
// 入口——首条指令走 DeliverFirstInstruction（唯一 claim 在存储里），核对走
// ReconcileIn（只有可信证明才释放）——所以后台再多跑几轮，也不会多发送一次、
// 不会把 unknown 释放掉。

// InstructionRetryPolicy 是首条指令后台就绪重试的节奏。
//
// 退避从 FirstDelay 开始逐次翻倍，封顶 MaxDelay，直到写下唯一 claim、执行
// 结束或总时长达到 MaxTotal。零值字段用 DefaultInstructionRetry 补齐。
type InstructionRetryPolicy struct {
	// FirstDelay 是第一次重试前等待的时长。
	FirstDelay time.Duration
	// MaxDelay 是两次重试之间等待的上限。
	MaxDelay time.Duration
	// MaxTotal 是一次等待最多持续多久；到点即停，之后再靠手动投递或下次重启。
	MaxTotal time.Duration
}

// DefaultInstructionRetry 是默认节奏：2s、4s、8s、16s，之后每 30s 一次，
// 总共约 15 分钟。
var DefaultInstructionRetry = InstructionRetryPolicy{
	FirstDelay: 2 * time.Second,
	MaxDelay:   30 * time.Second,
	MaxTotal:   15 * time.Minute,
}

func (p InstructionRetryPolicy) withDefaults() InstructionRetryPolicy {
	if p.FirstDelay <= 0 {
		p.FirstDelay = DefaultInstructionRetry.FirstDelay
	}
	if p.MaxDelay <= 0 {
		p.MaxDelay = DefaultInstructionRetry.MaxDelay
	}
	if p.MaxDelay < p.FirstDelay {
		p.MaxDelay = p.FirstDelay
	}
	if p.MaxTotal <= 0 {
		p.MaxTotal = DefaultInstructionRetry.MaxTotal
	}
	return p
}

// Close stops every background goroutine this service owns (the first
// instruction readiness retries) and waits for them to exit. It is safe to
// call more than once; the ctx bounds the wait, not the cancellation.
func (s *Service) Close(ctx context.Context) error {
	s.retryMu.Lock()
	s.closing = true
	cancel := s.retryCancel
	s.retryMu.Unlock()
	if cancel != nil {
		cancel()
	}
	done := make(chan struct{})
	go func() {
		s.retryWG.Wait()
		close(done)
	}()
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Closed reports whether Close has been called.
func (s *Service) Closed() bool {
	s.retryMu.Lock()
	defer s.retryMu.Unlock()
	return s.closing
}

// scheduleFirstInstructionRetry starts the background readiness retry for one
// run, at most once at a time per run. It reports whether a goroutine was
// started; a closed service starts nothing.
func (s *Service) scheduleFirstInstructionRetry(runID string) bool {
	if strings.TrimSpace(runID) == "" {
		return false
	}
	s.retryMu.Lock()
	if s.closing {
		s.retryMu.Unlock()
		return false
	}
	if _, busy := s.retries[runID]; busy {
		s.retryMu.Unlock()
		return false
	}
	s.retries[runID] = struct{}{}
	ctx := s.retryCtx
	s.retryWG.Add(1)
	s.retryMu.Unlock()

	go func() {
		defer s.retryWG.Done()
		defer func() {
			s.retryMu.Lock()
			delete(s.retries, runID)
			s.retryMu.Unlock()
		}()
		s.retryFirstInstruction(ctx, runID)
	}()
	return true
}

// retryFirstInstruction waits with backoff and calls DeliverFirstInstruction
// again and again until the claim is written, the run can no longer receive
// its instruction, or the policy's total budget runs out.
//
// Every iteration goes through the same entry the synchronous path uses, so
// the persistent UNIQUE(run_id) claim remains the only thing that authorises a
// send: this loop can never produce a second delivery.
func (s *Service) retryFirstInstruction(ctx context.Context, runID string) {
	policy := s.deps.InstructionRetry
	deadline := time.Now().Add(policy.MaxTotal)
	delay := policy.FirstDelay
	attempts := 0

	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			s.deps.Logger.Log(ctx, slog.LevelInfo, "first_instruction_retry_gave_up",
				"run_id", runID, "reason", "time_budget_exhausted", "attempts", attempts)
			return
		}
		wait := delay
		if wait > remaining {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if ctx.Err() != nil {
			return
		}

		attempts++
		out, err := s.DeliverFirstInstruction(ctx, runID)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if storeClosed(err) {
				return
			}
			s.deps.Logger.Log(ctx, slog.LevelWarn, "first_instruction_retry_failed",
				"run_id", runID, "attempt", attempts, "reason", err.Error())
		} else {
			if !out.NeedsRetry() {
				if out.Claimed || out.AlreadyClaimed {
					s.deps.Logger.Log(ctx, slog.LevelInfo, "first_instruction_retry_settled",
						"run_id", runID, "attempts", attempts, "claimed", out.Claimed,
						"already_claimed", out.AlreadyClaimed)
				}
				return
			}
			if !s.runStillWaiting(ctx, runID) {
				s.deps.Logger.Log(ctx, slog.LevelInfo, "first_instruction_retry_stopped",
					"run_id", runID, "attempts", attempts, "reason", "run_not_active")
				return
			}
		}

		delay *= 2
		if delay > policy.MaxDelay {
			delay = policy.MaxDelay
		}
	}
}

// runStillWaiting reports whether the run is still active and not isolated: a
// run that ended or was isolated has nothing left to deliver.
func (s *Service) runStillWaiting(ctx context.Context, runID string) bool {
	run, err := s.deps.Store.Run(ctx, s.deps.Store.Read(), runID)
	if err != nil {
		return false
	}
	if !run.Active || run.Isolated {
		return false
	}
	if run.ReleaseProofID != nil || run.Phase == sqlite.RunPhaseEnded {
		return false
	}
	return true
}

// storeClosed reports an error that says the store was closed under us (a
// service outliving its store must stop instead of retrying into nothing).
func storeClosed(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "database is closed") ||
		strings.Contains(msg, "sql: database is closed") ||
		strings.Contains(msg, "sql: transaction has already been committed or rolled back")
}

// ResumeFirstInstructionRetries rebuilds the background readiness retry for
// every run that is active, acknowledged and still has no first-instruction
// claim. It is what a restarted control service calls at startup: the
// goroutines do not survive a restart, the state they watch does.
//
// It returns how many runs were scheduled. A run that already has a claim, a
// stop intent, or is no longer acknowledged is not waiting and is left alone.
func (s *Service) ResumeFirstInstructionRetries(ctx context.Context) (int, error) {
	runs, err := s.deps.Store.RunsAwaitingFirstInstruction(ctx, s.deps.Store.Read())
	if err != nil {
		return 0, err
	}
	scheduled := 0
	for _, run := range runs {
		if ctx.Err() != nil {
			return scheduled, ctx.Err()
		}
		if s.scheduleFirstInstructionRetry(run.ID) {
			scheduled++
		}
	}
	return scheduled, nil
}

// ReconcileActiveOnce runs one non-destructive check over every active run.
//
// It is the startup pass of a restarted control service: the previous process
// may have left runs in any active phase with no in-memory state, so each one
// is observed once and recorded through ReconcileIn — the same rules as a
// manual reconcile. Nothing is fabricated: a node that cannot be reached, a
// record that cannot be bound to this run's receipt, a changed process identity
// or unchecked residual writes all conclude unknown and keep the run active.
// Only a proven not_started / proven ended record releases a run.
//
// Isolated runs are skipped: isolation explicitly keeps the run, the assignment
// and the bot slot occupied (the schema forbids releasing an isolated run), so
// an automatic pass must not even try. Runs whose node is unknown are skipped
// for the same reason a missing node cannot give evidence.
//
// The returned slice holds one result per run that was checked.
func (s *Service) ReconcileActiveOnce(ctx context.Context) ([]ReconcileResult, error) {
	runs, err := s.deps.Store.ActiveRunsForReconcile(ctx, s.deps.Store.Read())
	if err != nil {
		return nil, err
	}
	var out []ReconcileResult
	for _, run := range runs {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		if run.Isolated {
			continue
		}
		if run.NodeID == nil || strings.TrimSpace(*run.NodeID) == "" {
			continue
		}
		// Read the run again: the pass may have been handed a stale list.
		current, rerr := s.deps.Store.Run(ctx, s.deps.Store.Read(), run.ID)
		if rerr != nil {
			if errors.Is(rerr, sqlite.ErrNotFound) {
				continue
			}
			s.deps.Logger.Log(ctx, slog.LevelWarn, "startup_reconcile_read_failed",
				"run_id", run.ID, "reason", rerr.Error())
			continue
		}
		if !current.Active || current.Isolated {
			continue
		}

		// Observation is read-only and runs outside any transaction.
		obs := s.observe(ctx, s.deps.Store.Read(), current, nil)
		if ctx.Err() != nil {
			return out, ctx.Err()
		}

		var res ReconcileResult
		werr := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			r, err := s.ReconcileIn(ctx, tx, ReconcileInput{RunID: run.ID}, obs, uuid.NewString())
			if err != nil {
				return err
			}
			res = r
			return nil
		})
		if werr != nil {
			if IsRefusal(werr, RefuseNotActive) {
				// The run ended between the list and the check: nothing to record.
				continue
			}
			s.deps.Logger.Log(ctx, slog.LevelWarn, "startup_reconcile_not_recorded",
				"run_id", run.ID, "reason", werr.Error())
			continue
		}
		s.deps.Logger.Log(ctx, slog.LevelInfo, "startup_reconciled",
			"run_id", run.ID, "action", res.Action, "conclusion", res.Conclusion, "released", res.Released)
		out = append(out, res)
	}
	return out, nil
}
