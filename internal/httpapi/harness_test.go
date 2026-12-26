package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/yarek-huang/LuWu/internal/app/control"
	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/httpapi"
)

// fakeClock is a manually advanced clock so expiry rules are deterministic.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Now().UTC()}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// harness runs a real control service against a temporary data directory and
// exposes it through httptest, so every request goes through the same stack a
// browser would hit. No product binary, no node, no SSH and no CLI is started.
type harness struct {
	t        *testing.T
	cfg      control.Config
	dataDir  string
	ctrl     *control.Control
	server   *httptest.Server
	client   *http.Client
	clock    *fakeClock
	logBuf   *lockedBuffer
	credBuf  *lockedBuffer
	baseURL  string
	origin   string
	bootCred string

	cookieMu    sync.Mutex
	cookieTrail []string
}

// controlConfig aliases the control configuration so tests can tune it inline.
type controlConfig = control.Config

// testAdminSecret is the loopback admin channel secret the harness configures
// the control service with; local-admin tests present it in the header.
const testAdminSecret = "harness-local-admin-secret-0123456789"

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newHarness(t *testing.T, tune func(*control.Config)) *harness {
	t.Helper()
	return newHarnessAt(t, t.TempDir(), tune)
}

// newHarnessAt starts a control service on an existing data directory, which
// is how a restored copy or a reopened installation is exercised.
func newHarnessAt(t *testing.T, dataDir string, tune func(*control.Config)) *harness {
	t.Helper()
	clock := newFakeClock()
	logBuf := &lockedBuffer{}
	credBuf := &lockedBuffer{}

	cfg := control.Config{
		DataDir:        dataDir,
		Logger:         audit.NewLogger(logBuf, audit.Options{Level: slog.LevelDebug}),
		Now:            clock.Now,
		SessionTTL:     time.Hour,
		IdleTTL:        30 * time.Minute,
		TicketTTL:      30 * time.Second,
		BootstrapTTL:   10 * time.Minute,
		CredentialSink: credBuf,
		// The harness lowers the PBKDF2 cost so password tests stay fast; the
		// production default is 600 000 iterations.
		PasswordIterations: 2000,
		LocalAdminSecret:   testAdminSecret,
	}
	if tune != nil {
		tune(&cfg)
	}
	ctrl, err := control.Open(context.Background(), cfg)
	if err != nil {
		t.Fatalf("open control: %v", err)
	}
	t.Cleanup(func() { _ = ctrl.Close() })

	server := httptest.NewServer(ctrl.Handler())
	t.Cleanup(server.Close)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookie jar: %v", err)
	}
	h := &harness{
		t:        t,
		cfg:      cfg,
		dataDir:  dataDir,
		ctrl:     ctrl,
		server:   server,
		client:   &http.Client{Jar: jar, Timeout: 10 * time.Second},
		clock:    clock,
		logBuf:   logBuf,
		credBuf:  credBuf,
		baseURL:  server.URL,
		origin:   server.URL,
		bootCred: ctrl.BootstrapCredential(),
	}
	return h
}

// response is a decoded API response plus the transport facts tests assert on.
type response struct {
	status int
	header http.Header
	body   []byte
	json   map[string]any
}

func (r response) isJSON() bool {
	return strings.Contains(r.header.Get("Content-Type"), "application/json")
}

// errorCode returns error.code for a failed response.
func (r response) errorCode() string {
	if e, ok := r.json["error"].(map[string]any); ok {
		code, _ := e["code"].(string)
		return code
	}
	return ""
}

func (r response) errorField(field string) any {
	if e, ok := r.json["error"].(map[string]any); ok {
		if d, ok := e["details"].(map[string]any); ok {
			return d[field]
		}
	}
	return nil
}

func (r response) requestID() string {
	id, _ := r.json["request_id"].(string)
	return id
}

func (r response) data() map[string]any {
	d, _ := r.json["data"].(map[string]any)
	return d
}

// do sends a request with optional headers.
func (h *harness) do(method, path string, body any, headers map[string]string) response {
	h.t.Helper()
	var reader io.Reader
	switch v := body.(type) {
	case nil:
	case string:
		reader = strings.NewReader(v)
	case []byte:
		reader = bytes.NewReader(v)
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			h.t.Fatalf("encode body: %v", err)
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequest(method, h.baseURL+path, reader)
	if err != nil {
		h.t.Fatalf("build request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		if strings.EqualFold(k, "Host") {
			// Go sends req.Host, not a Host header, so a Host test must set
			// the request field to actually change what the server sees.
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatalf("read body: %v", err)
	}
	h.recordCookie()
	out := response{status: resp.StatusCode, header: resp.Header, body: raw}
	if len(raw) > 0 && bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		var decoded map[string]any
		if err := json.Unmarshal(raw, &decoded); err == nil {
			out.json = decoded
		}
	}
	return out
}

// recordCookie appends the current session cookie value to the trail so a test
// can present a stale cookie after a rotation.
func (h *harness) recordCookie() {
	u, err := url.Parse(h.baseURL)
	if err != nil {
		return
	}
	for _, c := range h.client.Jar.Cookies(u) {
		if c.Name != httpapi.CookieName {
			continue
		}
		h.cookieMu.Lock()
		if n := len(h.cookieTrail); n == 0 || h.cookieTrail[n-1] != c.Value {
			h.cookieTrail = append(h.cookieTrail, c.Value)
		}
		h.cookieMu.Unlock()
	}
}

// currentCookie is the newest session cookie value the client holds.
func (h *harness) currentCookie() string {
	h.cookieMu.Lock()
	defer h.cookieMu.Unlock()
	if len(h.cookieTrail) == 0 {
		return ""
	}
	return h.cookieTrail[len(h.cookieTrail)-1]
}

// previousCookie is the session cookie value replaced by the last rotation.
func (h *harness) previousCookie() string {
	h.cookieMu.Lock()
	defer h.cookieMu.Unlock()
	if len(h.cookieTrail) < 2 {
		return ""
	}
	return h.cookieTrail[len(h.cookieTrail)-2]
}

// issueTicket asks for a single use WebSocket ticket and returns its value.
func (h *harness) issueTicket(csrf string) string {
	h.t.Helper()
	resp := h.do(http.MethodPost, "/api/v1/streams/tickets", map[string]string{"kind": "events"},
		h.writeHeaders(csrf, "ticket-"+uuidKey()))
	if resp.status != http.StatusCreated {
		h.t.Fatalf("issue ticket: status=%d body=%s", resp.status, resp.body)
	}
	ticket, _ := resp.data()["ticket"].(map[string]any)["ticket"].(string)
	if ticket == "" {
		h.t.Fatalf("issue ticket returned no ticket: %s", resp.body)
	}
	return ticket
}

var ticketCounter struct {
	mu sync.Mutex
	n  int
}

// uuidKey gives every ticket request its own idempotency key.
func uuidKey() string {
	ticketCounter.mu.Lock()
	defer ticketCounter.mu.Unlock()
	ticketCounter.n++
	return strconv.Itoa(ticketCounter.n)
}

// dialEvents performs the WebSocket handshake with the ticket and the correct
// Origin, returning the connection on success.
func (h *harness) dialEvents(ticket string) (*websocket.Conn, *http.Response, error) {
	return h.dialEventsWithOrigin(ticket, h.origin)
}

func (h *harness) dialEventsWithOrigin(ticket, origin string) (*websocket.Conn, *http.Response, error) {
	header := http.Header{}
	if origin != "" {
		header.Set("Origin", origin)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return websocket.Dial(ctx, h.wsURL(ticket), &websocket.DialOptions{
		HTTPHeader: header,
		HTTPClient: h.client,
	})
}

// dialEventsWS expects the handshake to fail and returns status and body.
func (h *harness) dialEventsWS(ticket string) (int, string) {
	return h.dialEventsWSOptions(ticket, h.origin)
}

func (h *harness) dialEventsWSOptions(ticket, origin string) (int, string) {
	h.t.Helper()
	conn, resp, err := h.dialEventsWithOrigin(ticket, origin)
	if err == nil {
		conn.CloseNow()
		h.t.Fatalf("handshake with ticket %q unexpectedly succeeded", ticket)
	}
	if resp == nil {
		h.t.Fatalf("handshake failed without a response: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// dialEventsRaw performs a WebSocket handshake with full control over the two
// halves of the gate: the ticket in the URL, the session cookie and the Origin
// headers. The client has no cookie jar, so the handshake carries exactly the
// cookie the test names — including none at all.
func (h *harness) dialEventsRaw(ticket, cookieValue string, origins []string) (*websocket.Conn, *http.Response, error) {
	header := http.Header{}
	for _, origin := range origins {
		header.Add("Origin", origin)
	}
	if cookieValue != "" {
		header.Set("Cookie", httpapi.CookieName+"="+cookieValue)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return websocket.Dial(ctx, h.wsURL(ticket), &websocket.DialOptions{
		HTTPHeader: header,
		HTTPClient: &http.Client{Timeout: 10 * time.Second},
	})
}

// dialRawWS expects a raw handshake to fail and returns its status and body.
func (h *harness) dialRawWS(ticket, cookieValue string, origins []string) (int, string) {
	h.t.Helper()
	conn, resp, err := h.dialEventsRaw(ticket, cookieValue, origins)
	if err == nil {
		conn.CloseNow()
		h.t.Fatalf("handshake unexpectedly succeeded (cookie=%q origins=%v)", cookieValue, origins)
	}
	if resp == nil {
		h.t.Fatalf("handshake failed without a response: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// doHeaders sends a request with a raw header set. Unlike do, a header may be
// repeated, which is how the duplicate Origin rule is exercised.
func (h *harness) doHeaders(client *http.Client, method, path, body string, header http.Header) response {
	h.t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, h.baseURL+path, reader)
	if err != nil {
		h.t.Fatalf("build request: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for name, values := range header {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	if client == nil {
		client = h.client
	}
	resp, err := client.Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatalf("read body: %v", err)
	}
	out := response{status: resp.StatusCode, header: resp.Header, body: raw}
	if len(raw) > 0 && bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		var decoded map[string]any
		if err := json.Unmarshal(raw, &decoded); err == nil {
			out.json = decoded
		}
	}
	return out
}

// browserSession is an additional browser taking part in a test with its own
// cookie jar, so a test can present a session that does not own a ticket.
type browserSession struct {
	client *http.Client
	csrf   string
	cookie string
}

// newSession opens a second browser session through the real bootstrap
// endpoint. The personal installation has a single actor, so the two sessions
// share an actor id and differ only in the session they prove.
func (h *harness) newSession(t *testing.T) *browserSession {
	t.Helper()
	credential, err := h.ctrl.IssueBootstrapToken(context.Background())
	if err != nil {
		t.Fatalf("issue bootstrap credential: %v", err)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookie jar: %v", err)
	}
	client := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	header := http.Header{}
	header.Set("Origin", h.origin)
	header.Set("Content-Type", "application/json")
	resp := h.doHeaders(client, http.MethodPost, "/api/v1/session/bootstrap",
		`{"token":"`+credential+`"}`, header)
	if resp.status != http.StatusOK {
		t.Fatalf("second bootstrap: status=%d body=%s", resp.status, resp.body)
	}
	csrf, _ := resp.data()["csrf_token"].(string)
	if csrf == "" {
		t.Fatalf("second bootstrap returned no CSRF token: %s", resp.body)
	}
	u, err := url.Parse(h.baseURL)
	if err != nil {
		t.Fatalf("parse base url: %v", err)
	}
	var cookie string
	for _, c := range jar.Cookies(u) {
		if c.Name == httpapi.CookieName {
			cookie = c.Value
		}
	}
	if cookie == "" {
		t.Fatal("second session has no cookie")
	}
	return &browserSession{client: client, csrf: csrf, cookie: cookie}
}

// issueTicketAs asks for a ticket with a specific idempotency key and client.
func (h *harness) issueTicketAs(client *http.Client, csrf, key string) map[string]any {
	h.t.Helper()
	header := http.Header{}
	header.Set("Origin", h.origin)
	header.Set("Content-Type", "application/json")
	header.Set(httpapi.CSRFHeader, csrf)
	header.Set(httpapi.IdempotencyHeader, key)
	resp := h.doHeaders(client, http.MethodPost, "/api/v1/streams/tickets", `{"kind":"events"}`, header)
	ticket, _ := resp.data()["ticket"].(map[string]any)
	if resp.status != http.StatusCreated || ticket == nil {
		h.t.Fatalf("issue ticket: status=%d body=%s", resp.status, resp.body)
	}
	return ticket
}

func (h *harness) wsURL(ticket string) string {
	return "ws" + strings.TrimPrefix(h.baseURL, "http") + httpapi.EventsPath + "?ticket=" + url.QueryEscape(ticket)
}

// bootstrap exchanges the printed credential for a session and returns the
// CSRF token. The cookie lands in the client jar automatically.
func (h *harness) bootstrap(credential string) (response, string) {
	h.t.Helper()
	resp := h.do(http.MethodPost, "/api/v1/session/bootstrap",
		map[string]string{"token": credential},
		map[string]string{"Origin": h.origin})
	csrf, _ := resp.data()["csrf_token"].(string)
	return resp, csrf
}

// mustBootstrap fails the test unless the credential exchange works.
func (h *harness) mustBootstrap() string {
	h.t.Helper()
	resp, csrf := h.bootstrap(h.bootCred)
	if resp.status != http.StatusOK || csrf == "" {
		h.t.Fatalf("bootstrap failed: status=%d body=%s", resp.status, resp.body)
	}
	return csrf
}

// writeHeaders builds the standard header set for a state changing request.
func (h *harness) writeHeaders(csrf, idemKey string) map[string]string {
	headers := map[string]string{"Origin": h.origin}
	if csrf != "" {
		headers[httpapi.CSRFHeader] = csrf
	}
	if idemKey != "" {
		headers[httpapi.IdempotencyHeader] = idemKey
	}
	return headers
}

// createProject is a shortcut for a valid idempotent project creation.
func (h *harness) createProject(csrf, key, name string) response {
	h.t.Helper()
	return h.do(http.MethodPost, "/api/v1/projects", map[string]string{"name": name}, h.writeHeaders(csrf, key))
}

// projectID extracts data.project.id from a response.
func projectID(t *testing.T, r response) string {
	t.Helper()
	project, ok := r.data()["project"].(map[string]any)
	if !ok {
		t.Fatalf("response has no project: %s", r.body)
	}
	id, _ := project["id"].(string)
	if id == "" {
		t.Fatalf("project has no id: %s", r.body)
	}
	return id
}
