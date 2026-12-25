package nodeprobe

// This file is the operator's own list of pre-authorised node entry points: which
// connection references are authorised, which transport each one uses and which
// node it belongs to. It is what `luwu serve --runtime-config FILE` reads.
//
// It reads that one file and nothing else: no SSH configuration, no environment
// variable, no home directory scan, no socket or pipe enumeration. Every binding
// in it is explicit, and everything the format does not recognise is refused
// rather than ignored — an unknown field, a key written twice, a second entry
// point for the same node, a value that cannot resolve to one address.
//
// There is no default and no fallback: without a configuration no transport is
// wired, and the service answers as it did before (a probe that observes
// nothing, terminals and dispatch refused with 503).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/hc0123"
)

// maxConnectionRefLen is the same bound the browser entry applies to a
// connection reference: a binding that could never be registered by hand is not
// accepted from a file either.
const maxConnectionRefLen = 200

// RuntimeEntry is one pre-authorised node entry point: a connection reference,
// the one node it belongs to, and the transport that reaches it.
type RuntimeEntry struct {
	// ConnectionRef is the reference this entry authorises.
	ConnectionRef string
	// NodeID is the one node the reference is bound to.
	NodeID runtime.NodeID
	// SSH is set when the reference reaches its node through an OpenSSH client
	// and the pinned release's own `hc connect`.
	SSH *SSHTarget
	// Local is set when the reference reaches its node through a local hc
	// endpoint on the machine running the control service.
	Local *LocalTarget
}

// RuntimeConfig is the whole of an operator's configuration.
type RuntimeConfig struct {
	entries []RuntimeEntry
}

// Entries returns every entry, ordered by connection reference.
func (c *RuntimeConfig) Entries() []RuntimeEntry {
	if c == nil {
		return nil
	}
	return append([]RuntimeEntry(nil), c.entries...)
}

// Nodes returns the nodes that have an entry point, ordered by node id. A node
// without one is never dialled, so this is also the whole set of nodes a source
// or a dispatch port can ever reach.
func (c *RuntimeConfig) Nodes() []runtime.NodeID {
	if c == nil {
		return nil
	}
	out := make([]runtime.NodeID, 0, len(c.entries))
	for _, e := range c.entries {
		out = append(out, e.NodeID)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Refs returns the node to connection reference mapping. One node has one entry
// point, so this is a function and not a list.
func (c *RuntimeConfig) Refs() map[runtime.NodeID]string {
	out := map[runtime.NodeID]string{}
	if c == nil {
		return out
	}
	for _, e := range c.entries {
		out[e.NodeID] = e.ConnectionRef
	}
	return out
}

// The file format. Every field is spelled out; there is no shorthand, no
// environment expansion and no "current host" default.
//
//	{
//	  "connections": {
//	    "ssh:box":  {"node": "<node id>", "ssh":   {"host": "box", "session": "work"}},
//	    "local:me": {"node": "<node id>", "local": {"platform": "linux", "hc_socket": "..."}}
//	  }
//	}
//
// The local inputs are the pinned release's endpoint rules and nothing more; see
// hc0123.EndpointInput. `session` there is HC_SESSION.
type runtimeConfigFile struct {
	Connections map[string]runtimeConfigEntry `json:"connections"`
}

type runtimeConfigEntry struct {
	Node  string              `json:"node"`
	SSH   *runtimeConfigSSH   `json:"ssh"`
	Local *runtimeConfigLocal `json:"local"`
}

type runtimeConfigSSH struct {
	Host    string `json:"host"`
	Session string `json:"session"`
}

type runtimeConfigLocal struct {
	Platform      string `json:"platform"`
	HCSocket      string `json:"hc_socket"`
	Session       string `json:"session"`
	ConfigSocket  string `json:"config_socket"`
	Home          string `json:"home"`
	XDGRuntimeDir string `json:"xdg_runtime_dir"`
	XDGStateHome  string `json:"xdg_state_home"`
	Username      string `json:"username"`
	UID           int    `json:"uid"`
	RunUserDir    bool   `json:"run_user_dir"`
}

// input folds the file's local fields onto the pinned endpoint rules' own input.
// Nothing is filled in from this process: an empty field stays empty, and a rule
// that then cannot name one address is a refusal.
func (l runtimeConfigLocal) input() hc0123.EndpointInput {
	return hc0123.EndpointInput{
		Platform:        hc0123.Platform(l.Platform),
		HC_SOCKET:       l.HCSocket,
		HC_SESSION:      l.Session,
		ConfigSocket:    l.ConfigSocket,
		Home:            l.Home,
		XDG_RUNTIME_DIR: l.XDGRuntimeDir,
		XDG_STATE_HOME:  l.XDGStateHome,
		Username:        l.Username,
		UID:             l.UID,
		RunUserDir:      l.RunUserDir,
	}
}

// LoadRuntimeConfig reads and validates one configuration file. A missing,
// unreadable or invalid file is an error: a service started with a
// configuration it could not read would be a service that silently connects to
// nothing.
func LoadRuntimeConfig(path string) (*RuntimeConfig, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("nodeprobe: 运行时配置路径不能为空")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("nodeprobe: 读不到运行时配置 %s: %w", path, err)
	}
	cfg, err := ParseRuntimeConfig(data)
	if err != nil {
		return nil, fmt.Errorf("nodeprobe: 运行时配置 %s: %w", path, err)
	}
	return cfg, nil
}

// ParseRuntimeConfig validates one configuration document.
//
// It refuses: anything that is not one JSON object; any field the format does
// not define; any key written twice at any level; an entry with neither or both
// transports; a node bound to two references; a connection reference that could
// not be registered by hand; and any value the pinned endpoint rules cannot turn
// into one address. A document that binds nothing is refused too: "no bindings"
// is not a configuration, it is an empty service.
func ParseRuntimeConfig(data []byte) (*RuntimeConfig, error) {
	if err := rejectDuplicateKeys(data); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var file runtimeConfigFile
	if err := dec.Decode(&file); err != nil {
		return nil, fmt.Errorf("无法解码: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("只能有一份 JSON 文档")
	}
	if len(file.Connections) == 0 {
		return nil, errors.New("connections 不能为空：没有显式绑定的配置不算配置")
	}

	refs := make([]string, 0, len(file.Connections))
	for ref := range file.Connections {
		refs = append(refs, ref)
	}
	sort.Strings(refs)

	entries := make([]RuntimeEntry, 0, len(refs))
	bound := map[runtime.NodeID]string{}
	for _, ref := range refs {
		entry, err := parseEntry(ref, file.Connections[ref], bound)
		if err != nil {
			return nil, err
		}
		bound[entry.NodeID] = ref
		entries = append(entries, entry)
	}
	return &RuntimeConfig{entries: entries}, nil
}

// parseEntry validates one binding and turns it into the target the transport
// adapters take. The target's own check is what refuses an alias that could read
// as an option or a local input that cannot resolve to one address.
func parseEntry(ref string, raw runtimeConfigEntry, bound map[runtime.NodeID]string) (RuntimeEntry, error) {
	if err := validConnectionRef(ref); err != nil {
		return RuntimeEntry{}, err
	}
	node := runtime.NodeID(strings.TrimSpace(raw.Node))
	if node == "" {
		return RuntimeEntry{}, fmt.Errorf("连接引用 %q 没有指明属于哪个节点", ref)
	}
	switch {
	case raw.SSH != nil && raw.Local != nil:
		return RuntimeEntry{}, fmt.Errorf("连接引用 %q 同时声明了 ssh 与 local；一条引用只有一种传输", ref)
	case raw.SSH == nil && raw.Local == nil:
		return RuntimeEntry{}, fmt.Errorf("连接引用 %q 没有声明传输（ssh 或 local）", ref)
	}
	if prev, taken := bound[node]; taken {
		return RuntimeEntry{}, fmt.Errorf("节点 %q 已经绑定到 %q，不能再绑定 %q；一个节点只有一个入口", node, prev, ref)
	}

	entry := RuntimeEntry{ConnectionRef: ref, NodeID: node}
	if raw.SSH != nil {
		target := SSHTarget{NodeID: node, HostAlias: raw.SSH.Host, Session: raw.SSH.Session}
		if err := target.valid(); err != nil {
			return RuntimeEntry{}, fmt.Errorf("连接引用 %q: %w", ref, err)
		}
		entry.SSH = &target
		return entry, nil
	}
	target := LocalTarget{NodeID: node, Input: raw.Local.input()}
	if err := target.valid(); err != nil {
		return RuntimeEntry{}, fmt.Errorf("连接引用 %q: %w", ref, err)
	}
	entry.Local = &target
	return entry, nil
}

// validConnectionRef applies the same shape the browser entry requires of a
// connection reference, so a binding in a file can always be matched to the
// endpoint a person registered by hand.
func validConnectionRef(ref string) error {
	if ref == "" {
		return errors.New("连接引用不能为空")
	}
	if len(ref) > maxConnectionRefLen {
		return fmt.Errorf("连接引用 %q 过长", ref)
	}
	for _, r := range ref {
		if r < 0x21 || r == 0x7f {
			return fmt.Errorf("连接引用 %q 不能含空白或控制字符", ref)
		}
	}
	return nil
}

// rejectDuplicateKeys walks the document and refuses a key written twice at any
// level. encoding/json silently lets the later value win, which would turn a
// file that authorises two different entry points under one reference into "the
// last one" — the operator would believe the first.
func rejectDuplicateKeys(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := walkUnique(dec); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("只能有一份 JSON 文档")
	}
	return nil
}

// walkUnique reads one JSON value and checks every object it contains.
func walkUnique(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("无法解码: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]struct{}{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return fmt.Errorf("无法解码: %w", err)
			}
			name, _ := key.(string)
			if _, dup := seen[name]; dup {
				return fmt.Errorf("键 %q 写了不止一次", name)
			}
			seen[name] = struct{}{}
			if err := walkUnique(dec); err != nil {
				return err
			}
		}
		_, err = dec.Token() // '}'
		if err != nil {
			return fmt.Errorf("无法解码: %w", err)
		}
	case '[':
		for dec.More() {
			if err := walkUnique(dec); err != nil {
				return err
			}
		}
		_, err = dec.Token() // ']'
		if err != nil {
			return fmt.Errorf("无法解码: %w", err)
		}
	}
	return nil
}

// Build creates the transport adapters this configuration needs and returns the
// probe that routes every connection reference to the transport it was bound to.
//
// Only the transports actually used are built: a configuration with no local
// entry point has no local adapter at all. A local entry point needs a
// connector, because this package implements no real local connection; without
// one the build is refused here rather than discovered as a node that never
// answers.
func (c *RuntimeConfig) Build(ssh SSHOptions, local LocalOptions) (*BoundProbe, error) {
	if c == nil || len(c.entries) == 0 {
		return nil, errors.New("nodeprobe: 运行时配置没有绑定任何入口")
	}
	var sshAdapter *SSHConnect
	var localAdapter *LocalConnect
	for _, e := range c.entries {
		if e.SSH != nil {
			if sshAdapter == nil {
				sshAdapter = NewSSHConnect(ssh)
			}
			if err := sshAdapter.Bind(e.ConnectionRef, *e.SSH); err != nil {
				return nil, err
			}
			continue
		}
		if localAdapter == nil {
			if local.Connector == nil {
				return nil, fmt.Errorf("nodeprobe: 连接引用 %q 是本机入口，但这次装配没有本机传输", e.ConnectionRef)
			}
			localAdapter = NewLocalConnect(local)
		}
		if err := localAdapter.Bind(e.ConnectionRef, *e.Local); err != nil {
			return nil, err
		}
	}
	return NewBoundProbe(sshAdapter, localAdapter), nil
}
