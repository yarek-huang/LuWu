// Package audit holds the vocabulary for sanitized operation records and the
// logging helpers that keep credentials out of logs.
//
// Rule enforced here: an audit summary or a log line never carries a session
// cookie, a CSRF token, a bootstrap credential, a WebSocket ticket, an
// Authorization header or a terminal transcript. Values are redacted before
// they reach a sink, and the request logger never receives header or query
// values in the first place.
package audit

import (
	"context"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"unicode"
)

// Result of an audited action.
const (
	ResultOK     = "ok"
	ResultDenied = "denied"
	ResultFailed = "failed"
)

// Action names recorded in the audit trail.
const (
	ActionInstallCreated   = "installation.created"
	ActionRecoveryDetected = "installation.recovery_detected"
	ActionRecoveryRestored = "installation.recovery_restored"
	ActionActivated        = "installation.activated"
	ActionSessionBootstrap = "session.bootstrap"
	ActionSessionRotate    = "session.rotate"
	ActionSessionRevoke    = "session.revoke"
	// A bootstrap credential issued on demand over the loopback admin channel
	// (or by the CLI) instead of at startup. The summary names the expiry,
	// never the credential.
	ActionSessionBootstrapIssue = "session.bootstrap_issue"
	// The optional administrator password: logging in with it, refusing a
	// wrong one, setting or replacing it, and clearing it. No summary ever
	// carries the password or a byte of its hash.
	ActionSessionPasswordLogin  = "session.password_login"
	ActionSessionPasswordFailed = "session.password_failed"
	ActionSessionPasswordSet    = "session.password_set"
	ActionSessionPasswordClear  = "session.password_clear"
	// A pairing credential is issued by one logged in end for another; the
	// summary names the credential row, never the credential.
	ActionPairingIssue    = "session.pairing_issue"
	ActionProjectCreate   = "project.create"
	ActionProjectUpdate   = "project.update"
	ActionRepoCreate      = "repository.create"
	ActionRepoAliasCreate = "repository.alias_create"
	// ActionRepoAliasRelease records that a remote alias row of an archived
	// logical repository was released so a live repository of the project can
	// claim that remote (#85).
	ActionRepoAliasRelease = "repository.alias_release"
	ActionTicketIssue      = "stream.ticket_issue"

	// Manual configuration of nodes, bindings, materials, bots and work.
	ActionNodeCreate        = "node.create"
	ActionNodeUpdate        = "node.update"
	ActionNodeEndpointAdd   = "node.endpoint_add"
	ActionNodeCheck         = "node.check"
	ActionBindingCreate     = "binding.create"
	ActionBindingConfirm    = "binding.confirm"
	ActionMaterialCreate    = "material.create"
	ActionMaterialVersion   = "material.version"
	ActionMaterialAuthorize = "material.authorize"
	ActionMaterialRevoke    = "material.revoke"
	ActionBotCreate         = "bot.create"
	ActionBotVersion        = "bot.version"
	ActionBotEnable         = "bot.enable"
	ActionTaskCreate        = "task.create"
	ActionTaskUpdate        = "task.update"
	ActionAssignmentCreate  = "assignment.create"
	ActionAssignmentUpdate  = "assignment.update"
	ActionPreflightCreate   = "preflight.create"
	ActionDeliveryCreate    = "delivery.create"
	ActionDeliveryReview    = "delivery.review"
	ActionAvailabilityCheck = "availability.check"

	// Acceptance: candidates, evidence, conflicts and the human decision.
	ActionCandidateSetCreate = "candidate_set.create"
	ActionEvidenceCreate     = "evidence.create"
	ActionConflictReview     = "evidence.conflict_review"
	ActionTaskAccept         = "task.accept"
	ActionTaskReject         = "task.reject"
	ActionTaskReopen         = "task.reopen"

	// Dispatch, reconciliation, isolation and the separately confirmed release
	// of a bot slot (§5). None of them stores a credential or terminal output.
	ActionDispatchReserve = "run.reserve"
	ActionTaskCancel      = "task.cancel"
	ActionRunIsolate      = "run.isolate"
	ActionBotSlotRelease  = "run.bot_slot_release"

	// Terminal stream: control grants are audited, input bytes never are.
	ActionTerminalControlTake   = "terminal.control_take"
	ActionTerminalControlFree   = "terminal.control_release"
	ActionTerminalBlocked       = "terminal.blocked"
	ActionTerminalBlockRead     = "terminal.block_read"
	ActionTerminalBlockResolved = "terminal.block_resolved"
	ActionTerminalInputDenied   = "terminal.input_denied"
	// ActionTerminalBind records one trusted binding of a terminal session to
	// the execution a verified launch receipt named.
	ActionTerminalBind = "terminal.bind"
)

// Event is one sanitized audit record. It never holds a credential.
type Event struct {
	RequestID string
	ActorID   string
	ObjectID  string
	Action    string
	Result    string
	Summary   string
}

// MaxSummary bounds the stored summary so a caller cannot paste a payload or a
// terminal screen into the audit trail.
const MaxSummary = 400

var (
	// keyValueSecret matches `token=...`, `cookie: ...`, `ticket=...` and
	// friends inside free text.
	keyValueSecret = regexp.MustCompile(`(?i)\b(cookie|set-cookie|authorization|bearer|token|ticket|csrf[_-]?token|secret|password|passwd|session[_-]?id)\b(\s*[=:]\s*)("[^"]*"|'[^']*'|[^\s,;]+)`)
	// longToken matches a high entropy run: mixed case plus digits, at least 32
	// characters. UUIDs and lowercase hex digests stay readable on purpose.
	longToken = regexp.MustCompile(`[A-Za-z0-9_\-+/=]{32,}`)
	// whitespace collapses newlines so one record stays one line.
	whitespace = regexp.MustCompile(`\s+`)
)

// Redacted is the placeholder written instead of a secret value.
const Redacted = "«redacted»"

// Redact removes credential-shaped values from s and bounds its length.
func Redact(s string) string {
	if s == "" {
		return ""
	}
	out := keyValueSecret.ReplaceAllString(s, "${1}${2}"+Redacted)
	out = longToken.ReplaceAllStringFunc(out, func(run string) string {
		if looksSecret(run) {
			return Redacted
		}
		return run
	})
	out = whitespace.ReplaceAllString(out, " ")
	out = strings.TrimSpace(out)
	if len(out) > MaxSummary {
		// Cut on a rune boundary so a multi byte character is never split.
		cut := MaxSummary
		for cut > 0 && !isRuneBoundary(out[cut]) {
			cut--
		}
		out = out[:cut] + "…"
	}
	return out
}

// isRuneBoundary reports whether b is the first byte of a UTF-8 rune.
func isRuneBoundary(b byte) bool { return b&0xC0 != 0x80 }

func looksSecret(run string) bool {
	var upper, lower, digit bool
	for _, r := range run {
		switch {
		case unicode.IsUpper(r):
			upper = true
		case unicode.IsLower(r):
			lower = true
		case unicode.IsDigit(r):
			digit = true
		}
	}
	return upper && lower && digit
}

// secretKeys are attribute keys whose value is never written to a log sink.
var secretKeys = map[string]bool{
	"cookie":          true,
	"set-cookie":      true,
	"authorization":   true,
	"token":           true,
	"ticket":          true,
	"csrf_token":      true,
	"csrf":            true,
	"bootstrap_token": true,
	"session_token":   true,
	"payload":         true,
	"body":            true,
	"query":           true,
}

// replaceAttr sanitizes every attribute a handler is about to encode: known
// secret keys lose their value, every other string is redacted defensively.
func replaceAttr(_ []string, a slog.Attr) slog.Attr {
	if secretKeys[strings.ToLower(a.Key)] {
		return slog.String(a.Key, Redacted)
	}
	if a.Value.Kind() == slog.KindString {
		return slog.String(a.Key, Redact(a.Value.String()))
	}
	return a
}

// Options configures a sanitized logger.
type Options struct {
	// Level is the minimum level. Defaults to slog.LevelInfo.
	Level slog.Leveler
}

// NewLogger returns a JSON logger that redacts credentials on the way out.
func NewLogger(w io.Writer, opts Options) *slog.Logger {
	level := opts.Level
	if level == nil {
		level = slog.LevelInfo
	}
	handler := slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level:       level,
		ReplaceAttr: replaceAttr,
	})
	return slog.New(handler)
}

// LoggerFromContext returns the logger stored in the context, or a discard
// logger when the caller did not install one.
func LoggerFromContext(ctx context.Context) *slog.Logger {
	if l, ok := ctx.Value(loggerKey{}).(*slog.Logger); ok && l != nil {
		return l
	}
	return slog.New(slog.DiscardHandler)
}

type loggerKey struct{}

// WithLogger installs a logger in the context.
func WithLogger(ctx context.Context, l *slog.Logger) context.Context {
	if l == nil {
		return ctx
	}
	return context.WithValue(ctx, loggerKey{}, l)
}
