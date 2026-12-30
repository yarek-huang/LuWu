package httpapi

// Managed credentials and Git host trust (#75, #77): the HTTP surface over the
// managed SSH keyring, the write-only token store, the Git host key record and
// the remote ref probe.
//
// Three rules shape every handler in this file:
//
//   - a credential value travels one way only. A token is accepted, written to
//     its 0600 file and never appears again — not in a response, not in an
//     audit summary, not in the idempotency record, not even in the request
//     digest of the idempotent write: the body that is digested is the redacted
//     form, bringing only the name, the user name and the token's sha256;
//   - nothing is trusted silently. A scan only reports the host key a host
//     presents; trusting it is a separate call carrying the key the operator
//     confirmed. A probe against an SSH remote whose host is not yet pinned in
//     git_known_hosts is refused with 409 before git is ever started;
//   - the admission order is the one of the managed node endpoints: session,
//     Origin, CSRF, then the read-only guard, then the service, then the
//     request envelope (Idempotency-Key, If-Match). The read-only guard runs
//     before the service exists check on purpose: a restored read-only copy
//     has no provisioning service at all and must answer 403 RECOVERY_READ_ONLY
//     rather than 503, telling the operator this is a read-only copy and not a
//     build without the managed layer.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/managedssh"
	"github.com/yarek-huang/LuWu/internal/provision"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// Error codes of the managed credential endpoints. They sit here rather than in
// errors.go because they belong to this feature only.
const (
	// CodeCredentialExists: the managed directory already holds a key or token
	// of that name; generating a key never overwrites one.
	CodeCredentialExists = "CREDENTIAL_EXISTS"
	// CodeGitHostUntrusted: the SSH remote names a host whose public key is not
	// pinned in git_known_hosts yet. A scan and an explicit trust come first.
	CodeGitHostUntrusted = "GIT_HOST_UNTRUSTED"
	// CodeGitRemoteUnreachable: the remote was not readable (refused, missing
	// or a failed git ls-remote). Nothing about the remote's refs is known.
	CodeGitRemoteUnreachable = "GIT_REMOTE_UNREACHABLE"
)

// Idempotent operations of this feature.
const (
	opSSHKeyCreate = "provision.ssh_key_create"
	opTokenSave    = "provision.token_save"
	opGitHostScan  = "provision.git_host_scan"
	opGitHostTrust = "provision.git_host_trust"
	opDistListRefs = "provision.distribution_refs"
)

// managedCredentialsView is the read model of GET /managed-credentials.
// `enabled` is true only when this service can really read the managed
// directory right now; a disabled build or a read-only recovery copy says
// false with empty lists, and the page keeps its manual flow.
//
// The token list carries names and user names only: a token is write-only, and
// nothing here reads one back.
type managedCredentialsView struct {
	Enabled bool                    `json:"enabled"`
	Keys    []managedssh.SSHKeyInfo `json:"keys"`
	Tokens  []managedssh.TokenInfo  `json:"tokens"`
}

// handleManagedCredentials reads the managed keyring: every SSH key under
// keys/ and every token under tokens/ by name. It is a read in the strict
// sense: nothing is created and no file is written.
func (s *Server) handleManagedCredentials(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	view := managedCredentialsView{
		Keys:   []managedssh.SSHKeyInfo{},
		Tokens: []managedssh.TokenInfo{},
	}
	svc := s.deps.Provision
	if svc != nil && svc.Enabled() {
		inst, err := s.deps.Store.Installation(ctx, s.deps.Store.Read())
		if err != nil {
			writeError(w, r, storeError(err))
			return
		}
		if inst.Mode == sqlite.ModeActive {
			dir := svc.ConnectorDir()
			keys, kerr := managedssh.ListKeys(dir)
			if kerr != nil {
				writeError(w, r, storeError(kerr))
				return
			}
			tokens, terr := managedssh.ListTokens(dir)
			if terr != nil {
				writeError(w, r, storeError(terr))
				return
			}
			if keys != nil {
				view.Keys = keys
			}
			if tokens != nil {
				view.Tokens = tokens
			}
			view.Enabled = true
		}
	}
	s.writeResult(w, r, result{status: http.StatusOK, data: view}, false)
}

// managedWriteGate is the admission chain shared by the managed credential
// writes: session, Origin, CSRF, then the read-only guard, then the managed
// service. Nothing is dialled and nothing is decoded before it passes.
func (s *Server) managedWriteGate(w http.ResponseWriter, r *http.Request) (
	*http.Request, *sessionContext, *provision.Service, bool) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return r, nil, nil, false
	}
	if apiErr := s.writableNow(r.Context()); apiErr != nil {
		writeError(w, r, apiErr)
		return r, nil, nil, false
	}
	svc, apiErr := s.requireProvision()
	if apiErr != nil {
		writeError(w, r, apiErr)
		return r, nil, nil, false
	}
	return r, sc, svc, true
}

// hasControlChar reports whether a value carries a C0 control character (CR
// and LF included) or DEL — the bytes that would end a line of a token file or
// split a single-line field.
func hasControlChar(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] < 0x20 || value[i] == 0x7f {
			return true
		}
	}
	return false
}

type managedSSHKeyRequest struct {
	Name string `json:"name"`
}

// handleCreateManagedSSHKey generates one Ed25519 key pair under DIR/keys and
// reports its public half. The private half stays in its 0600 file and is never
// part of a response. An existing key of the same name is a conflict: a key
// this service generated is never overwritten.
func (s *Server) handleCreateManagedSSHKey(w http.ResponseWriter, r *http.Request) {
	r, sc, svc, ok := s.managedWriteGate(w, r)
	if !ok {
		return
	}
	if apiErr := preflightWrite(r); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	var req managedSSHKeyRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	name := strings.TrimSpace(req.Name)
	if !managedKeyPattern.MatchString(name) || name == "agent" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"name 必须是字母数字开头、仅含字母数字与 . _ - 的名字，且不能使用保留名 agent").
			with("field", "name"))
		return
	}
	s.runIdempotent(w, r, sc, idemRequest{operation: opSSHKeyCreate}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			key, err := managedssh.GenerateKey(svc.ConnectorDir(), name)
			if err != nil {
				if strings.Contains(err.Error(), "已存在") {
					return result{}, newError(http.StatusConflict, CodeCredentialExists,
						"托管目录里已经有同名的 SSH 钥匙，不会覆盖").with("name", name)
				}
				if strings.Contains(err.Error(), "不是安全文件名") {
					return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
						"name 不是托管目录能接受的安全文件名").with("field", "name")
				}
				return result{}, newError(http.StatusInternalServerError, CodeInternal,
					"生成托管 SSH 钥匙失败").with("name", name)
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: key.Name,
				Action: "provision.ssh_key_create", Result: audit.ResultOK,
				Summary: "生成受管 SSH 钥匙 " + key.Name + " (" + key.Fingerprint + ")",
			}, s.nowMS()); err != nil {
				return result{}, err
			}
			return result{status: http.StatusCreated, data: map[string]any{"key": key}}, nil
		})
}

type managedTokenRequest struct {
	Name     string `json:"name"`
	Username string `json:"username"`
	Token    string `json:"token"`
}

// handleSaveManagedToken writes one write-only git token file under DIR/tokens.
//
// The token is the one value this service accepts and never repeats. What goes
// into the idempotency record is the redacted body — name, user name and the
// token's sha256 — so the digest identifies the submission without the record
// ever holding the secret, and what comes back is the name and user name only.
func (s *Server) handleSaveManagedToken(w http.ResponseWriter, r *http.Request) {
	r, sc, svc, ok := s.managedWriteGate(w, r)
	if !ok {
		return
	}
	if apiErr := preflightWrite(r); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	var req managedTokenRequest
	if _, apiErr := s.decodeBody(w, r, &req); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	name := strings.TrimSpace(req.Name)
	if !managedKeyPattern.MatchString(name) || name == "agent" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"name 必须是字母数字开头、仅含字母数字与 . _ - 的名字，且不能使用保留名 agent").
			with("field", "name"))
		return
	}
	username := strings.TrimSpace(req.Username)
	if username == "" || hasControlChar(username) {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"username 不能为空，也不能含换行或控制字符").with("field", "username"))
		return
	}
	// One stray trailing CR or LF is what a copy-paste leaves behind; the same
	// rule internal/managedssh applies. Anything inside stays and is refused.
	token := strings.TrimRight(req.Token, "\r\n")
	if token == "" || hasControlChar(token) {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"token 不能为空，也不能含换行或控制字符").with("field", "token"))
		return
	}
	if len(username)+1+len(token)+1 > 8192 {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"令牌内容过长（令牌文件上限 8192 字节）").with("field", "token"))
		return
	}
	// The body handed to runIdempotent is the redacted one: the request digest
	// and the stored record never see the token. The response carries the name
	// and user name only; the raw body is dropped here on purpose.
	redacted, rerr := json.Marshal(map[string]string{
		"name":         name,
		"username":     username,
		"token_sha256": sha256HexString(token),
	})
	if rerr != nil {
		writeError(w, r, newError(http.StatusInternalServerError, CodeInternal, "请求编码失败"))
		return
	}
	s.runIdempotent(w, r, sc, idemRequest{operation: opTokenSave}, redacted,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			info, err := managedssh.SaveToken(svc.ConnectorDir(), name, username, token)
			if err != nil {
				// SaveToken's errors name the field and the reason only, never
				// the value; still, the detail is not echoed into a response or
				// an audit line.
				return result{}, newError(http.StatusInternalServerError, CodeInternal,
					"保存受管令牌失败").with("name", name)
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: info.Name,
				Action: "provision.token_save", Result: audit.ResultOK,
				Summary: "保存受管令牌 " + info.Name + " (用户 " + info.Username + ")",
			}, s.nowMS()); err != nil {
				return result{}, err
			}
			return result{status: http.StatusCreated, data: map[string]any{"token": info}}, nil
		})
}

// sha256HexString is the hex sha256 of one value, the only form in which a
// token enters a digest or a record.
func sha256HexString(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

type gitHostScanRequest struct {
	Remote string `json:"remote"`
	Host   string `json:"host"`
	Port   int    `json:"port"`
}

// gitHostTarget resolves the host and port a scan or a trust call addresses:
// an SSH remote when given (the same parser the distribution uses), otherwise
// the explicit host and port. Both are checked with the patterns the managed
// layer accepts before anything is dialled.
func gitHostTarget(remote, host string, port int) (string, int, *apiError) {
	if strings.TrimSpace(remote) != "" {
		h, p, ok := provision.ParseSSHHostPort(remote)
		if !ok {
			return "", 0, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"remote 不是合法的 SSH 仓库地址").with("field", "remote")
		}
		return h, p, nil
	}
	h := strings.TrimSpace(host)
	if !managedHostPattern.MatchString(h) {
		return "", 0, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"host 必须是主机名或 IP 地址，不能带用户名、端口或 ssh 选项").with("field", "host")
	}
	if port == 0 {
		port = 22
	}
	if port < 1 || port > 65535 {
		return "", 0, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"port 必须在 1 到 65535 之间").with("field", "port")
	}
	return h, port, nil
}

// handleScanGitKnownHost reports the host key one Git host presents, with its
// fingerprint, so a person can compare it out of band.
//
// It writes nothing to git_known_hosts: a scan is an observation. The request
// still dials a host and writes an audit line, so it needs a session, the same
// Origin, the CSRF token and an Idempotency-Key, and a read-only copy is refused
// before it dials. The scan runs outside the transaction: a host that does not
// answer must not hold the store's write lock, and a replay of a stored answer
// dials nothing at all.
func (s *Server) handleScanGitKnownHost(w http.ResponseWriter, r *http.Request) {
	r, sc, svc, ok := s.managedWriteGate(w, r)
	if !ok {
		return
	}
	var req gitHostScanRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	host, port, apiErr := gitHostTarget(req.Remote, req.Host, req.Port)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	// A scan dials a host, so the request envelope is checked here rather than
	// inside runIdempotent: a call without an Idempotency-Key must be refused
	// before it has probed anything.
	if apiErr := preflightWrite(r); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	var observed, fingerprint string
	var alreadyTrusted bool
	if !s.hasStoredResult(r.Context(), sc.actorID, opGitHostScan, idempotencyKey(r)) {
		key, print, err := svc.Scan(r.Context(), provision.Profile{Host: host, Port: port})
		if err != nil {
			writeError(w, r, newError(http.StatusBadGateway, CodeProvisionScanFailed,
				"没有读到该 Git 主机的主机公钥").
				with("host", host).with("port", port).with("reason", err.Error()))
			return
		}
		trusted, pinnedKey, terr := managedssh.IsGitHostTrusted(svc.ConnectorDir(), host, port)
		if terr != nil {
			writeError(w, r, newError(http.StatusInternalServerError, CodeInternal,
				"无法读取 Git 主机公钥记录").with("host", host).with("port", port))
			return
		}
		observed, fingerprint = key, print
		alreadyTrusted = trusted && pinnedKey == observed
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: opGitHostScan}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: host,
				Action: "provision.git_host_scan", Result: audit.ResultOK,
				Summary: fmt.Sprintf("扫描 Git 主机公钥 %s:%d (%s)", host, port, fingerprint),
			}, s.nowMS()); err != nil {
				return result{}, err
			}
			return result{status: http.StatusOK, data: map[string]any{
				"host": host, "port": port, "host_key": observed,
				"fingerprint": fingerprint, "already_trusted": alreadyTrusted,
			}}, nil
		})
}

type gitHostTrustRequest struct {
	Host    string `json:"host"`
	Port    int    `json:"port"`
	HostKey string `json:"host_key"`
}

// handleTrustGitKnownHost pins one Git host public key in DIR/git_known_hosts.
//
// This is the one call that records trust, and it records the key the caller
// submitted — the one a person compared against the fingerprint a scan reported.
// It never scans on its own behalf to decide what to trust. A host key that is
// not an SSH public key is refused before anything is written.
func (s *Server) handleTrustGitKnownHost(w http.ResponseWriter, r *http.Request) {
	r, sc, svc, ok := s.managedWriteGate(w, r)
	if !ok {
		return
	}
	if apiErr := preflightWrite(r); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	var req gitHostTrustRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	host, port, apiErr := gitHostTarget("", req.Host, req.Port)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	canonicalKey, err := managedssh.ParseHostKey(req.HostKey)
	if err != nil {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"host_key 必须是「算法 base64」形式的 SSH 主机公钥").
			with("field", "host_key").with("reason", err.Error()))
		return
	}
	fingerprint, err := managedssh.HostKeyFingerprint(canonicalKey)
	if err != nil {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"host_key 无法计算指纹，不是可用的 SSH 主机公钥").
			with("field", "host_key").with("reason", err.Error()))
		return
	}
	s.runIdempotent(w, r, sc, idemRequest{operation: opGitHostTrust}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			if err := managedssh.EnsureGitHostKey(svc.ConnectorDir(), host, port, canonicalKey); err != nil {
				return result{}, newError(http.StatusInternalServerError, CodeInternal,
					"无法写入 Git 主机公钥记录").with("host", host).with("port", port)
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: host,
				Action: "provision.git_host_trust", Result: audit.ResultOK,
				Summary: fmt.Sprintf("信任 Git 主机公钥 %s:%d (%s)", host, port, fingerprint),
			}, s.nowMS()); err != nil {
				return result{}, err
			}
			return result{status: http.StatusOK, data: map[string]any{
				"host": host, "port": port, "host_key": canonicalKey,
				"fingerprint": fingerprint, "already_trusted": true, "trusted": true,
			}}, nil
		})
}

type distributionRefsRequest struct {
	Remote        string `json:"remote"`
	CredentialRef string `json:"credential_ref"`
}

// handleListDistributionRefs lists the branches and tags one remote advertises,
// with the same source validation, credential reference rule and host trust
// gate a distribution uses.
//
// The trust gate comes before anything is dialled: an SSH remote whose host is
// not pinned in git_known_hosts is refused with 409 GIT_HOST_UNTRUSTED, naming
// the host and port to scan and confirm. A remote that passes is listed outside
// the transaction (it is a network read) and only the reference names and OIDs
// come back; a replay of a stored answer dials nothing.
func (s *Server) handleListDistributionRefs(w http.ResponseWriter, r *http.Request) {
	r, sc, svc, ok := s.managedWriteGate(w, r)
	if !ok {
		return
	}
	if apiErr := preflightWrite(r); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	projectID := r.PathValue("id")
	var req distributionRefsRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	// The probe is a write entry point for the project: an archived project is
	// deleted, so it answers 409 before anything is dialled.
	if _, err := s.liveProject(r.Context(), s.deps.Store.Read(), projectID); err != nil {
		writeError(w, r, asAPIError(err))
		return
	}
	// The source is validated before anything is dialled or trusted: shape,
	// protocol (with the plaintext HTTP allow list) and credential reference.
	cleaned, err := svc.CheckDistributionSource(req.Remote, req.CredentialRef)
	if err != nil {
		field := "remote"
		var sourceErr *provision.SourceValidationError
		if errors.As(err, &sourceErr) && sourceErr.Field != "" {
			field = sourceErr.Field
		}
		message := "remote 不是受支持的仓库来源"
		if field == "credential_ref" {
			message = "credential_ref 不可用：" + err.Error()
		}
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			message).with("field", field).with("reason", err.Error()))
		return
	}
	// An SSH remote is only probed against a host whose public key a person
	// already confirmed: an untrusted host is a conflict to resolve first, not a
	// connection to attempt.
	if host, port, isSSH := provision.ParseSSHHostPort(cleaned); isSSH {
		trusted, _, terr := managedssh.IsGitHostTrusted(svc.ConnectorDir(), host, port)
		if terr == nil && !trusted {
			writeError(w, r, newError(http.StatusConflict, CodeGitHostUntrusted,
				fmt.Sprintf("尚未信任 Git 主机 %s:%d 的 SSH 公钥，请先扫描并确认主机指纹", host, port)).
				with("host", host).with("port", port))
			return
		}
	}

	var cleanedRemote string
	var refs []provision.RemoteRef
	if !s.hasStoredResult(r.Context(), sc.actorID, opDistListRefs, idempotencyKey(r)) {
		listed, list, err := svc.ListRemoteRefs(r.Context(), req.Remote, req.CredentialRef)
		if err != nil {
			writeError(w, r, newError(http.StatusBadGateway, CodeGitRemoteUnreachable,
				"无法读取远端仓库分支与标签："+err.Error()).with("remote", cleaned))
			return
		}
		if list == nil {
			list = []provision.RemoteRef{}
		}
		cleanedRemote, refs = listed, list
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: opDistListRefs, target: projectID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: projectID,
				Action: "provision.distribution_refs", Result: audit.ResultOK,
				Summary: fmt.Sprintf("探测远端引用 %s（%d 项）", cleanedRemote, len(refs)),
			}, s.nowMS()); err != nil {
				return result{}, err
			}
			return result{status: http.StatusOK, data: map[string]any{
				"remote": cleanedRemote, "refs": refs,
			}}, nil
		})
}
