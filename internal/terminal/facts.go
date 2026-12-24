package terminal

import "github.com/yarek-huang/LuWu/internal/store/sqlite"

// verdictAgainstCurrent applies the monotonic rules of §6.3 to one observation
// before it becomes the current projection. It returns a non-empty reason when
// the observation must be kept in the history only.
//
// The rules it enforces:
//
//   - A verified end is final for its incarnation: once a process was observed
//     `exited` or `stopped`, a later event that claims `running` for the same
//     incarnation cannot turn it back. The event is old, whatever its arrival
//     order was.
//   - A different incarnation is not a resurrection either. A `keep` restart
//     produces a new shell; the old program is gone. The projection therefore
//     moves to `unknown` (needing verification), never back to `running`.
//   - A human mark never overwrites a program report, and a program report
//     never overwrites a human mark: they are different sources, and only the
//     program report describes what the program said.
//   - An observation older than the current one for the same kind is old news.
func verdictAgainstCurrent(current sqlite.TerminalFact, next sqlite.TerminalFact) string {
	if current.Status == "" {
		// Nothing recorded yet: the observation becomes the projection.
		return ""
	}
	if next.ObservedAt != 0 && current.ObservedAt != 0 && next.ObservedAt < current.ObservedAt {
		return "stale_observation"
	}
	if isHumanSource(next.Source) != isHumanSource(current.Source) {
		if isHumanSource(next.Source) {
			// A human mark is kept as a record, but it does not replace what the
			// program reported (or the absence of a report).
			return "human_mark_does_not_replace_program_report"
		}
		if current.Reason == ReasonHumanMark {
			return ""
		}
	}
	if next.Kind == sqlite.FactProcess && verifiedEnd(current.Status) {
		sameIncarnation := next.Incarnation == "" || current.Incarnation == "" ||
			next.Incarnation == current.Incarnation
		if sameIncarnation {
			if next.Status == StatusProcessRunning || next.Status == StatusProcessLaunchUnknown ||
				next.Status == StatusProcessPreparing {
				return "verified_end_is_final"
			}
			return ""
		}
		// A different incarnation: the ended process stays ended, and the new
		// shell is not the old program. It needs verification, not a running
		// badge.
		if next.Status != StatusProcessUnknown {
			return "different_incarnation_needs_verification"
		}
		return ""
	}
	if next.Kind == sqlite.FactProcess && current.Reason == ReasonDifferentIncarnation &&
		next.Status == StatusProcessRunning {
		return "different_incarnation_needs_verification"
	}
	return ""
}

func verifiedEnd(status string) bool {
	return status == StatusProcessExited || status == StatusProcessStopped
}

func isHumanSource(source string) bool {
	return source == "human" || source == "human_mark"
}

// Reason values the projection uses for its own verdicts.
const (
	// ReasonHumanMark marks a projection that came from a person, not a program.
	ReasonHumanMark = "human_mark"
	// ReasonDifferentIncarnation marks a projection that was reset because the
	// terminal record behind the same address changed.
	ReasonDifferentIncarnation = "different_incarnation"
)
