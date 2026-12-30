// Package httpapi is the browser facing entry of the personal control
// service: session bootstrap, Origin and CSRF checks, revision preconditions,
// idempotent writes, the business event stream and the WebSocket ticket gate.
package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/blob"
	"github.com/yarek-huang/LuWu/internal/nodeprobe"
	"github.com/yarek-huang/LuWu/internal/provision"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
	"github.com/yarek-huang/LuWu/internal/terminal"
)

// Header and cookie names used by the browser contract.
const (
	CookieName         = "luwu_session"
	CSRFHeader         = "X-LuWu-CSRF"
	IdempotencyHeader  = "Idempotency-Key"
	RequestIDHeader    = "X-Request-Id"
	ReplayHeader       = "Idempotent-Replay"
	defaultMaxBodyByte = 1 << 20
	defaultStreamPoll  = 200 * time.Millisecond
)

// DefaultSessionTTL is how long a browser session may live: a month, because a
// personal control service is a tool the operator leaves open on a laptop and
// should not have to log into every working day.
const DefaultSessionTTL = 30 * 24 * time.Hour

// DefaultIdleTTL is how long a session may sit unused before it is refused: a
// week. Long enough to survive a holiday, short enough that an abandoned
// browser on a shared machine does not stay logged in forever.
const DefaultIdleTTL = 7 * 24 * time.Hour

// DefaultTicketTTL is how long a WebSocket handshake ticket may live.
const DefaultTicketTTL = 30 * time.Second

// DefaultBootstrapTTL is how long the printed bootstrap credential is valid.
const DefaultBootstrapTTL = 30 * time.Minute

// Deps are the collaborators of the HTTP entry.
type Deps struct {
	Store      *sqlite.Store
	Logger     *slog.Logger
	Now        func() time.Time
	SessionTTL time.Duration
	IdleTTL    time.Duration
	TicketTTL  time.Duration
	// PairingTTL is how long a pairing credential issued by one logged in end
	// for another stays usable; defaults to DefaultPairingTTL.
	PairingTTL time.Duration
	// Web serves the built React page and its static assets on this same
	// origin. Left nil, no page is served at all and the service is API only.
	// It is wired in by internal/app/control from the web package, so this
	// package stays free of any build tag or embedded asset.
	Web http.Handler
	// NodeProbe observes a node through its runtime. It is the only source of
	// trusted node facts: a build with no probe wired in can record client
	// self-reports only, and those are never treated as evidence.
	NodeProbe nodeprobe.Probe
	// Blobs stores material content and rendered context snapshots locally.
	Blobs *blob.Store
	// Terminals is the browser terminal bridge. Left nil, every terminal
	// endpoint is refused: this build has no terminal source wired in.
	Terminals *terminal.Bridge
	// Provision is the managed node provisioning service. Left nil, or built
	// over no managed connection layer, GET /managed-nodes answers
	// enabled:false and every scan, assembly or distribution endpoint answers
	// 503: nothing is scanned, registered or installed.
	Provision *provision.Service
	// AllowedHosts are extra Host values accepted besides loopback names.
	AllowedHosts []string
	// AllowedOrigins are extra exact Origin values accepted besides the
	// request's own origin.
	AllowedOrigins []string
	// MaxBodyBytes bounds a request body; defaults to 1 MiB.
	MaxBodyBytes int64
	// StreamPoll is how often the event stream looks for new events.
	StreamPoll time.Duration
	// Version is reported by the health endpoint.
	Version string

	// SessionKey is the installation's session key (32 bytes) used to derive
	// the stored digest of a session cookie. It is read from session.key in
	// the data directory, so a browser session survives an ordinary restart.
	// Left empty (a bare httpapi.New in a test) the per process instance key
	// is used for session digests too, and nothing about sessions outlives the
	// process.
	//
	// WS tickets and pairing credentials are always keyed by the per process
	// instance key, never by this one: they are short lived and must not be
	// reproducible from anything on disk.
	SessionKey []byte

	// PasswordIterations is the PBKDF2 cost of a newly set administrator
	// password; zero selects DefaultPBKDF2Iterations. Tests lower it to keep a
	// unit test fast; production never does.
	PasswordIterations int

	// LocalAdminSecret authenticates the loopback administration channel
	// (X-LuWu-Local-Admin). Empty disables the channel: every local-admin
	// request is refused. The secret is written to <data dir>/.luwu.admin for
	// the local CLI and removed when the service stops.
	LocalAdminSecret string
	// LocalAdmin wires the control level operations the loopback channel
	// exposes. Left zero, the channel answers 503.
	LocalAdmin LocalAdminHooks
}

// sessionKeyBytes is the length of a session key.
const sessionKeyBytes = 32

// Server is the http.Handler of the control service.
type Server struct {
	deps Deps
	h    http.Handler
	// key binds the credentials of this instance; it never leaves memory.
	key instanceKey
	// sessionKey is the installation session key when one was configured; nil
	// means "derive session digests from key". Guarded by sessionMu because
	// revoking every session rotates it while requests are in flight.
	sessionMu  sync.RWMutex
	sessionKey []byte
	// passwordLimiter throttles password guesses (in memory, per process).
	passwordLimiter passwordLimiter
}

// New builds the HTTP entry. Every instance gets its own credential key, so a
// restarted service does not accept the sessions or tickets of the previous
// one (see instanceKey).
func New(deps Deps) (*Server, error) {
	key, err := newInstanceKey()
	if err != nil {
		return nil, err
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Logger == nil {
		deps.Logger = slog.New(slog.DiscardHandler)
	}
	if deps.SessionTTL <= 0 {
		deps.SessionTTL = DefaultSessionTTL
	}
	if deps.IdleTTL <= 0 {
		deps.IdleTTL = DefaultIdleTTL
	}
	if deps.TicketTTL <= 0 {
		deps.TicketTTL = DefaultTicketTTL
	}
	if deps.PairingTTL <= 0 {
		deps.PairingTTL = DefaultPairingTTL
	}
	if deps.MaxBodyBytes <= 0 {
		deps.MaxBodyBytes = defaultMaxBodyByte
	}
	if deps.StreamPoll <= 0 {
		deps.StreamPoll = defaultStreamPoll
	}
	s := &Server{deps: deps, key: key}
	if len(deps.SessionKey) == sessionKeyBytes {
		s.sessionKey = append([]byte(nil), deps.SessionKey...)
	}
	if deps.PasswordIterations <= 0 {
		s.deps.PasswordIterations = DefaultPBKDF2Iterations
	}
	s.h = s.buildHandler()
	return s, nil
}

// RotateSessionKey replaces the key that binds browser session cookies. Every
// cookie issued under the previous key stops resolving in the same instant, so
// this is how "revoke every session" also kills the ones whose rows a
// concurrent request already read. The key is copied; the caller keeps
// ownership of its slice.
func (s *Server) RotateSessionKey(key []byte) {
	if len(key) != sessionKeyBytes {
		return
	}
	s.sessionMu.Lock()
	s.sessionKey = append([]byte(nil), key...)
	s.sessionMu.Unlock()
}

// Handler returns the composed handler.
func (s *Server) Handler() http.Handler { return s.h }

func (s *Server) nowMS() int64 { return s.deps.Now().UTC().UnixMilli() }

// buildHandler wires the middleware: request id, sanitized access log, Host
// check and then the router.
func (s *Server) buildHandler() http.Handler {
	rt := &router{mux: http.NewServeMux(), paths: map[string]bool{}}
	s.routes(rt)

	var h http.Handler = rt.mux
	h = s.hostCheck(h)
	h = s.accessLog(h)
	h = s.requestID(h)
	return h
}

// router registers method specific patterns plus one JSON 405 fallback per
// path, so an unsupported method never returns the mux's plain text body.
type router struct {
	mux   *http.ServeMux
	paths map[string]bool
}

func (rt *router) handle(pattern string, h http.HandlerFunc) {
	rt.mux.HandleFunc(pattern, h)
	method, path, ok := strings.Cut(pattern, " ")
	if !ok || method == "" || rt.paths[path] {
		return
	}
	rt.paths[path] = true
	rt.mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, newError(http.StatusMethodNotAllowed, CodeMethodNotAllowed,
			"该路径不支持 "+r.Method).with("allowed", allowedMethods(pattern)))
	})
}

// allowedMethods is informational: the primary method of the pattern.
func allowedMethods(pattern string) []string {
	method, _, _ := strings.Cut(pattern, " ")
	if method == "" {
		return nil
	}
	return []string{method}
}

// requestState carries per-request facts for the access log. It never holds a
// credential: only the actor id that the handler resolved.
type requestState struct {
	requestID string
	actorID   string
}

type stateKey struct{}

// requestID assigns a request id, installs it in the context and echoes it.
func (s *Server) requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := uuid.NewString()
		st := &requestState{requestID: id}
		ctx := context.WithValue(r.Context(), stateKey{}, st)
		w.Header().Set(RequestIDHeader, id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func state(r *http.Request) *requestState {
	if st, ok := r.Context().Value(stateKey{}).(*requestState); ok && st != nil {
		return st
	}
	return &requestState{}
}

func requestID(r *http.Request) string { return state(r).requestID }

// accessLog writes one sanitized line per request. It logs the matched route
// pattern, never the raw path, the query string, a header or a body, which is
// what keeps tickets and cookies out of the log.
func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w}
		start := s.deps.Now()
		next.ServeHTTP(rec, r)
		pattern := r.Pattern
		if pattern == "" {
			pattern = "(unmatched)"
		}
		attrs := []any{
			"request_id", requestID(r),
			"method", r.Method,
			"route", pattern,
			"status", rec.statusCode(),
			"bytes", rec.bytes,
			"duration_ms", s.deps.Now().Sub(start).Milliseconds(),
		}
		if actor := state(r).actorID; actor != "" {
			attrs = append(attrs, "actor_id", actor)
		}
		s.deps.Logger.Log(r.Context(), slog.LevelInfo, "http_request", attrs...)
	})
}

// statusRecorder keeps Hijack and Flush working (the WebSocket upgrade and any
// streaming response need them) while recording status and size.
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (r *statusRecorder) statusCode() int {
	if r.status == 0 {
		return http.StatusOK
	}
	return r.status
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(p)
	r.bytes += int64(n)
	return n, err
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("httpapi: response writer does not support hijacking")
	}
	if r.status == 0 {
		r.status = http.StatusSwitchingProtocols
	}
	return hj.Hijack()
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// hostCheck rejects requests whose Host is not a loopback name (or an
// explicitly allowed host). This is the DNS rebinding guard: a hostile page
// cannot reach the loopback service through its own domain name.
func (s *Server) hostCheck(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.hostAllowed(r.Host) {
			writeError(w, r, newError(http.StatusForbidden, CodeHostNotAllowed,
				"Host 不在允许范围").with("host_allowed", false))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) hostAllowed(host string) bool {
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	name = strings.ToLower(strings.Trim(name, "[]"))
	switch name {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	for _, allowed := range s.deps.AllowedHosts {
		if strings.EqualFold(allowed, host) || strings.EqualFold(strings.Trim(allowed, "[]"), name) {
			return true
		}
	}
	return false
}

// checkOrigin enforces the exact allowed Origin (§4.1, §6.4). A missing Origin
// is refused rather than accepted, because a browser always sends one on a
// state changing request and its absence means an unexpected caller.
//
// A repeated Origin is refused as well: with two values a proxy, a middleware
// and the handler can each read a different one, so the only safe reading of
// an ambiguous header is to reject the request.
func (s *Server) checkOrigin(r *http.Request) *apiError {
	values := r.Header.Values("Origin")
	if len(values) == 0 || strings.TrimSpace(values[0]) == "" {
		return newError(http.StatusForbidden, CodeOriginRequired, "缺少 Origin 请求头")
	}
	if len(values) > 1 {
		return newError(http.StatusForbidden, CodeOriginNotAllowed, "Origin 请求头重复").
			with("origin_count", len(values))
	}
	origin := strings.TrimSpace(values[0])
	if strings.EqualFold(origin, "null") {
		return newError(http.StatusForbidden, CodeOriginNotAllowed, "不接受的 Origin")
	}
	if s.originAllowed(origin, r) {
		return nil
	}
	for _, allowed := range s.deps.AllowedOrigins {
		if origin == allowed {
			return nil
		}
	}
	return newError(http.StatusForbidden, CodeOriginNotAllowed, "Origin 不是同源地址")
}

// originAllowed accepts exactly scheme://host, with no path, query, credentials
// or fragment, where the scheme is the one the request actually arrived on and
// the host is the request Host.
//
// Matching the scheme matters: a page served over https is a different origin
// from this plain http loopback listener even when the host and port agree, so
// `https://127.0.0.1:port` must not be accepted as "same origin".
func (s *Server) originAllowed(origin string, r *http.Request) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return false
	}
	if u.Scheme != requestScheme(r) {
		return false
	}
	if u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

// requestScheme is the scheme the request arrived on.
func requestScheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

// decodeOptionalBody reads a bounded JSON body where an empty body is allowed:
// a read-only POST that takes no input accepts both no body and `{}`. Unknown
// fields are still refused, so a typo cannot silently drop an input.
func (s *Server) decodeOptionalBody(w http.ResponseWriter, r *http.Request, dst any) *apiError {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.deps.MaxBodyBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return newError(http.StatusRequestEntityTooLarge, CodeInvalidBody, "请求体超过大小上限")
		}
		return newError(http.StatusBadRequest, CodeInvalidRequest, "无法读取请求体")
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		return newError(http.StatusUnprocessableEntity, CodeInvalidBody, "请求体不是合法 JSON 或含有未知字段")
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return newError(http.StatusUnprocessableEntity, CodeInvalidBody, "请求体只能包含一个 JSON 对象")
	}
	return nil
}

// decodeBody reads a bounded JSON body. Unknown fields are refused so a typo
// cannot silently drop an input.
func (s *Server) decodeBody(w http.ResponseWriter, r *http.Request, dst any) ([]byte, *apiError) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.deps.MaxBodyBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, newError(http.StatusRequestEntityTooLarge, CodeInvalidBody, "请求体超过大小上限")
		}
		return nil, newError(http.StatusBadRequest, CodeInvalidRequest, "无法读取请求体")
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return nil, newError(http.StatusBadRequest, CodeInvalidRequest, "请求体为空")
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody, "请求体不是合法 JSON 或含有未知字段")
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody, "请求体只能包含一个 JSON 对象")
	}
	return body, nil
}
