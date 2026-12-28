package managedssh

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ErrNotRegistered means a profile was used for a node this service never
// registered. Nothing is dialled for a profile that was not authorised: the
// registry is the whole of what this package trusts.
var ErrNotRegistered = errors.New("managedssh: 这个托管节点还没有登记")

// ErrClosed means the manager was closed: it registers nothing, dials nothing
// and runs nothing.
var ErrClosed = errors.New("managedssh: 托管连接管理器已关闭")

// Manager is the control service's whole view of its managed nodes: which nodes
// are registered, under which connection reference and host key, and how to
// reach them.
//
// It is the one place that owns the managed directory. Persistence is not its
// job: an HTTP handler stores a registration and calls Register, which is how a
// node becomes usable without restarting the service. What this package writes
// is only the dedicated known_hosts, because that file is the trust anchor ssh
// itself has to read.
//
// A manager is safe for concurrent use: registering a node while another
// goroutine dials one is the normal case, not a special one.
type Manager struct {
	dir string

	mu      sync.Mutex
	closed  bool
	byNode  map[string]Profile
	byRef   map[string]Profile
	gates   map[string]*sync.Mutex
	staticN map[string]struct{}
	staticR map[string]struct{}

	binary     string
	scanBinary string
	starter    Starter
	// runTimeout bounds one command that was given no deadline of its own.
	// Zero means defaultRunTimeout.
	runTimeout time.Duration
}

// New builds a manager over one managed directory. The directory is created
// (0700) when it is not there and is the only place this package writes to.
//
// An empty, relative or unusable path is an error: a service that cannot tell
// where its credentials and its known_hosts live must not start as if it could.
func New(dir string) (*Manager, error) {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return nil, errors.New("managedssh: 托管目录不能为空")
	}
	if trimmed != dir {
		return nil, fmt.Errorf("managedssh: 托管目录 %q 两端不能有空白", dir)
	}
	// The path is passed to the ssh client inside an -o option, where a quote
	// or a control character would change what the option means.
	for _, r := range dir {
		if r < 0x20 || r == 0x7f || r == '"' {
			return nil, fmt.Errorf("managedssh: 托管目录 %q 含无法安全传给 ssh 的字符", dir)
		}
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("managedssh: 托管目录 %q 无法解析: %w", dir, err)
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, fmt.Errorf("managedssh: 无法创建托管目录 %s: %w", abs, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("managedssh: 托管目录 %s 不可用: %w", abs, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("managedssh: %s 不是目录", abs)
	}
	return &Manager{
		dir:        abs,
		byNode:     map[string]Profile{},
		byRef:      map[string]Profile{},
		gates:      map[string]*sync.Mutex{},
		staticN:    map[string]struct{}{},
		staticR:    map[string]struct{}{},
		binary:     defaultSSHBinary,
		scanBinary: defaultScanBinary,
		starter:    startProcess,
	}, nil
}

// Dir is the managed directory this manager owns. It is exported so the caller
// that persists registrations and stages packages writes to the same place the
// connections read from.
func (m *Manager) Dir() string {
	if m == nil {
		return ""
	}
	return m.dir
}

// Close ends the manager: it registers nothing more, dials nothing and runs
// nothing. A close takes effect once; a second one does nothing.
func (m *Manager) Close() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	return nil
}

// WithStarter replaces how a managed ssh client process is started. It is the
// one seam a test replaces, so no test runs ssh, ssh-keyscan or a node.
func (m *Manager) WithStarter(s Starter) *Manager {
	if m == nil || s == nil {
		return m
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.starter = s
	return m
}

// WithBinaries replaces the two binaries this package runs. Empty values keep
// the defaults (`ssh` and `ssh-keyscan` from PATH).
func (m *Manager) WithBinaries(ssh, keyscan string) *Manager {
	if m == nil {
		return m
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if ssh != "" {
		m.binary = ssh
	}
	if keyscan != "" {
		m.scanBinary = keyscan
	}
	return m
}

// Reserve records the node ids and connection references the operator's static
// runtime configuration already binds.
//
// A managed registration that would take one of them is refused: one node has
// one entry point, and one reference names one node. This is what keeps a
// managed registration from quietly replacing the SSH alias a static
// configuration authorised for the same node.
func (m *Manager) Reserve(nodes []string, refs []string) error {
	if m == nil {
		return ErrClosed
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrClosed
	}
	for _, node := range nodes {
		if node == "" {
			continue
		}
		if _, taken := m.byNode[node]; taken {
			return fmt.Errorf("managedssh: 节点 %q 已经按托管连接登记，静态配置不能再占用它", node)
		}
		m.staticN[node] = struct{}{}
	}
	for _, ref := range refs {
		if ref == "" {
			continue
		}
		if _, taken := m.byRef[ref]; taken {
			return fmt.Errorf("managedssh: 连接引用 %q 已经按托管连接登记，静态配置不能再占用它", ref)
		}
		m.staticR[ref] = struct{}{}
	}
	return nil
}

// Register records one managed node, or updates the credential and root of one
// that is already registered. It is the hot path: a node registered here is
// reachable at once, with no restart and no re-wiring.
//
// What is refused, rather than silently applied:
//
//   - a profile that does not hold up (see Profile);
//   - a node or a connection reference the static configuration already binds;
//   - a node already registered under a different trust anchor — a different
//     connection reference, host, port, user or host key. Register never
//     rebinds a node on its own: a trust anchor only changes after Forget;
//   - a reference already registered for a different node;
//   - a host and port already registered for a different node, whatever user it
//     logs in as: one host and port is one node, so one known_hosts entry and
//     one per node lock mean what they say.
//
// A registration that cannot write its host key pin is refused as a whole: the
// registry is put back the way it was, so a node is never registered without
// the pin ssh will check it against.
//
// Re-registering one node with the same trust anchor is accepted and only its
// credential reference and root are updated, so a rotation is an update and not
// a rebind.
func (m *Manager) Register(p Profile) error {
	if m == nil {
		return ErrClosed
	}
	norm, err := p.normalized()
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrClosed
	}
	if _, taken := m.staticN[norm.NodeID]; taken {
		return fmt.Errorf("managedssh: 节点 %q 已经由静态运行时配置绑定，不能再按托管连接登记", norm.NodeID)
	}
	if _, taken := m.staticR[norm.ConnectionRef]; taken {
		return fmt.Errorf("managedssh: 连接引用 %q 已经由静态运行时配置绑定，不能再按托管连接登记", norm.ConnectionRef)
	}
	if prev, ok := m.byNode[norm.NodeID]; ok {
		if err := sameTrustAnchor(prev, norm); err != nil {
			return err
		}
	} else if other, ok := m.byRef[norm.ConnectionRef]; ok {
		return fmt.Errorf("managedssh: 连接引用 %q 已经登记给节点 %q，不能再登记给 %q",
			norm.ConnectionRef, other.NodeID, norm.NodeID)
	}
	for _, other := range m.byNode {
		if other.NodeID == norm.NodeID {
			continue
		}
		if knownHostsPattern(other.Host, other.Port) != knownHostsPattern(norm.Host, norm.Port) {
			continue
		}
		// One host and port is one node, whatever user it logs in as: two
		// registrations for the same place would share one known_hosts entry
		// and one node lock, so neither the host key nor the per node
		// serialisation would mean what it says.
		return fmt.Errorf("managedssh: %s 已经登记给节点 %q（用户 %q），不能再登记给 %q；一个主机端口只有一个节点",
			knownHostsPattern(norm.Host, norm.Port), other.NodeID, other.User, norm.NodeID)
	}

	// The known_hosts is written before the registry changes and the registry
	// is put back if that write fails: a registration whose pin never reached
	// the file would look authorised and fail every connection, and the next
	// registration would overwrite it as if nothing happened. The registry is
	// the truth, so it changes only once the pin is on disk.
	prevNode, hadNode := m.byNode[norm.NodeID]
	prevRef, hadRef := m.byRef[norm.ConnectionRef]
	_, hadGate := m.gates[norm.NodeID]

	m.byNode[norm.NodeID] = norm
	m.byRef[norm.ConnectionRef] = norm
	if !hadGate {
		m.gates[norm.NodeID] = &sync.Mutex{}
	}
	if err := m.writeKnownHostsLocked(); err != nil {
		if hadNode {
			m.byNode[norm.NodeID] = prevNode
		} else {
			delete(m.byNode, norm.NodeID)
		}
		if hadRef {
			m.byRef[norm.ConnectionRef] = prevRef
		} else {
			delete(m.byRef, norm.ConnectionRef)
		}
		if !hadGate {
			delete(m.gates, norm.NodeID)
		}
		return err
	}
	return nil
}

// Check validates one profile against the registry without changing anything.
//
// It is the read-only half of Register, so a caller that persists a
// registration before the connector knows about it can refuse the profile the
// registry would reject — instead of discovering it at the next start, where a
// stored registration the connector refuses would keep the service from
// opening. Nothing is written here: no host key pin, no registry entry. A Check
// that says yes authorises nothing on its own.
func (m *Manager) Check(p Profile) error {
	if m == nil {
		return ErrClosed
	}
	norm, err := p.normalized()
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrClosed
	}
	if _, taken := m.staticN[norm.NodeID]; taken {
		return fmt.Errorf("managedssh: 节点 %q 已经由静态运行时配置绑定，不能再按托管连接登记", norm.NodeID)
	}
	if _, taken := m.staticR[norm.ConnectionRef]; taken {
		return fmt.Errorf("managedssh: 连接引用 %q 已经由静态运行时配置绑定，不能再按托管连接登记", norm.ConnectionRef)
	}
	if prev, ok := m.byNode[norm.NodeID]; ok {
		if err := sameTrustAnchor(prev, norm); err != nil {
			return err
		}
	} else if other, ok := m.byRef[norm.ConnectionRef]; ok {
		return fmt.Errorf("managedssh: 连接引用 %q 已经登记给节点 %q，不能再登记给 %q",
			norm.ConnectionRef, other.NodeID, norm.NodeID)
	}
	for _, other := range m.byNode {
		if other.NodeID == norm.NodeID {
			continue
		}
		if knownHostsPattern(other.Host, other.Port) != knownHostsPattern(norm.Host, norm.Port) {
			continue
		}
		return fmt.Errorf("managedssh: %s 已经登记给节点 %q（用户 %q），不能再登记给 %q；一个主机端口只有一个节点",
			knownHostsPattern(norm.Host, norm.Port), other.NodeID, other.User, norm.NodeID)
	}
	return nil
}

// Forget removes one registration and its host key pin. It is the only way a
// node's trust anchor changes: an operator removes it here (after removing the
// stored registration) and registers it again.
func (m *Manager) Forget(nodeID string) error {
	if m == nil {
		return ErrClosed
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrClosed
	}
	prev, ok := m.byNode[nodeID]
	if !ok {
		return fmt.Errorf("%w: %q", ErrNotRegistered, nodeID)
	}
	delete(m.byNode, nodeID)
	delete(m.byRef, prev.ConnectionRef)
	delete(m.gates, nodeID)
	return m.writeKnownHostsLocked()
}

// Profile returns the registration of one node.
func (m *Manager) Profile(nodeID string) (Profile, bool) {
	if m == nil {
		return Profile{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.byNode[nodeID]
	return p, ok
}

// ProfileByRef returns the registration of one connection reference.
func (m *Manager) ProfileByRef(ref string) (Profile, bool) {
	if m == nil {
		return Profile{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.byRef[ref]
	return p, ok
}

// Nodes returns every registered node, ordered by id.
func (m *Manager) Nodes() []string {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.byNode))
	for node := range m.byNode {
		out = append(out, node)
	}
	sort.Strings(out)
	return out
}

// Refs returns the connection reference of every registered node.
func (m *Manager) Refs() map[string]string {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]string, len(m.byNode))
	for node, p := range m.byNode {
		out[node] = p.ConnectionRef
	}
	return out
}

// Ref returns the connection reference one node is registered under right now.
// It is what lets a pool built before this registration find it.
func (m *Manager) Ref(nodeID string) (string, bool) {
	p, ok := m.Profile(nodeID)
	if !ok {
		return "", false
	}
	return p.ConnectionRef, true
}

// knownHostsPath is the dedicated known_hosts of managed nodes.
func (m *Manager) knownHostsPath() string {
	return filepath.Join(m.dir, KnownHostsFile)
}

// writeKnownHostsLocked rewrites the managed known_hosts from the registry. It
// is called with m.mu held.
func (m *Manager) writeKnownHostsLocked() error {
	profiles := make([]Profile, 0, len(m.byNode))
	for _, p := range m.byNode {
		profiles = append(profiles, p)
	}
	sort.Slice(profiles, func(i, j int) bool {
		a, b := knownHostsPattern(profiles[i].Host, profiles[i].Port), knownHostsPattern(profiles[j].Host, profiles[j].Port)
		if a != b {
			return a < b
		}
		return profiles[i].HostKey < profiles[j].HostKey
	})
	var sb strings.Builder
	for _, p := range profiles {
		sb.WriteString(knownHostsPattern(p.Host, p.Port))
		sb.WriteString(" ")
		sb.WriteString(p.HostKey)
		sb.WriteString("\n")
	}
	return writeFileAtomic(m.dir, KnownHostsFile, []byte(sb.String()), 0o600)
}

// gate returns the per node lock that serialises the one operation whose
// temporary path on the node is fixed: installing the node agent.
func (m *Manager) gate(nodeID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.gates[nodeID]
	if !ok {
		g = &sync.Mutex{}
		m.gates[nodeID] = g
	}
	return g
}

// sameTrustAnchor refuses any change to where a node is or whom this service
// trusts to answer for it. Credential and root are not part of it: rotating a
// key or correcting a root is an update, moving the node is a rebind.
func sameTrustAnchor(prev, next Profile) error {
	switch {
	case prev.ConnectionRef != next.ConnectionRef:
		return fmt.Errorf("managedssh: 节点 %q 已经登记在连接引用 %q 上；登记不带自动改绑",
			next.NodeID, prev.ConnectionRef)
	case prev.Host != next.Host || prev.Port != next.Port:
		return fmt.Errorf("managedssh: 节点 %q 已经登记为 %s:%d；登记不带自动改绑",
			next.NodeID, prev.Host, prev.Port)
	case prev.User != next.User:
		return fmt.Errorf("managedssh: 节点 %q 已经登记为以 %q 登录；登记不带自动改绑",
			next.NodeID, prev.User)
	case prev.HostKey != next.HostKey:
		return fmt.Errorf("managedssh: 节点 %q 的主机公钥已经固定；登记不带自动改绑", next.NodeID)
	}
	return nil
}

// resolve returns the registered profile a caller may act on.
//
// The registry is authoritative: the lookup key is the connection reference the
// caller named (or the node when no reference was named), and every field the
// caller did state must agree with what was registered. A profile that states a
// different host, port, user, host key or reference is refused: the caller
// cannot widen what an operator authorised.
func (m *Manager) resolve(p Profile) (Profile, error) {
	if m == nil {
		return Profile{}, ErrClosed
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return Profile{}, ErrClosed
	}
	var (
		prev Profile
		ok   bool
	)
	switch {
	case p.ConnectionRef != "":
		prev, ok = m.byRef[p.ConnectionRef]
		if ok && p.NodeID != "" && p.NodeID != prev.NodeID {
			return Profile{}, fmt.Errorf("managedssh: 连接引用 %q 登记给节点 %q，不是 %q",
				p.ConnectionRef, prev.NodeID, p.NodeID)
		}
	case p.NodeID != "":
		prev, ok = m.byNode[p.NodeID]
	default:
		return Profile{}, errors.New("managedssh: 必须指明节点或连接引用")
	}
	if !ok {
		return Profile{}, fmt.Errorf("%w: %s", ErrNotRegistered, firstNonEmpty(p.ConnectionRef, p.NodeID))
	}
	if p.NodeID != "" && p.NodeID != prev.NodeID {
		return Profile{}, fmt.Errorf("managedssh: 节点 %q 与连接引用 %q 的登记不一致", p.NodeID, prev.ConnectionRef)
	}
	if p.Host != "" && p.Host != prev.Host {
		return Profile{}, fmt.Errorf("managedssh: 主机 %q 与节点 %q 的登记不一致", p.Host, prev.NodeID)
	}
	if p.Port != 0 && p.Port != prev.Port {
		return Profile{}, fmt.Errorf("managedssh: 端口 %d 与节点 %q 的登记不一致", p.Port, prev.NodeID)
	}
	if p.User != "" && p.User != prev.User {
		return Profile{}, fmt.Errorf("managedssh: 用户名 %q 与节点 %q 的登记不一致", p.User, prev.NodeID)
	}
	if p.HostKey != "" {
		key, err := ParseHostKey(p.HostKey)
		if err != nil {
			return Profile{}, err
		}
		if key != prev.HostKey {
			return Profile{}, fmt.Errorf("managedssh: 主机公钥与节点 %q 的登记不一致", prev.NodeID)
		}
	}
	return prev, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// writeFileAtomic writes one file in dir so that a reader sees either the old
// content or the new one, never half of either.
func writeFileAtomic(dir, name string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(dir, "."+name+".*")
	if err != nil {
		return fmt.Errorf("managedssh: 无法在 %s 创建临时文件: %w", dir, err)
	}
	tmpName := tmp.Name()
	defer func() {
		if tmpName != "" {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("managedssh: 无法设置 %s 的权限: %w", tmpName, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("managedssh: 无法写入 %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("managedssh: 无法落盘 %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("managedssh: 无法关闭 %s: %w", tmpName, err)
	}
	final := filepath.Join(dir, name)
	if err := os.Rename(tmpName, final); err != nil {
		return fmt.Errorf("managedssh: 无法原子替换 %s: %w", final, err)
	}
	tmpName = ""
	return nil
}
